package imagenotify

import (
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

	for _, valid := range []string{"https://hooks.example.com" + secretPath, "http://8.8.8.8:8080/notify?token=abc"} {
		require.NoError(t, ValidateTarget(valid), valid)
	}

	for _, invalid := range []string{"", "ftp://example.com/", "file:///etc/passwd", "https://", "http://localhost/x", "http://api.localhost/x", "http://127.0.0.1:9000/", "http://169.254.169.254/latest/meta-data/", "http://10.0.0.5/", "http://[::1]/", "http://[fd00:ec2::254]/", "https://example.com/a b", "mailto:ops@example.com", "https://example.com/" + strings.Repeat("a", 2100)} {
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
	job := Job{Target: target, Event: Event{Event: EventImageUpdateAvailable}}
	encoded, err := json.Marshal(job)
	require.NoError(t, err)

	for _, rendered := range []string{target.String(), fmt.Sprintf("%v %+v %#v %s", job, job, job, target), string(encoded)} {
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
	result := New(nil).Send(t.Context(), Job{Target: NewTarget(server.URL + secretPath), Event: Event{ID: "1"}})
	require.False(t, result.Sent)
	require.Equal(t, ReasonInvalidURL, result.Reason)

	// A host name can resolve to loopback after validation: the transport
	// refuses the connection itself, and the client follows no redirects.
	response, err := New(nil).client.Post(server.URL+secretPath, "application/json", strings.NewReader("{}"))
	if response != nil {
		_ = response.Body.Close()
	}
	require.ErrorIs(t, err, ssrf.ErrDestinationRefused)
	require.Equal(t, ReasonRefused, classify(err))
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

	notifier := NewWithClient(server.Client(), nil)
	event := Event{Event: EventImageUpdateAvailable, ID: EventID(1, 2, 3, "nginx:1.27", "sha256:new"), EnvironmentID: 2, StackID: 3, Stack: "web", Image: "nginx:1.27", NewDigest: "sha256:new", DetectedAt: time.Unix(10, 0).UTC()}

	result := notifier.Send(t.Context(), Job{Target: Target{url: server.URL + secretPath}, Event: event})
	require.True(t, result.Sent)
	require.Equal(t, http.StatusNoContent, result.StatusCode)
	require.Equal(t, []Event{event}, received)
	require.Equal(t, "application/json", headers[0].Get("Content-Type"))
	require.Equal(t, event.ID, headers[0].Get("X-Vessel-Event-Id"))

	result = notifier.Send(t.Context(), Job{Target: Target{url: server.URL + "/redirect"}, Event: event})
	require.Equal(t, Result{Job: result.Job, Reason: ReasonRedirect, StatusCode: http.StatusFound}, result)

	result = notifier.Send(t.Context(), Job{Target: Target{url: server.URL + "/fail"}, Event: event})
	require.Equal(t, ReasonHTTPStatus, result.Reason)
	require.False(t, result.Sent)

	result = notifier.Send(t.Context(), Job{Target: Target{url: server.URL + "/large"}, Event: event})
	require.True(t, result.Sent, "large responses are drained up to the cap and discarded")

	started := time.Now()
	result = notifier.Send(t.Context(), Job{Target: Target{url: server.URL + "/slow"}, Event: event})
	require.Equal(t, ReasonTimeout, result.Reason)
	require.Less(t, time.Since(started), sendTimeout+time.Second)
}

func TestQueueIsBoundedAndWorkerRecordsResults(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-release
	}))
	defer server.Close()

	results := make(chan Result, 2*queueSize)
	notifier := NewWithClient(server.Client(), func(result Result) { results <- result })
	job := Job{Target: Target{url: server.URL}, Event: Event{ID: "1"}}

	accepted := 0
	for range 2 * queueSize {
		if notifier.Enqueue(job) {
			accepted++
		}
	}
	require.Equal(t, queueSize, accepted, "enqueue never blocks the caller")

	notifier.Start(t.Context())
	close(release)
	select {
	case result := <-results:
		require.True(t, result.Sent)
	case <-time.After(sendTimeout):
		t.Fatal("worker did not record a result")
	}
}
