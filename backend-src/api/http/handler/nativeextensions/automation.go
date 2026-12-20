package nativeextensions

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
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
		version, needsTarget := 0, false
		if existing := current.ImageSchedule(p.EnvironmentID, p.StackID); existing != nil {
			version, needsTarget = existing.Version, existing.NotifyNeedsConfiguration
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
			notification.SetTarget(*target)
			current.SetImageNotification(notification)
		}
		config.NotifyConfigured = notification.WebhookURL != ""
		// A target left out of a restored backup stays flagged until the
		// administrator enters one or removes the webhook.
		config.NotifyNeedsConfiguration = needsTarget && target == nil && !config.NotifyConfigured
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
		h.notifier = imagenotify.New(h.resolveImageNotification, h.recordImageNotification)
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
			if image.Policy == delivery.PolicyPinned {
				continue
			}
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
	// Events are built before the transaction; sends are queued only after it
	// commits, never inside it. Failed deliveries are retried whatever the
	// check found, so they are claimed even when it failed.
	var candidates []domain.NotifyCandidate
	if checked {
		candidates = h.notifyCandidates(record, policy, snapshot, now)
	}
	var claims []domain.NotifyClaim
	commitErr := h.DataStore.UpdateTx(func(tx dataservices.DataStoreTx) error {
		claims = nil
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
		if notification := current.ImageNotification(policy.EnvironmentID, policy.StackID); h.notifier != nil && notification.WebhookURL != "" {
			// Claim no more than the queue takes: unclaimed deliveries wait for the next run.
			claims = notification.Claim(candidates, h.notifier.Free(), now)
			current.SetImageNotification(notification)
		}
		return tx.NativeExtension().Update(current.ID, current)
	})
	if commitErr != nil {
		return
	}
	for _, claim := range claims {
		job := imagenotify.Job{RegistrationID: record.ID, EnvironmentID: policy.EnvironmentID, StackID: policy.StackID, Repository: claim.Repository, Digest: claim.Digest, Attempt: claim.Attempt, EventID: imagenotify.EventID(record.ID, policy.EnvironmentID, policy.StackID, claim.Repository, claim.Digest), Body: claim.Event}
		if !h.notifier.Enqueue(job) {
			h.releaseImageNotification(job)
		}
	}
}

// notifyCandidates groups checked workloads by repository and the newer
// registry digest they do not run, with the event to send for each group.
func (h *Handler) notifyCandidates(record domain.Record, policy domain.ImageAutomation, snapshot delivery.Snapshot, now time.Time) []domain.NotifyCandidate {
	events := map[string]*imagenotify.Event{}
	var order []string
	for _, workload := range snapshot.Images {
		if workload.Status != "outdated" || workload.Policy == "excluded" || workload.RegistryDigest == "" || workload.RegistryDigest == workload.RunningDigest {
			continue
		}
		image, repository := notifyImage(workload.Reference)
		if repository == "" {
			continue
		}
		key := repository + "@" + workload.RegistryDigest
		event, ok := events[key]
		if !ok {
			event = &imagenotify.Event{Event: imagenotify.EventImageUpdateAvailable, ID: imagenotify.EventID(record.ID, policy.EnvironmentID, policy.StackID, repository, workload.RegistryDigest), EnvironmentID: policy.EnvironmentID, StackID: policy.StackID, Stack: snapshot.Name, Repository: repository, Images: []string{}, NewDigest: workload.RegistryDigest, Workloads: []imagenotify.Workload{}, Mode: policy.Mode, DetectedAt: now.UTC()}
			events[key] = event
			order = append(order, key)
		}
		if !slices.Contains(event.Images, image) {
			event.Images = append(event.Images, image)
		}
		event.WorkloadCount++
		if len(event.Workloads) < imagenotify.MaxEventWorkloads {
			event.Workloads = append(event.Workloads, imagenotify.Workload{WorkloadKey: workload.WorkloadKey, Name: workload.Name, Image: image, RunningDigest: workload.RunningDigest})
		}
	}
	if len(order) == 0 {
		return nil
	}

	environmentName := ""
	_ = h.DataStore.ViewTx(func(tx dataservices.DataStoreTx) error {
		endpoint, err := tx.Endpoint().Endpoint(portainer.EndpointID(policy.EnvironmentID))
		if err == nil {
			environmentName = endpoint.Name
		}
		return err
	})

	candidates := make([]domain.NotifyCandidate, 0, len(order))
	for _, key := range order {
		event := events[key]
		event.EnvironmentName = environmentName
		event.Image = event.Images[0]
		event.WorkloadKey = event.Workloads[0].WorkloadKey
		event.Service = event.Workloads[0].Name
		event.RunningDigest = event.Workloads[0].RunningDigest
		body, err := json.Marshal(event)
		if err != nil {
			continue
		}
		candidates = append(candidates, domain.NotifyCandidate{Repository: event.Repository, Digest: event.NewDigest, Event: body})
	}
	return candidates
}

// notifyImage returns the normalized reference (repository:tag) and repository of ref.
func notifyImage(ref string) (string, string) {
	parsed, err := images.ParseImage(images.ParseImageOptions{Name: ref})
	if err != nil {
		return "", ""
	}
	if err := parsed.TrimDigest(); err != nil {
		return "", ""
	}
	return parsed.FullName(), parsed.Name()
}

