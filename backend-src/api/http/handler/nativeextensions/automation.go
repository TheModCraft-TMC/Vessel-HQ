package nativeextensions

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/mux"
	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/docker/images"
	"github.com/portainer/portainer/api/http/security"
	domain "github.com/portainer/portainer/api/nativeextensions"
	"github.com/portainer/portainer/api/nativeextensions/delivery"
	"github.com/portainer/portainer/api/nativeextensions/imagenotify"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
	"github.com/portainer/portainer/pkg/libhttp/response"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

// registryLookupInterval spaces scheduled registry lookups per registry host,
// shared by all schedules, in addition to the per-check concurrency and time limits.
const registryLookupInterval = 250 * time.Millisecond

type automationContextKey struct{}
type automationBinding struct{ Version int }

// automationInput is the stacks.images.configure payload: the schedule plus an
// optional webhook target. NotifyWebhookURL is write-only: omitted or null
// keeps the stored target, "" removes it.
type automationInput struct {
	domain.ImageAutomation
	NotifyWebhookURL *string `json:"notifyWebhookUrl,omitempty"`
}

func (h *Handler) configureImageAutomation(w http.ResponseWriter, r *http.Request, p invokePayload, record domain.Record) *httperror.HandlerError {
	if p.Automation == nil {
		return httperror.BadRequest("Image update policy required", nil)
	}
	var target *string
	if p.Automation.NotifyWebhookURL != nil {
		value := strings.TrimSpace(*p.Automation.NotifyWebhookURL)
		// The value is a secret: the error names the rule, never the input.
		if value != "" && imagenotify.ValidateTarget(value) != nil {
			return httperror.BadRequest("Use an http or https webhook URL with a public host", nil)
		}
		target = &value
	}
	user, _ := security.RetrieveRestrictedRequestContext(r)
	config := domain.ImageAutomation{Version: p.Automation.Version + 1, Enabled: p.Automation.Enabled, Mode: p.Automation.Mode, IntervalMinutes: p.Automation.IntervalMinutes, EnvironmentID: p.EnvironmentID, StackID: p.StackID, ConfiguredBy: int(user.UserID)}
	if !config.Valid() {
		return httperror.BadRequest("Use monitor-only or automatic mode and an interval of 5–1440 minutes", nil)
	}
	err := h.DataStore.UpdateTx(func(tx dataservices.DataStoreTx) error {
		current, err := tx.NativeExtension().Read(record.ID)
		if err != nil {
			return err
		}
		if current.Revision != record.Revision || current.Manifest.PackageDigest != record.Manifest.PackageDigest || domain.Authorize(*current, "ui.native", 0) != nil || domain.AuthorizeStackCapability(*current, "stacks.images.configure", p.EnvironmentID, p.StackID) != nil {
			return httperror.Conflict("Extension approval changed", nil)
		}
		version := 0
		if existing := current.ImageSchedule(p.EnvironmentID, p.StackID); existing != nil {
			version = existing.Version
		}
		if version != p.Automation.Version {
			return httperror.Conflict("Image update policy changed; refresh before saving", nil)
		}
		if config.Enabled {
			for _, capability := range []string{"stacks.images.read", "stacks.images.auto-update"} {
				if domain.AuthorizeStackCapability(*current, capability, p.EnvironmentID, p.StackID) != nil {
					return httperror.Forbidden("Explicit background image-check grant required", nil)
				}
			}
			if config.Mode == "automatic" && domain.AuthorizeStackCapability(*current, "stacks.images.update", p.EnvironmentID, p.StackID) != nil {
				return httperror.Forbidden("Explicit image update grant required", nil)
			}
		}
		notification := current.ImageNotification(p.EnvironmentID, p.StackID)
		if target != nil {
			notification.WebhookURL = *target
			current.SetImageNotification(notification)
		}
		config.NotifyConfigured = notification.WebhookURL != ""
		current.SetImageSchedule(config)
		if err := tx.NativeExtension().Update(current.ID, current); err != nil {
			return err
		}
		return audit(tx, r, "extension.images.policy", *current)
	})
	return response.TxResponse(w, config, err)
}

