package nativeextensions

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/apikey"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/datastore"
	"github.com/portainer/portainer/api/docker/images"
	"github.com/portainer/portainer/api/http/security"
	"github.com/portainer/portainer/api/jwt"
	domain "github.com/portainer/portainer/api/nativeextensions"
	"github.com/portainer/portainer/api/nativeextensions/delivery"
	"github.com/portainer/portainer/api/nativeextensions/imagenotify"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	notifySecret    = "T0KEN-s3cret"
	publicTarget    = "https://hooks.example.invalid/notify/" + notifySecret
	runningDigest   = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	registryDigestA = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	registryDigestB = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

type notificationFixture struct {
	t       *testing.T
	store   dataservices.DataStore
	record  domain.Record
	token   string
	reader  string
	reads   int
	digest  string
	paced   bool
	mu      sync.Mutex
	events  []imagenotify.Event
	status  int
	server  *httptest.Server
	handler *Handler
}

func newNotificationFixture(t *testing.T) *notificationFixture {
	f := &notificationFixture{t: t, digest: registryDigestA, status: http.StatusNoContent}
	_, store := datastore.MustNewTestStore(t, true, false)
	f.store = store
	admin := &portainer.User{Username: "admin", Role: portainer.AdministratorRole}
	reader := &portainer.User{Username: "reader", Role: portainer.StandardUserRole}
	require.NoError(t, store.User().Create(admin))
	require.NoError(t, store.User().Create(reader))
	require.NoError(t, store.Endpoint().Create(&portainer.Endpoint{ID: 1, Name: "production"}))
	auth, err := jwt.NewService("1h", store)
	require.NoError(t, err)
	f.token, _, err = auth.GenerateToken(&portainer.TokenData{ID: admin.ID, Role: admin.Role})
	require.NoError(t, err)
	f.reader, _, err = auth.GenerateToken(&portainer.TokenData{ID: reader.ID, Role: reader.Role})
	require.NoError(t, err)

	permissions := []domain.Permission{{Capability: "ui.native"}}
	for _, capability := range []string{"stacks.images.read", "stacks.images.configure", "stacks.images.auto-update"} {
		permissions = append(permissions, domain.Permission{Capability: capability, EnvironmentIDs: []int{1}, StackIDs: []int{2}})
	}
	f.record = domain.Record{Revision: 1, Status: "approved", TrustedNativeUI: true, Grants: permissions, Manifest: domain.Manifest{ID: "org.example.images", Name: "Images", Version: "1", APIVersion: "v1", PackageDigest: "sha256:" + strings.Repeat("a", 64), Permissions: permissions}}
	require.NoError(t, store.NativeExtension().Create(&f.record))

	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var event imagenotify.Event
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&event))
		f.mu.Lock()
		defer f.mu.Unlock()
		f.events = append(f.events, event)
		w.WriteHeader(f.status)
	}))
	t.Cleanup(f.server.Close)

	f.handler = f.newHandler(auth)
	return f
}

// newHandler builds a handler as a server start does: same datastore, fresh memory.
func (f *notificationFixture) newHandler(auth *jwt.Service) *Handler {
	h := NewHandler(security.NewRequestBouncer(f.t.Context(), f.store, auth, apikey.NewAPIKeyService(nil, nil)))
	h.DataStore = f.store
	h.AuthorizeUser = func(_ context.Context, _ int, env, stack int) error {
		if env != 1 || stack != 2 {
			return domain.ErrDenied
		}
		return nil
	}
	h.DeliveryRead = func(ctx context.Context, env, stack int, checkImages bool) (delivery.Snapshot, error) {
		f.reads++
		start := time.Now()
		require.NoError(f.t, images.PaceRegistry(ctx, "registry.example.com"))
		require.NoError(f.t, images.PaceRegistry(ctx, "registry.example.com"))
		f.paced = time.Since(start) >= registryLookupInterval/2
		return delivery.Snapshot{EnvironmentID: 1, StackID: 2, Name: "web", Version: "review", Images: []delivery.Image{
			{WorkloadID: "c1", WorkloadKey: "1/web/app", Name: "app", Kind: "container", Reference: "nginx:1.27", Policy: "manual", Status: "outdated", RunningDigest: runningDigest, RegistryDigest: f.digest},
			{WorkloadID: "c2", WorkloadKey: "1/web/worker", Name: "worker", Kind: "container", Reference: "nginx:1.27", Policy: "manual", Status: "outdated", RunningDigest: runningDigest, RegistryDigest: f.digest},
			{WorkloadID: "c3", WorkloadKey: "1/web/cache", Name: "cache", Kind: "container", Reference: "redis:7", Policy: "manual", Status: "updated", RunningDigest: runningDigest, RegistryDigest: runningDigest},
		}}, nil
	}
	// Test hook: the production notifier refuses this loopback receiver.
	h.notifier = imagenotify.NewWithClient(f.server.Client(), h.recordImageNotification)
	h.notifier.Start(f.t.Context())
	return h
}

