package nativeextensions

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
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
	t         *testing.T
	store     dataservices.DataStore
	record    domain.Record
	token     string
	reader    string
	reads     int
	digest    string
	paced     bool
	mu        sync.Mutex
	events    []imagenotify.Event
	paths     []string
	status    int
	server    *httptest.Server
	handler   *Handler
	hold      bool
	workloads func() []delivery.Image
	auth      *jwt.Service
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
		f.paths = append(f.paths, r.URL.Path)
		status := f.status
		if strings.HasSuffix(r.URL.Path, "/fail") {
			status = http.StatusInternalServerError
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(f.server.Close)

	f.workloads = func() []delivery.Image {
		return []delivery.Image{
			{WorkloadID: "c1", WorkloadKey: "1/web/app", Name: "app", Kind: "container", Reference: "nginx:1.27", Policy: "manual", Status: "outdated", RunningDigest: runningDigest, RegistryDigest: f.digest},
			{WorkloadID: "c2", WorkloadKey: "1/web/worker", Name: "worker", Kind: "container", Reference: "nginx:1.27", Policy: "manual", Status: "outdated", RunningDigest: runningDigest, RegistryDigest: f.digest},
			{WorkloadID: "c3", WorkloadKey: "1/web/cache", Name: "cache", Kind: "container", Reference: "redis:7", Policy: "manual", Status: "updated", RunningDigest: runningDigest, RegistryDigest: runningDigest},
		}
	}
	f.auth = auth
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
		return delivery.Snapshot{EnvironmentID: 1, StackID: 2, Name: "web", Version: "review", Images: f.workloads()}, nil
	}
	// Test hook: the production notifier refuses this loopback receiver.
	h.notifier = imagenotify.NewWithClient(f.server.Client(), h.resolveImageNotification, h.recordImageNotification)
	if !f.hold {
		h.notifier.Start(f.t.Context())
	}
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
		for _, delivery := range record.ImageNotification(1, 2).Deliveries {
			pending = pending || delivery.State == domain.NotifyPending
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

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestImageNotificationTargetIsWriteOnly(t *testing.T) {
	f := newNotificationFixture(t)
	// The notifier worker and this test both log, so the buffer needs a lock.
	var logs lockedBuffer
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
	f.handler.recordImageNotification(imagenotify.Result{Job: imagenotify.Job{RegistrationID: f.record.ID, EnvironmentID: 1, StackID: 2, Repository: "x"}, Reason: imagenotify.ReasonTimeout, TargetHost: "hooks.example.invalid"})

	empty := ""
	response = f.invoke(f.token, &automationInput{ImageAutomation: domain.ImageAutomation{Version: 2, Enabled: true, Mode: "monitor-only", IntervalMinutes: 10}, NotifyWebhookURL: &empty}, "stacks.images.configure")
	require.Equal(t, http.StatusOK, response.Code)
	require.Contains(t, response.Body.String(), `"notifyConfigured":false`)
	record, err := f.store.NativeExtension().Read(f.record.ID)
	require.NoError(t, err)
	require.Empty(t, record.ImageNotifications, "an empty target clears it with its delivery state")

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
	require.Equal(t, []string{"docker.io/library/nginx:1.27"}, event.Images)
	require.Equal(t, "docker.io/library/nginx", event.Repository)
	require.Equal(t, 2, event.WorkloadCount)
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

// failNextCommit makes the next transaction run its callback but not commit.
type failNextCommit struct {
	dataservices.DataStore
	fail bool
}

func (s *failNextCommit) UpdateTx(fn func(dataservices.DataStoreTx) error) error {
	if !s.fail {
		return s.DataStore.UpdateTx(fn)
	}
	s.fail = false
	return s.DataStore.UpdateTx(func(tx dataservices.DataStoreTx) error {
		if err := fn(tx); err != nil {
			return err
		}
		return errors.New("commit failed")
	})
}

func (f *notificationFixture) configure(version int, enabled bool, target *string) {
	response := f.invoke(f.token, &automationInput{ImageAutomation: domain.ImageAutomation{Version: version, Enabled: enabled, Mode: "monitor-only", IntervalMinutes: 5}, NotifyWebhookURL: target}, "stacks.images.configure")
	require.Equal(f.t, http.StatusOK, response.Code, response.Body.String())
}

func (f *notificationFixture) notification() domain.ImageNotification {
	record, err := f.store.NativeExtension().Read(f.record.ID)
	require.NoError(f.t, err)
	return record.ImageNotification(1, 2)
}

func TestImageNotificationsAreNotQueuedWhenTheClaimIsNotCommitted(t *testing.T) {
	f := newNotificationFixture(t)
	f.hold = true
	f.handler = f.newHandler(f.auth)
	target := publicTarget
	f.configure(0, true, &target)
	f.pointTargetAt(f.server.URL)

	failing := &failNextCommit{DataStore: f.store, fail: true}
	f.handler.DataStore = failing
	now := time.Now()
	f.handler.runImageAutomation(t.Context(), now)
	require.False(t, failing.fail, "the claim transaction ran")
	require.Equal(t, 16, f.handler.notifier.Free(), "nothing is queued for an uncommitted claim")
	require.Empty(t, f.notification().Deliveries)

	f.handler.notifier.Start(t.Context())
	f.run(now.Add(time.Minute))
	require.Len(t, f.received(), 1, "the next run claims and sends it")
}

func TestFailedImageNotificationsAreRetriedAfterTheWorkloadWasUpdated(t *testing.T) {
	f := newNotificationFixture(t)
	f.status = http.StatusInternalServerError
	target := publicTarget
	f.configure(0, true, &target)
	f.pointTargetAt(f.server.URL)

	now := time.Now()
	f.run(now)
	require.Len(t, f.received(), 1)

	// Automatic mode redeployed the workloads: they run the new digest now.
	f.status = http.StatusNoContent
	f.workloads = func() []delivery.Image {
		return []delivery.Image{{WorkloadID: "c9", WorkloadKey: "1/web/app", Name: "app", Kind: "container", Reference: "nginx:1.27", Policy: "manual", Status: "updated", RunningDigest: registryDigestA, RegistryDigest: registryDigestA}}
	}
	f.run(now.Add(5 * time.Minute))
	events := f.received()
	require.Len(t, events, 2, "the failed delivery is retried")
	require.Equal(t, events[0], events[1], "with the stored event")
	require.Equal(t, domain.NotifySent, f.notification().DeliveryState("docker.io/library/nginx", registryDigestA))

	f.run(now.Add(10 * time.Minute))
	require.Len(t, f.received(), 2)
}

func TestImageNotificationsBeyondTheQueueWaitWithoutUsingAttempts(t *testing.T) {
	f := newNotificationFixture(t)
	f.hold = true
	f.handler = f.newHandler(f.auth)
	f.workloads = func() []delivery.Image {
		var workloads []delivery.Image
		for i := range 20 {
			workloads = append(workloads, delivery.Image{WorkloadID: strconv.Itoa(i), WorkloadKey: fmt.Sprintf("1/web/s%d", i), Name: fmt.Sprintf("s%d", i), Kind: "container", Reference: fmt.Sprintf("example.com/team/app%d:1", i), Policy: "manual", Status: "outdated", RunningDigest: runningDigest, RegistryDigest: registryDigestA})
		}
		return workloads
	}
	target := publicTarget
	f.configure(0, true, &target)
	f.pointTargetAt(f.server.URL)

	now := time.Now()
	f.handler.runImageAutomation(t.Context(), now)
	claimed := 0
	for _, delivery := range f.notification().Deliveries {
		if delivery.State == domain.NotifyPending {
			claimed++
		} else {
			require.Zero(t, delivery.Attempts)
		}
	}
	require.Equal(t, 16, claimed, "only as many as the queue holds are claimed")

	f.handler.notifier.Start(t.Context())
	f.run(now.Add(time.Second))
	f.run(now.Add(5 * time.Minute))
	require.Len(t, f.received(), 20, "every digest is sent once")
	for _, entry := range f.notificationActivity() {
		require.Equal(t, "extension.images.notification.sent", entry["action"])
	}
	require.Len(t, f.notificationActivity(), 20)
}

func TestQueuedImageNotificationsAreRevalidatedBeforeSending(t *testing.T) {
	cases := map[string]func(f *notificationFixture){
		"target cleared": func(f *notificationFixture) {
			empty := ""
			f.configure(1, true, &empty)
		},
		"schedule disabled": func(f *notificationFixture) { f.configure(1, false, nil) },
		"approval revoked": func(f *notificationFixture) {
			record, err := f.store.NativeExtension().Read(f.record.ID)
			require.NoError(f.t, err)
			record.Status = "disabled"
			require.NoError(f.t, f.store.NativeExtension().Update(record.ID, record))
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			f := newNotificationFixture(t)
			f.hold = true
			f.handler = f.newHandler(f.auth)
			target := publicTarget
			f.configure(0, true, &target)
			f.pointTargetAt(f.server.URL)
			f.handler.runImageAutomation(t.Context(), time.Now())
			require.Zero(t, f.handler.notifier.Free()-15, "one job is queued")

			change(f)
			f.handler.notifier.Start(t.Context())
			require.Eventually(t, func() bool { return f.handler.notifier.Free() == 16 }, 5*time.Second, 10*time.Millisecond)
			time.Sleep(100 * time.Millisecond)
			require.Empty(t, f.received(), "nothing is sent after the change")
			require.Empty(t, f.notificationActivity(), "a cancelled send is not an attempt")
			for _, delivery := range f.notification().Deliveries {
				require.Zero(t, delivery.Attempts, "the claim was released")
			}
		})
	}

	t.Run("target replaced", func(t *testing.T) {
		f := newNotificationFixture(t)
		f.hold = true
		f.handler = f.newHandler(f.auth)
		target := publicTarget
		f.configure(0, true, &target)
		f.pointTargetAt(f.server.URL + "/old")
		f.handler.runImageAutomation(t.Context(), time.Now())
		f.pointTargetAt(f.server.URL + "/new")
		f.handler.notifier.Start(t.Context())
		require.Eventually(t, func() bool { return len(f.received()) == 1 }, 5*time.Second, 10*time.Millisecond)
		f.mu.Lock()
		defer f.mu.Unlock()
		require.Equal(t, []string{"/new"}, f.paths, "the current target is used")
	})
}

func TestImageNotificationsGroupTagsByRepositoryAndDigest(t *testing.T) {
	f := newNotificationFixture(t)
	f.workloads = func() []delivery.Image {
		return []delivery.Image{
			{WorkloadID: "c1", WorkloadKey: "1/web/app", Name: "app", Kind: "container", Reference: "nginx:1.27", Policy: "manual", Status: "outdated", RunningDigest: runningDigest, RegistryDigest: registryDigestA},
			{WorkloadID: "c2", WorkloadKey: "1/web/edge", Name: "edge", Kind: "container", Reference: "nginx:latest", Policy: "manual", Status: "outdated", RunningDigest: runningDigest, RegistryDigest: registryDigestA},
		}
	}
	target := publicTarget
	f.configure(0, true, &target)
	f.pointTargetAt(f.server.URL)

	f.run(time.Now())
	events := f.received()
	require.Len(t, events, 1, "two tags resolving to one digest send one notification")
	require.Equal(t, []string{"docker.io/library/nginx:1.27", "docker.io/library/nginx:latest"}, events[0].Images)
	require.Equal(t, 2, events[0].WorkloadCount)
	require.Equal(t, "docker.io/library/nginx:latest", events[0].Workloads[1].Image)
}

func TestACorrectedTargetReceivesAbandonedNotifications(t *testing.T) {
	f := newNotificationFixture(t)
	target := publicTarget
	f.configure(0, true, &target)
	f.pointTargetAt(f.server.URL + "/fail")

	now := time.Now()
	for run := range domain.NotifyMaxAttempts {
		f.run(now.Add(time.Duration(run*5) * time.Minute))
	}
	require.Equal(t, domain.NotifyAbandoned, f.notification().DeliveryState("docker.io/library/nginx", registryDigestA))

	corrected := "https://hooks.example.invalid/corrected"
	f.configure(1, true, &corrected)
	f.pointTargetAt(f.server.URL + "/ok")
	f.run(now.Add(time.Hour))
	f.mu.Lock()
	defer f.mu.Unlock()
	require.Equal(t, "/ok", f.paths[len(f.paths)-1], "the corrected target gets the update")
	require.Len(t, f.paths, domain.NotifyMaxAttempts+1)
}

// restoreFromBackup rewrites the stored registration as a backup does.
func (f *notificationFixture) restoreFromBackup() {
	record, err := f.store.NativeExtension().Read(f.record.ID)
	require.NoError(f.t, err)
	value, err := json.Marshal(record)
	require.NoError(f.t, err)
	value, changed, err := domain.StripNotificationTargets(value)
	require.NoError(f.t, err)
	require.True(f.t, changed)
	var restored domain.Record
	require.NoError(f.t, json.Unmarshal(value, &restored))
	require.NoError(f.t, f.store.NativeExtension().Update(restored.ID, &restored))
}

func TestARestoredScheduleAsksForItsWebhookAgain(t *testing.T) {
	f := newNotificationFixture(t)
	target := publicTarget
	f.configure(0, true, &target)
	f.pointTargetAt(f.server.URL + "/notify/" + notifySecret)
	f.restoreFromBackup()

	f.run(time.Now())
	require.Empty(t, f.received(), "nothing is sent without a target")
	require.Empty(t, f.notification().Deliveries)

	read := f.invoke(f.token, nil, "stacks.images.read")
	require.Equal(t, http.StatusOK, read.Code)
	require.Contains(t, read.Body.String(), `"notifyConfigured":false`)
	require.Contains(t, read.Body.String(), `"notifyNeedsConfiguration":true`)
	require.NotContains(t, read.Body.String(), notifySecret)

	// Saving the schedule without a target keeps the flag.
	f.configure(1, true, nil)
	require.True(t, f.schedule().NotifyNeedsConfiguration)
	require.False(t, f.schedule().NotifyConfigured)

	// Entering a target clears it.
	f.configure(2, true, &target)
	require.True(t, f.schedule().NotifyConfigured)
	require.False(t, f.schedule().NotifyNeedsConfiguration)

	// So does removing the webhook.
	f.restoreFromBackup()
	empty := ""
	f.configure(3, true, &empty)
	require.False(t, f.schedule().NotifyConfigured)
	require.False(t, f.schedule().NotifyNeedsConfiguration)
}