// StartImageAutomation runs only explicitly enabled, currently approved host jobs.
// The server context owns shutdown. No extension binaries or credentials are used.
func (h *Handler) StartImageAutomation(ctx context.Context) {
	if h.notifier == nil {
		h.notifier = imagenotify.New(h.recordImageNotification)
		h.notifier.Start(ctx)
	}
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				h.runImageAutomation(ctx, now)
			}
		}
	}()
}
func (h *Handler) runImageAutomation(ctx context.Context, now time.Time) {
	records, err := h.DataStore.NativeExtension().ReadAll()
	if err != nil {
		return
	}
	for _, record := range records {
		if ctx.Err() != nil {
			return
		}
		for _, policy := range record.ImageSchedules() {
			if ctx.Err() != nil {
				return
			}
			h.runImageSchedule(ctx, now, record, policy)
		}
	}
}

func (h *Handler) runImageSchedule(ctx context.Context, now time.Time, record domain.Record, policy domain.ImageAutomation) {
	if !policy.Enabled || !policy.Valid() || now.Unix()-policy.LastCheck < int64(policy.IntervalMinutes*60) {
		return
	}
	if domain.Authorize(record, "ui.native", 0) != nil || domain.AuthorizeStackCapability(record, "stacks.images.auto-update", policy.EnvironmentID, policy.StackID) != nil || domain.AuthorizeStackCapability(record, "stacks.images.read", policy.EnvironmentID, policy.StackID) != nil {
		return
	}
	user, err := h.DataStore.User().Read(portainer.UserID(policy.ConfiguredBy))
	if err != nil || user.Role != portainer.AdministratorRole {
		return
	}
	if h.AuthorizeUser == nil || h.AuthorizeUser(ctx, int(user.ID), policy.EnvironmentID, policy.StackID) != nil || h.DeliveryRead == nil {
		return
	}
	auditBytes, _ := json.Marshal(map[string]any{"extensionId": record.Manifest.ID, "revision": record.Revision, "environmentId": policy.EnvironmentID, "stackId": policy.StackID, "policyVersion": policy.Version, "mode": policy.Mode})
	if err := h.DataStore.ActivityLog().Create(&portainer.ActivityLog{Timestamp: now.Unix(), Username: user.Username, Action: "extension.images.scheduled-check", Context: "native-extensions", Payload: base64.StdEncoding.EncodeToString(auditBytes)}); err != nil {
		return
	}
	runCtx, cancel := context.WithTimeout(images.WithRegistryPacer(ctx, h.registryPacer), 2*time.Minute)
	snapshot, err := h.DeliveryRead(runCtx, policy.EnvironmentID, policy.StackID, true)
	checked := err == nil
	outcome := "checked"
	if err != nil {
		outcome = "check-failed"
	} else {
		outdated := false
		blocked := len(snapshot.Images) == 0
		for _, image := range snapshot.Images {
			if image.Status == "outdated" {
				outdated = true
			}
			if image.Policy != "manual" || (image.Status != "updated" && image.Status != "outdated") {
				blocked = true
			}
		}
		if outdated {
			outcome = "update-available"
		}
		if outdated && policy.Mode == "automatic" {
			if blocked {
				outcome = "blocked-by-policy"
			} else {
				request, _ := http.NewRequestWithContext(context.WithValue(runCtx, automationContextKey{}, automationBinding{Version: policy.Version}), http.MethodPost, "http://localhost/native-extensions/"+strconv.Itoa(record.ID)+"/invoke", nil)
				// Existing deployment authorization consumes TokenData. This is an
				// in-process identity reconstructed from the freshly checked policy owner;
				// no JWT/API credential is created or exposed to extension code.
				request = request.WithContext(security.StoreTokenData(request, &portainer.TokenData{ID: user.ID, Role: user.Role}))
				request = request.WithContext(security.StoreRestrictedRequestContext(request, &security.RestrictedRequestContext{IsAdmin: true, UserID: user.ID, User: user}))
				request = mux.SetURLVars(request, map[string]string{"id": strconv.Itoa(record.ID)})
				sink := &discardDeploymentResponse{header: http.Header{}}
				err := h.invokeDelivery(sink, request, invokePayload{Revision: record.Revision, PackageDigest: record.Manifest.PackageDigest, Operation: "stacks.images.update", EnvironmentID: policy.EnvironmentID, StackID: policy.StackID, Version: snapshot.Version})
				outcome = "deployment-accepted"
				if err != nil {
					outcome = "deployment-not-confirmed"
				}
			}
		}
	}
	cancel()
	var claims []domain.NotifyClaim
	var target string
	candidates, seen := notifyCandidates(snapshot.Images)
	_ = h.DataStore.UpdateTx(func(tx dataservices.DataStoreTx) error {
		claims, target = nil, ""
		current, err := tx.NativeExtension().Read(record.ID)
		if err != nil {
			return err
		}
		saved := current.ImageSchedule(policy.EnvironmentID, policy.StackID)
		if current.Revision != record.Revision || saved == nil || saved.Version != policy.Version {
			return nil
		}
		saved.LastCheck = now.Unix()
		saved.LastOutcome = outcome
		current.SetImageSchedule(*saved)
		if notification := current.ImageNotification(policy.EnvironmentID, policy.StackID); checked && h.notifier != nil && notification.WebhookURL != "" {
			claims = notification.Claim(candidates, seen, now)
			target = notification.WebhookURL
			current.SetImageNotification(notification)
		}
		return tx.NativeExtension().Update(current.ID, current)
	})
	// Sends are queued only after the claims are committed, never inside the transaction.
	if len(claims) > 0 {
		h.queueImageNotifications(record, policy, user.Username, snapshot, imagenotify.NewTarget(target), claims, now)
	}
}