func (f *notificationFixture) invoke(token string, automation *automationInput, operation string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(invokePayload{Revision: f.record.Revision, PackageDigest: f.record.Manifest.PackageDigest, EnvironmentID: 1, StackID: 2, Operation: operation, Automation: automation})
	r := httptest.NewRequest(http.MethodPost, "/native-extensions/1/invoke", bytes.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	return w
}

func (f *notificationFixture) schedule() domain.ImageAutomation {
	record, err := f.store.NativeExtension().Read(f.record.ID)
	require.NoError(f.t, err)
	return *record.ImageSchedule(1, 2)
}

// pointTargetAt replaces the stored target directly: configuration refuses loopback receivers.
func (f *notificationFixture) pointTargetAt(url string) {
	record, err := f.store.NativeExtension().Read(f.record.ID)
	require.NoError(f.t, err)
	notification := record.ImageNotification(1, 2)
	notification.WebhookURL = url
	record.SetImageNotification(notification)
	require.NoError(f.t, f.store.NativeExtension().Update(record.ID, record))
}

func (f *notificationFixture) notificationActivity() []map[string]any {
	entries, err := f.store.ActivityLog().ReadAll()
	require.NoError(f.t, err)
	var result []map[string]any
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Action, "extension.images.notification.") {
			continue
		}
		bytes, err := base64.StdEncoding.DecodeString(entry.Payload)
		require.NoError(f.t, err)
		var payload map[string]any
		require.NoError(f.t, json.Unmarshal(bytes, &payload))
		payload["action"] = entry.Action
		result = append(result, payload)
	}
	return result
}

// run executes one scheduler pass and waits until its queued sends are recorded.
func (f *notificationFixture) run(now time.Time) {
	before := len(f.notificationActivity())
	f.handler.runImageAutomation(f.t.Context(), now)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		record, err := f.store.NativeExtension().Read(f.record.ID)
		require.NoError(f.t, err)
		pending := false
		for _, image := range record.ImageNotification(1, 2).Images {
			pending = pending || image.State == domain.NotifyPending
		}
		if !pending && len(f.notificationActivity()) >= before {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.t.Fatal("queued notifications were not recorded")
}

func (f *notificationFixture) received() []imagenotify.Event {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]imagenotify.Event(nil), f.events...)
}

