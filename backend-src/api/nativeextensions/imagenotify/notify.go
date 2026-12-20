// Package imagenotify sends image update notifications to webhook targets.
//
// A target URL is a secret: it often carries a token. It is only ever held in
// a Target, which formats and marshals as its host, and it never appears in
// events, results, errors or log lines.
package imagenotify

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/portainer/portainer/pkg/libhttp/ssrf"
	"github.com/segmentio/encoding/json"
)

const (
	// EventImageUpdateAvailable is sent when a registry has a new digest for a workload's image.
	EventImageUpdateAvailable = "image.update.available"

	sendTimeout     = 5 * time.Second
	maxResponseBody = 64 << 10
	queueSize       = 16
	maxTargetLength = 2048
)

// Reasons a send did or did not deliver. They never contain caller data.
const (
	ReasonSent       = "sent"
	ReasonRefused    = "destination-refused"
	ReasonTimeout    = "timeout"
	ReasonConnection = "connection-failed"
	ReasonHTTPStatus = "http-status"
	ReasonRedirect   = "redirect-refused"
	ReasonInvalidURL = "invalid-target"
	// ReasonCancelled means the job was not sent: its schedule, approval,
	// target or claim changed after it was queued. It uses up no attempt.
	ReasonCancelled = "cancelled"
)

var errInvalidTarget = errors.New("use an http or https URL with a public host")

// ValidateTarget checks a webhook URL before it is stored. Host names are
// resolved and refused again at send time when they point at a non-public address.
func ValidateTarget(raw string) error {
	host, err := targetHost(raw)
	if err != nil {
		return err
	}

	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return errInvalidTarget
	}

	if addr, err := netip.ParseAddr(host); err == nil && !ssrf.IsPublicAddr(addr) {
		return errInvalidTarget
	}

	return nil
}

// targetHost checks the form of a webhook URL and returns its host.
func targetHost(raw string) (string, error) {
	if raw == "" || len(raw) > maxTargetLength || strings.ContainsFunc(raw, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return "", errInvalidTarget
	}

	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Opaque != "" {
		return "", errInvalidTarget
	}

	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" || strings.Contains(host, "%") || numericHost(host) {
		return "", errInvalidTarget
	}

	if port := u.Port(); port != "" {
		if number, err := strconv.Atoi(port); err != nil || number < 1 || number > 65535 {
			return "", errInvalidTarget
		}
	}

	return host, nil
}

// numericHost reports a host made only of numeric labels (decimal, octal or
// hex) that is not a canonical IPv4 address, such as 2130706433, 0x7f000001,
// 127.1 or 0177.0.0.1. Resolvers may read them as IPv4 addresses.
func numericHost(host string) bool {
	if addr, err := netip.ParseAddr(host); err == nil && addr.Is4() {
		return false
	}

	for label := range strings.SplitSeq(host, ".") {
		digits := label
		if lower := strings.ToLower(label); strings.HasPrefix(lower, "0x") {
			digits = lower[2:]
			if strings.Trim(digits, "0123456789abcdef") != "" {
				return false
			}
			continue
		}
		if digits == "" || strings.Trim(digits, "0123456789") != "" {
			return false
		}
	}

	return true
}

// Target is a webhook URL. It formats and marshals as its host only.
type Target struct{ url string }

func NewTarget(raw string) Target { return Target{url: raw} }

func (t Target) Host() string {
	u, err := url.Parse(t.url)
	if err != nil {
		return ""
	}

	return u.Hostname()
}

func (t Target) String() string               { return t.Host() }
func (t Target) GoString() string             { return "imagenotify.Target{" + t.Host() + "}" }
func (t Target) MarshalJSON() ([]byte, error) { return json.Marshal(t.Host()) }
func (t Target) MarshalText() ([]byte, error) { return []byte(t.Host()), nil }
func (t Target) Empty() bool                  { return t.url == "" }

// MaxEventWorkloads bounds the workloads listed in one event; WorkloadCount has the total.
const MaxEventWorkloads = 20

// Workload is one stack workload running an image with a newer registry digest.
type Workload struct {
	WorkloadKey   string `json:"workloadKey"`
	Name          string `json:"name"`
	Image         string `json:"image"`
	RunningDigest string `json:"runningDigest,omitempty"`
}

// Event is the webhook body. It contains no credentials or target data.
type Event struct {
	Event           string     `json:"event"`
	ID              string     `json:"id"`
	EnvironmentID   int        `json:"environmentId"`
	EnvironmentName string     `json:"environmentName,omitempty"`
	StackID         int        `json:"stackId"`
	Stack           string     `json:"stack"`
	Repository      string     `json:"repository"`
	Image           string     `json:"image"`
	Images          []string   `json:"images"`
	NewDigest       string     `json:"newDigest"`
	WorkloadKey     string     `json:"workloadKey"`
	Service         string     `json:"service"`
	RunningDigest   string     `json:"runningDigest,omitempty"`
	Workloads       []Workload `json:"workloads"`
	WorkloadCount   int        `json:"workloadCount"`
	Mode            string     `json:"mode"`
	DetectedAt      time.Time  `json:"detectedAt"`
}