func jobClaim(job imagenotify.Job) domain.NotifyClaim {
	return domain.NotifyClaim{Repository: job.Repository, Digest: job.Digest, Attempt: job.Attempt}
}

// resolveImageNotification runs in the worker right before a send. It returns
// the current target only while the schedule is enabled, the approval, grants
// and owner still allow it and the claim is still outstanding.
func (h *Handler) resolveImageNotification(ctx context.Context, job imagenotify.Job) (imagenotify.Target, bool) {
	var target string
	var owner int
	err := h.DataStore.ViewTx(func(tx dataservices.DataStoreTx) error {
		record, err := tx.NativeExtension().Read(job.RegistrationID)
		if err != nil {
			return err
		}
		policy := record.ImageSchedule(job.EnvironmentID, job.StackID)
		if policy == nil || !policy.Enabled || !policy.Valid() || domain.Authorize(*record, "ui.native", 0) != nil || domain.AuthorizeStackCapability(*record, "stacks.images.read", job.EnvironmentID, job.StackID) != nil || domain.AuthorizeStackCapability(*record, "stacks.images.auto-update", job.EnvironmentID, job.StackID) != nil {
			return domain.ErrDenied
		}
		user, err := tx.User().Read(portainer.UserID(policy.ConfiguredBy))
		if err != nil || user.Role != portainer.AdministratorRole {
			return domain.ErrDenied
		}
		notification := record.ImageNotification(job.EnvironmentID, job.StackID)
		if notification.WebhookURL == "" || !notification.Pending(jobClaim(job)) {
			return domain.ErrDenied
		}
		target, owner = notification.WebhookURL, policy.ConfiguredBy
		return nil
	})
	if err != nil || h.AuthorizeUser == nil || h.AuthorizeUser(ctx, owner, job.EnvironmentID, job.StackID) != nil {
		return imagenotify.Target{}, false
	}
	return imagenotify.NewTarget(target), true
}

// releaseImageNotification returns a claim that was not attempted, without
// using up an attempt or adding an Activity log entry.
func (h *Handler) releaseImageNotification(job imagenotify.Job) {
	err := h.DataStore.UpdateTx(func(tx dataservices.DataStoreTx) error {
		current, err := tx.NativeExtension().Read(job.RegistrationID)
		if err != nil {
			return err
		}
		notification := current.ImageNotification(job.EnvironmentID, job.StackID)
		if !notification.Release(jobClaim(job)) {
			return nil
		}
		current.SetImageNotification(notification)
		return tx.NativeExtension().Update(current.ID, current)
	})
	log.Debug().Int("environment_id", job.EnvironmentID).Int("stack_id", job.StackID).Str("repository", job.Repository).Int("attempt", job.Attempt).AnErr("record_error", err).Msg("image update notification not sent")
}

// recordImageNotification settles a delivery attempt and audits it. Neither
// the activity entry nor the log line contains the target URL.
func (h *Handler) recordImageNotification(result imagenotify.Result) {
	job := result.Job
	if result.Reason == imagenotify.ReasonCancelled {
		h.releaseImageNotification(job)
		return
	}
	claim := jobClaim(job)
	now := time.Now()
	state := ""
	err := h.DataStore.UpdateTx(func(tx dataservices.DataStoreTx) error {
		current, err := tx.NativeExtension().Read(job.RegistrationID)
		if err != nil {
			return err
		}
		notification := current.ImageNotification(job.EnvironmentID, job.StackID)
		if notification.Settle(claim, result.Sent, now) {
			current.SetImageNotification(notification)
			if err := tx.NativeExtension().Update(current.ID, current); err != nil {
				return err
			}
		}
		state = notification.DeliveryState(claim.Repository, claim.Digest)
		username := ""
		if policy := current.ImageSchedule(job.EnvironmentID, job.StackID); policy != nil {
			if user, err := tx.User().Read(portainer.UserID(policy.ConfiguredBy)); err == nil {
				username = user.Username
			}
		}
		action := "extension.images.notification.failed"
		if result.Sent {
			action = "extension.images.notification.sent"
		}
		payload, err := json.Marshal(map[string]any{"extensionId": current.Manifest.ID, "revision": current.Revision, "environmentId": job.EnvironmentID, "stackId": job.StackID, "repository": claim.Repository, "newDigest": claim.Digest, "eventId": job.EventID, "attempt": claim.Attempt, "maxAttempts": domain.NotifyMaxAttempts, "reason": result.Reason, "statusCode": result.StatusCode, "state": state})
		if err != nil {
			return err
		}
		return tx.ActivityLog().Create(&portainer.ActivityLog{Timestamp: now.Unix(), Username: username, Action: action, Context: "native-extensions", Payload: base64.StdEncoding.EncodeToString(payload)})
	})
	level := zerolog.DebugLevel
	if !result.Sent {
		level = zerolog.WarnLevel
	}
	log.WithLevel(level).Str("target_host", result.TargetHost).Int("environment_id", job.EnvironmentID).Int("stack_id", job.StackID).Str("repository", claim.Repository).Int("attempt", claim.Attempt).Str("reason", result.Reason).Int("status_code", result.StatusCode).Str("state", state).AnErr("record_error", err).Msg("image update notification")
}