func TestImageNotificationTargetIsWriteOnly(t *testing.T) {
	f := newNotificationFixture(t)
	var logs bytes.Buffer
	previous := log.Logger
	log.Logger = zerolog.New(&logs).Level(zerolog.DebugLevel)
	defer func() { log.Logger = previous }()

	target := publicTarget
	invalid := "http://127.0.0.1:9000/" + notifySecret
	response := f.invoke(f.token, &automationInput{ImageAutomation: domain.ImageAutomation{Enabled: true, Mode: "monitor-only", IntervalMinutes: 5}, NotifyWebhookURL: &invalid}, "stacks.images.configure")
	require.Equal(t, http.StatusBadRequest, response.Code)
	require.NotContains(t, response.Body.String(), notifySecret)
	for _, refused := range []string{"http://169.254.169.254/latest/meta-data/", "http://10.0.0.8/hook", "http://localhost:8080/hook", "ftp://hooks.example.com/hook"} {
		require.Equal(t, http.StatusBadRequest, f.invoke(f.token, &automationInput{ImageAutomation: domain.ImageAutomation{Enabled: true, Mode: "monitor-only", IntervalMinutes: 5}, NotifyWebhookURL: &refused}, "stacks.images.configure").Code, refused)
	}

	require.Equal(t, http.StatusForbidden, f.invoke(f.reader, &automationInput{ImageAutomation: domain.ImageAutomation{Enabled: true, Mode: "monitor-only", IntervalMinutes: 5}, NotifyWebhookURL: &target}, "stacks.images.configure").Code, "only administrators set targets")

	response = f.invoke(f.token, &automationInput{ImageAutomation: domain.ImageAutomation{Enabled: true, Mode: "monitor-only", IntervalMinutes: 5}, NotifyWebhookURL: &target}, "stacks.images.configure")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), `"notifyConfigured":true`)

	// Reconfiguring without a target keeps it.
	response = f.invoke(f.token, &automationInput{ImageAutomation: domain.ImageAutomation{Version: 1, Enabled: true, Mode: "monitor-only", IntervalMinutes: 10}}, "stacks.images.configure")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.True(t, f.schedule().NotifyConfigured)

	read := f.invoke(f.token, nil, "stacks.images.read")
	require.Equal(t, http.StatusOK, read.Code)
	require.Contains(t, read.Body.String(), `"notifyConfigured":true`)

	list := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/native-extensions", nil)
	request.Header.Set("Authorization", "Bearer "+f.token)
	f.handler.ServeHTTP(list, request)
	require.Equal(t, http.StatusOK, list.Code)
	require.Contains(t, list.Body.String(), `"notifyConfigured":true`)

	f.pointTargetAt(f.server.URL + "/notify/" + notifySecret)
	f.run(time.Now())
	require.Len(t, f.received(), 1)
	f.handler.recordImageNotification(imagenotify.Result{Job: imagenotify.Job{Target: imagenotify.NewTarget(publicTarget), RegistrationID: f.record.ID, Event: imagenotify.Event{EnvironmentID: 1, StackID: 2, Image: "x"}}, Reason: imagenotify.ReasonTimeout})

	empty := ""
	response = f.invoke(f.token, &automationInput{ImageAutomation: domain.ImageAutomation{Version: 2, Enabled: true, Mode: "monitor-only", IntervalMinutes: 10}, NotifyWebhookURL: &empty}, "stacks.images.configure")
	require.Equal(t, http.StatusOK, response.Code)
	require.Contains(t, response.Body.String(), `"notifyConfigured":false`)
	record, err := f.store.NativeExtension().Read(f.record.ID)
	require.NoError(t, err)
	require.Empty(t, record.ImageNotification(1, 2).WebhookURL, "an empty target clears it")

	entries, err := f.store.ActivityLog().ReadAll()
	require.NoError(t, err)
	require.NotEmpty(t, entries)
	for _, entry := range entries {
		payload, err := base64.StdEncoding.DecodeString(entry.Payload)
		require.NoError(t, err)
		require.NotContains(t, string(payload), notifySecret, entry.Action)
		require.NotContains(t, string(payload), "hooks.example.invalid", entry.Action)
		require.NotContains(t, string(payload), "127.0.0.1", entry.Action)
	}
	for _, body := range []string{response.Body.String(), read.Body.String(), list.Body.String()} {
		require.NotContains(t, body, notifySecret)
		require.NotContains(t, body, "webhookUrl")
		require.NotContains(t, body, "imageNotifications")
	}
	require.Contains(t, logs.String(), "image update notification", "the sends were logged")
	require.NotContains(t, logs.String(), notifySecret)
	require.NotContains(t, logs.String(), "/notify/")
}