// EventID is stable for one schedule, repository and digest, so receivers can
// recognise a retried delivery.
func EventID(registrationID, environmentID, stackID int, repository, digest string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{"vessel-image-update", strconv.Itoa(registrationID), strconv.Itoa(environmentID), strconv.Itoa(stackID), repository, digest}, "\x00")))

	return hex.EncodeToString(sum[:16])
}

// Job is one queued delivery. It holds the stored event, never the target:
// the worker resolves the current target right before sending.
type Job struct {
	RegistrationID int
	EnvironmentID  int
	StackID        int
	Repository     string
	Digest         string
	Attempt        int
	EventID        string
	Body           []byte
}

// Result is the outcome of one delivery attempt.
type Result struct {
	Job        Job
	Sent       bool
	Reason     string
	StatusCode int
	TargetHost string
}

// Resolver returns the current target of job, or false when the job must not
// be sent anymore.
type Resolver func(context.Context, Job) (Target, bool)

// Notifier delivers jobs from a small bounded queue on one worker, so a slow
// target never stalls the caller.
type Notifier struct {
	client   *http.Client
	validate func(string) error
	queue    chan Job
	resolve  Resolver
	record   func(Result)
}

// New creates a notifier that only connects to public addresses, follows no
// redirects and gives up after five seconds.
func New(resolve Resolver, record func(Result)) *Notifier {
	notifier := NewWithClient(&http.Client{Transport: ssrf.NewPublicTransport()}, resolve, record)
	notifier.validate = ValidateTarget

	return notifier
}

// NewWithClient uses client's transport instead of the public-only transport
// and only checks the form of target URLs, so it can reach local receivers.
// It exists for tests; production code uses New.
func NewWithClient(client *http.Client, resolve Resolver, record func(Result)) *Notifier {
	bounded := *client
	bounded.Timeout = sendTimeout
	bounded.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	validate := func(raw string) error {
		_, err := targetHost(raw)
		return err
	}

	return &Notifier{client: &bounded, validate: validate, queue: make(chan Job, queueSize), resolve: resolve, record: record}
}

// Start runs the worker until ctx ends. Jobs still queued then are dropped;
// their claims expire and are retried by a later run.
func (n *Notifier) Start(ctx context.Context) {
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case job := <-n.queue:
				target, ok := n.resolve(ctx, job)
				if !ok {
					n.record(Result{Job: job, Reason: ReasonCancelled})
					continue
				}
				n.record(n.Send(ctx, target, job))
			}
		}
	}()
}

// Free reports how many jobs can be queued without blocking. Only the worker
// removes jobs, so a single producer can rely on it.
func (n *Notifier) Free() int { return cap(n.queue) - len(n.queue) }

// Enqueue adds job without blocking. It reports false when the queue is full.
func (n *Notifier) Enqueue(job Job) bool {
	select {
	case n.queue <- job:
		return true
	default:
		return false
	}
}

// Send delivers one job to target synchronously.
func (n *Notifier) Send(ctx context.Context, target Target, job Job) Result {
	result := Result{Job: job, TargetHost: target.Host()}
	if n.validate(target.url) != nil {
		result.Reason = ReasonInvalidURL
		return result
	}

	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target.url, bytes.NewReader(job.Body))
	if err != nil {
		result.Reason = ReasonInvalidURL
		return result
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "Vessel-HQ-Image-Notifier/1")
	request.Header.Set("X-Vessel-Event", EventImageUpdateAvailable)
	request.Header.Set("X-Vessel-Event-Id", job.EventID)

	response, err := n.client.Do(request)
	if err != nil {
		// Transport errors embed the URL: classify, never return or log them.
		result.Reason = classify(err)
		return result
	}
	defer func() { _ = response.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, maxResponseBody))

	result.StatusCode = response.StatusCode
	switch {
	case response.StatusCode >= 200 && response.StatusCode < 300:
		result.Sent = true
		result.Reason = ReasonSent
	case response.StatusCode >= 300 && response.StatusCode < 400:
		result.Reason = ReasonRedirect
	default:
		result.Reason = ReasonHTTPStatus
	}

	return result
}

func classify(err error) string {
	var netErr net.Error
	switch {
	case errors.Is(err, ssrf.ErrDestinationRefused), errors.Is(err, ssrf.ErrNotAllowed):
		return ReasonRefused
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return ReasonTimeout
	default:
		return ReasonConnection
	}
}