// notifyCandidates returns, per image reference, the newer registry digest that
// checked workloads do not run, and every image reference that was seen.
func notifyCandidates(workloads []delivery.Image) ([]domain.NotifyCandidate, map[string]bool) {
	var candidates []domain.NotifyCandidate
	seen := map[string]bool{}
	for _, workload := range workloads {
		image := notifyImage(workload.Reference)
		if image == "" {
			continue
		}
		seen[image] = true
		if workload.Status != "outdated" || workload.Policy == "excluded" || workload.RegistryDigest == "" || workload.RegistryDigest == workload.RunningDigest {
			continue
		}
		known := false
		for _, candidate := range candidates {
			known = known || candidate.Image == image
		}
		if !known {
			candidates = append(candidates, domain.NotifyCandidate{Image: image, Digest: workload.RegistryDigest})
		}
	}
	return candidates, seen
}

func notifyImage(ref string) string {
	parsed, err := images.ParseImage(images.ParseImageOptions{Name: ref})
	if err != nil {
		return ""
	}
	if err := parsed.TrimDigest(); err != nil {
		return ""
	}
	return parsed.FullName()
}

func (h *Handler) queueImageNotifications(record domain.Record, policy domain.ImageAutomation, username string, snapshot delivery.Snapshot, target imagenotify.Target, claims []domain.NotifyClaim, now time.Time) {
	environmentName := ""
	_ = h.DataStore.ViewTx(func(tx dataservices.DataStoreTx) error {
		endpoint, err := tx.Endpoint().Endpoint(portainer.EndpointID(policy.EnvironmentID))
		if err == nil {
			environmentName = endpoint.Name
		}
		return err
	})
	for _, claim := range claims {
		event := imagenotify.Event{Event: imagenotify.EventImageUpdateAvailable, ID: imagenotify.EventID(record.ID, policy.EnvironmentID, policy.StackID, claim.Image, claim.Digest), EnvironmentID: policy.EnvironmentID, EnvironmentName: environmentName, StackID: policy.StackID, Stack: snapshot.Name, Image: claim.Image, NewDigest: claim.Digest, Workloads: []imagenotify.Workload{}, Mode: policy.Mode, DetectedAt: now.UTC()}
		if parsed, err := images.ParseImage(images.ParseImageOptions{Name: claim.Image}); err == nil {
			event.Repository = parsed.Name()
		}
		for _, workload := range snapshot.Images {
			if notifyImage(workload.Reference) == claim.Image && workload.RegistryDigest == claim.Digest && workload.RunningDigest != claim.Digest {
				event.Workloads = append(event.Workloads, imagenotify.Workload{WorkloadKey: workload.WorkloadKey, Name: workload.Name, RunningDigest: workload.RunningDigest})
			}
		}
		if len(event.Workloads) > 0 {
			event.WorkloadKey = event.Workloads[0].WorkloadKey
			event.Service = event.Workloads[0].Name
			event.RunningDigest = event.Workloads[0].RunningDigest
		}
		job := imagenotify.Job{Target: target, Event: event, Attempt: claim.Attempt, RegistrationID: record.ID, Username: username}
		if !h.notifier.Enqueue(job) {
			h.recordImageNotification(imagenotify.Result{Job: job, Reason: imagenotify.ReasonQueueFull})
		}
	}
}

