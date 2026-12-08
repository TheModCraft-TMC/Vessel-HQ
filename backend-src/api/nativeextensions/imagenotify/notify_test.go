package imagenotify

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/portainer/portainer/pkg/libhttp/ssrf"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const secretPath = "/hooks/T0KEN-s3cret"

func TestValidateTarget(t *testing.T) {
	t.Parallel()

	for _, valid := range []string{"https://hooks.example.com" + secretPath, "http://8.8.8.8:8080/notify?token=abc", "https://1e100.net/x", "https://hooks.example.com:443/"} {
		require.NoError(t, ValidateTarget(valid), valid)
	}

	for _, invalid := range []string{
		"", "ftp://example.com/", "file:///etc/passwd", "https://", "http://localhost/x", "http://api.localhost/x",
		"http://127.0.0.1:9000/", "http://169.254.169.254/latest/meta-data/", "http://10.0.0.5/", "http://[::1]/", "http://[fd00:ec2::254]/",
		"http://[::7f00:1]/", "http://[fe80::1%25en0]/", "http://192.168.1.10/hook",
		"http://2130706433/", "http://0x7f000001/", "http://127.1/", "http://0177.0.0.1/", "http://0x7f.0.0.1/", "http://010.0.0.1/",
		"http://hooks.example.com:0/", "http://hooks.example.com:65536/", "http://hooks.example.com:99999/",
		"https://example.com/a b", "mailto:ops@example.com", "https://example.com/" + strings.Repeat("a", 2100),
	} {
		err := ValidateTarget(invalid)
		require.Error(t, err, invalid)
		if invalid != "" {
			require.NotContains(t, err.Error(), invalid)
		}
	}
}

func TestTargetNeverFormatsItsURL(t *testing.T) {
	t.Parallel()

	target := NewTarget("https://user:pass@hooks.example.com" + secretPath + "?token=abc")
	result := Result{TargetHost: target.Host()}
	encoded, err := json.Marshal(struct {
		Target Target
		Result Result
	}{target, result})
	require.NoError(t, err)

	for _, rendered := range []string{target.String(), fmt.Sprintf("%v %+v %#v %s", target, target, target, target), string(encoded)} {
		require.NotContains(t, rendered, "T0KEN")
		require.NotContains(t, rendered, "pass")
		require.NotContains(t, rendered, "token=abc")
	}
	require.Equal(t, "hooks.example.com", target.Host())
}

// The production notifier uses the public-only transport: a receiver on
// loopback is refused before any request reaches it.
func TestNotifierRefusesLoopbackReceiver(t *testing.T) {
	t.Parallel()

	hits := 0
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer server.Close()

	// Bypass configuration-time validation to exercise the send-time check.
	result := New(nil, nil).Send(t.Context(), NewTarget(server.URL+secretPath), Job{EventID: "1", Body: []byte("{}")})
	require.False(t, result.Sent)
	require.Equal(t, ReasonInvalidURL, result.Reason)

	// A host name can resolve to loopback after validation: the transport
	// refuses the connection itself, and the client follows no redirects.
	response, err := New(nil, nil).client.Post(server.URL+secretPath, "application/json", strings.NewReader("{}"))
	if response != nil {
		_ = response.Body.Close()
	}
	require.ErrorIs(t, err, ssrf.ErrDestinationRefused)
	require.Equal(t, ReasonRefused, classify(err))
	require.Equal(t, ReasonRefused, classify(fmt.Errorf("dial: %w", &ssrf.NotAllowedError{IP: "10.0.0.1"})))
	require.Zero(t, hits)
}

func TestSendPostsEventAndClassifiesResponses(t *testing.T) {
	t.Parallel()

	var received []Event
	var headers []http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "http://169.254.169.254/", http.StatusFound)
		case "/fail":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("internal details"))
		case "/slow":
			time.Sleep(sendTimeout + time.Second)
		case "/large":
			_, _ = w.Write([]byte(strings.Repeat("x", 4*maxResponseBody)))
		default:
			var event Event
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&event))
			received = append(received, event)
			headers = append(headers, r.Header.Clone())
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer server.Close()

	notifier := NewWithClient(server.Client(), nil, nil)
	event := Event{Event: EventImageUpdateAvailable, ID: EventID(1, 2, 3, "docker.io/library/nginx", "sha256:new"), EnvironmentID: 2, StackID: 3, Stack: "web", Repository: "docker.io/library/nginx", Image: "docker.io/library/nginx:1.27", Images: []string{"docker.io/library/nginx:1.27"}, NewDigest: "sha256:new", DetectedAt: time.Unix(10, 0).UTC()}
	body, err := json.Marshal(event)
	require.NoError(t, err)
	job := Job{EventID: event.ID, Body: body}
	at := func(path string) Target { return NewTarget(server.URL + path) }

	result := notifier.Send(t.Context(), at(secretPath), job)
	require.True(t, result.Sent)
	require.Equal(t, http.StatusNoContent, result.StatusCode)
	require.Equal(t, "127.0.0.1", result.TargetHost)
	require.Equal(t, []Event{event}, received)
	require.Equal(t, "application/json", headers[0].Get("Content-Type"))
	require.Equal(t, event.ID, headers[0].Get("X-Vessel-Event-Id"))

	result = notifier.Send(t.Context(), at("/redirect"), job)
	require.Equal(t, ReasonRedirect, result.Reason)
	require.Equal(t, http.StatusFound, result.StatusCode)
	require.False(t, result.Sent)

	result = notifier.Send(t.Context(), at("/fail"), job)
	require.Equal(t, ReasonHTTPStatus, result.Reason)
	require.False(t, result.Sent)

	result = notifier.Send(t.Context(), at("/large"), job)
	require.True(t, result.Sent, "large responses are drained up to the cap and discarded")

	started := time.Now()
	result = notifier.Send(t.Context(), at("/slow"), job)
	require.Equal(t, ReasonTimeout, result.Reason)
	require.Less(t, time.Since(started), sendTimeout+time.Second)
}

func TestWorkerResolvesTargetBeforeSending(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	hits := make(chan string, 2*queueSize)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		hits <- r.URL.Path
		<-release
	}))
	defer server.Close()

	results := make(chan Result, 2*queueSize)
	resolve := func(_ context.Context, job Job) (Target, bool) {
		return NewTarget(server.URL + "/" + job.EventID), job.EventID != "cancelled"
	}
	notifier := NewWithClient(server.Client(), resolve, func(result Result) { results <- result })

	accepted := 0
	for i := range 2 * queueSize {
		id := "send"
		if i == 0 {
			id = "cancelled"
		}
		if notifier.Enqueue(Job{EventID: id, Body: []byte("{}")}) {
			accepted++
		}
	}
	require.Equal(t, queueSize, accepted, "enqueue never blocks the caller")
	require.Equal(t, 0, notifier.Free())

	notifier.Start(t.Context())
	close(release)
	first := <-results
	require.Equal(t, ReasonCancelled, first.Reason, "a job the resolver rejects is not sent")
	select {
	case result := <-results:
		require.True(t, result.Sent)
	case <-time.After(sendTimeout):
		t.Fatal("worker did not record a result")
	}
	require.Equal(t, "/send", <-hits, "the target resolved at send time is used")
}