func TestImageNotificationsSendOncePerNewDigest(t *testing.T) {
	f := newNotificationFixture(t)
	target := publicTarget
	require.Equal(t, http.StatusOK, f.invoke(f.token, &automationInput{ImageAutomation: domain.ImageAutomation{Enabled: true, Mode: "monitor-only", IntervalMinutes: 5}, NotifyWebhookURL: &target}, "stacks.images.configure").Code)
	f.pointTargetAt(f.server.URL + "/notify/" + notifySecret)

	now := time.Now()
	f.run(now)
	events := f.received()
	require.Len(t, events, 1, "one notification per image and new digest, not per workload")
	event := events[0]
	require.Equal(t, imagenotify.EventImageUpdateAvailable, event.Event)
	require.Equal(t, 1, event.EnvironmentID)
	require.Equal(t, "production", event.EnvironmentName)
	require.Equal(t, 2, event.StackID)
	require.Equal(t, "web", event.Stack)
	require.Equal(t, "docker.io/library/nginx:1.27", event.Image)
	require.Equal(t, "docker.io/library/nginx", event.Repository)
	require.Equal(t, registryDigestA, event.NewDigest)
	require.Equal(t, runningDigest, event.RunningDigest)
	require.Equal(t, "1/web/app", event.WorkloadKey)
	require.Equal(t, "app", event.Service)
	require.Len(t, event.Workloads, 2)
	require.Equal(t, "monitor-only", event.Mode)
	require.True(t, f.paced, "scheduled checks pace registry lookups")

	f.run(now.Add(5 * time.Minute))
	require.Len(t, f.received(), 1, "the same digest is not notified again")

	// A restart: new handler and notifier on the same datastore.
	auth, err := jwt.NewService("1h", f.store)
	require.NoError(t, err)
	f.handler = f.newHandler(auth)
	f.run(now.Add(10 * time.Minute))
	require.Len(t, f.received(), 1, "the dedupe state is durable")

	f.digest = registryDigestB
	f.run(now.Add(15 * time.Minute))
	events = f.received()
	require.Len(t, events, 2, "a newer digest is notified")
	require.Equal(t, registryDigestB, events[1].NewDigest)

	activity := f.notificationActivity()
	require.Len(t, activity, 2)
	for _, entry := range activity {
		require.Equal(t, "extension.images.notification.sent", entry["action"])
		require.Equal(t, "sent", entry["state"])
	}
}

func TestImageNotificationRetriesAreBoundedAcrossRuns(t *testing.T) {
	f := newNotificationFixture(t)
	f.status = http.StatusInternalServerError
	target := publicTarget
	require.Equal(t, http.StatusOK, f.invoke(f.token, &automationInput{ImageAutomation: domain.ImageAutomation{Enabled: true, Mode: "monitor-only", IntervalMinutes: 5}, NotifyWebhookURL: &target}, "stacks.images.configure").Code)
	f.pointTargetAt(f.server.URL + "/notify/" + notifySecret)

	now := time.Now()
	for run := range domain.NotifyMaxAttempts + 2 {
		f.run(now.Add(time.Duration(run*5) * time.Minute))
	}
	require.Len(t, f.received(), domain.NotifyMaxAttempts, "a failing target gets a bounded number of attempts")

	activity := f.notificationActivity()
	require.Len(t, activity, domain.NotifyMaxAttempts)
	for i, entry := range activity {
		require.Equal(t, "extension.images.notification.failed", entry["action"])
		require.Equal(t, imagenotify.ReasonHTTPStatus, entry["reason"])
		require.EqualValues(t, i+1, entry["attempt"])
	}
	require.Equal(t, domain.NotifyAbandoned, activity[len(activity)-1]["state"])
}

func TestDisabledImageSchedulesMakeNoRegistryCalls(t *testing.T) {
	f := newNotificationFixture(t)
	target := publicTarget
	require.Equal(t, http.StatusOK, f.invoke(f.token, &automationInput{ImageAutomation: domain.ImageAutomation{Enabled: false, Mode: "monitor-only", IntervalMinutes: 5}, NotifyWebhookURL: &target}, "stacks.images.configure").Code)
	f.pointTargetAt(f.server.URL)

	now := time.Now()
	for run := range 3 {
		f.handler.runImageAutomation(t.Context(), now.Add(time.Duration(run)*time.Hour))
	}
	require.Zero(t, f.reads, "disabled schedules never check images")
	require.Empty(t, f.received())

	require.Equal(t, http.StatusOK, f.invoke(f.token, &automationInput{ImageAutomation: domain.ImageAutomation{Version: 1, Enabled: true, Mode: "monitor-only", IntervalMinutes: 5}}, "stacks.images.configure").Code)
	f.run(now.Add(4 * time.Hour))
	require.Equal(t, 1, f.reads)
	require.Len(t, f.received(), 1)
}