// recordImageNotification settles a delivery attempt and audits it. Neither
// the activity entry nor the log line contains the target URL.
func (h *Handler) recordImageNotification(result imagenotify.Result) {
	job := result.Job
	claim := domain.NotifyClaim{Image: job.Event.Image, Digest: job.Event.NewDigest, Attempt: job.Attempt}
	now := time.Now()
	state := ""
	err := h.DataStore.UpdateTx(func(tx dataservices.DataStoreTx) error {
		current, err := tx.NativeExtension().Read(job.RegistrationID)
		if err != nil {
			return err
		}
		notification := current.ImageNotification(job.Event.EnvironmentID, job.Event.StackID)
		if notification.Settle(claim, result.Sent, now) {
			current.SetImageNotification(notification)
			if err := tx.NativeExtension().Update(current.ID, current); err != nil {
				return err
			}
		}
		for _, image := range notification.Images {
			if image.Image == claim.Image && image.Digest == claim.Digest {
				state = image.State
			}
		}
		action := "extension.images.notification.failed"
		if result.Sent {
			action = "extension.images.notification.sent"
		}
		payload, err := json.Marshal(map[string]any{"extensionId": current.Manifest.ID, "revision": current.Revision, "environmentId": job.Event.EnvironmentID, "stackId": job.Event.StackID, "image": claim.Image, "newDigest": claim.Digest, "eventId": job.Event.ID, "attempt": claim.Attempt, "maxAttempts": domain.NotifyMaxAttempts, "reason": result.Reason, "statusCode": result.StatusCode, "state": state})
		if err != nil {
			return err
		}
		return tx.ActivityLog().Create(&portainer.ActivityLog{Timestamp: now.Unix(), Username: job.Username, Action: action, Context: "native-extensions", Payload: base64.StdEncoding.EncodeToString(payload)})
	})
	level := zerolog.DebugLevel
	if !result.Sent {
		level = zerolog.WarnLevel
	}
	log.WithLevel(level).Str("target_host", job.Target.Host()).Int("environment_id", job.Event.EnvironmentID).Int("stack_id", job.Event.StackID).Str("image", claim.Image).Int("attempt", claim.Attempt).Str("reason", result.Reason).Int("status_code", result.StatusCode).Str("state", state).AnErr("record_error", err).Msg("image update notification")
}
