package nativeextensions

import (
	"slices"
	"time"

	"github.com/segmentio/encoding/json"
)

const (
	// NotifyMaxAttempts bounds the deliveries of one notification, including retries on later runs.
	NotifyMaxAttempts = 3
	// notifyClaimTimeout lets a later run retry a claim whose send never reported back,
	// for example because the server stopped with the send still queued.
	notifyClaimTimeout = 10 * time.Minute
	// notifyRetention keeps settled deliveries so a digest seen again (a restart, a
	// recreated workload, a registry rollback) is not notified again.
	notifyRetention     = 30 * 24 * time.Hour
	maxNotifyDeliveries = 200
)

// Delivery states of one notification.
const (
	NotifyPending   = "pending"
	NotifySent      = "sent"
	NotifyFailed    = "failed"
	NotifyAbandoned = "abandoned"
)

// ImageNotification is the host-only notification configuration and delivery
// state of one image schedule. WebhookURL is a secret.
type ImageNotification struct {
	EnvironmentID int             `json:"environmentId"`
	StackID       int             `json:"stackId"`
	WebhookURL    string          `json:"webhookUrl,omitempty"`
	Deliveries    []ImageDelivery `json:"deliveries,omitempty"`
}

// ImageDelivery is the delivery state of one repository and new digest. Event
// is the body to send; it is dropped once sent. An abandoned delivery keeps it,
// so a corrected target can still receive it.
type ImageDelivery struct {
	Repository string          `json:"repository"`
	Digest     string          `json:"digest"`
	State      string          `json:"state"`
	Attempts   int             `json:"attempts"`
	UpdatedAt  int64           `json:"updatedAt"`
	Event      json.RawMessage `json:"event,omitempty"`
}

// NotifyCandidate is a repository for which the registry reports a digest that
// checked workloads do not run, with the event to send for it.
type NotifyCandidate struct {
	Repository string
	Digest     string
	Event      json.RawMessage
}

// NotifyClaim is a notification a run must send, with its attempt number.
type NotifyClaim struct {
	Repository string
	Digest     string
	Attempt    int
	Event      json.RawMessage
}

func (r Record) ImageNotification(environmentID, stackID int) ImageNotification {
	for _, notification := range r.ImageNotifications {
		if notification.EnvironmentID == environmentID && notification.StackID == stackID {
			notification.Deliveries = slices.Clone(notification.Deliveries)
			return notification
		}
	}

	return ImageNotification{EnvironmentID: environmentID, StackID: stackID}
}

// SetImageNotification stores notification; one without a target is removed
// together with its delivery state.
func (r *Record) SetImageNotification(notification ImageNotification) {
	for i, current := range r.ImageNotifications {
		if current.EnvironmentID == notification.EnvironmentID && current.StackID == notification.StackID {
			if notification.WebhookURL == "" {
				r.ImageNotifications = slices.Delete(r.ImageNotifications, i, i+1)
			} else {
				r.ImageNotifications[i] = notification
			}
			return
		}
	}

	if notification.WebhookURL != "" {
		r.ImageNotifications = append(r.ImageNotifications, notification)
	}
}

// SetTarget changes the webhook target. A new target gets another chance at
// deliveries that failed or were given up for the previous one.
func (n *ImageNotification) SetTarget(target string) {
	if target == n.WebhookURL {
		return
	}
	n.WebhookURL = target
	if target == "" {
		n.Deliveries = nil
		return
	}
	for i := range n.Deliveries {
		if d := &n.Deliveries[i]; (d.State == NotifyFailed || d.State == NotifyAbandoned) && len(d.Event) > 0 {
			d.State, d.Attempts = "", 0
		}
	}
}

// Claim marks up to limit due deliveries pending and returns them. A new
// repository digest is claimed once; failed deliveries are claimed again by
// later runs, whatever the workloads run by then, until NotifyMaxAttempts.
// Settled deliveries are kept for the retention window, never pruned because
// an image is missing from one check.
func (n *ImageNotification) Claim(candidates []NotifyCandidate, limit int, now time.Time) []NotifyClaim {
	n.prune(now)

	for _, candidate := range candidates {
		if n.find(candidate.Repository, candidate.Digest) >= 0 || len(n.Deliveries) >= maxNotifyDeliveries {
			continue
		}
		n.Deliveries = append(n.Deliveries, ImageDelivery{Repository: candidate.Repository, Digest: candidate.Digest, UpdatedAt: now.Unix(), Event: candidate.Event})
	}

	var claims []NotifyClaim
	for i := range n.Deliveries {
		d := &n.Deliveries[i]
		if len(claims) >= limit || !d.due(now) {
			continue
		}
		if d.Attempts >= NotifyMaxAttempts {
			d.State = NotifyAbandoned
			continue
		}
		d.Attempts++
		d.State = NotifyPending
		d.UpdatedAt = now.Unix()
		claims = append(claims, NotifyClaim{Repository: d.Repository, Digest: d.Digest, Attempt: d.Attempts, Event: d.Event})
	}

	return claims
}

// prune drops settled deliveries after the retention window and, above the cap,
// the oldest settled ones.
func (n *ImageNotification) prune(now time.Time) {
	cutoff := now.Add(-notifyRetention).Unix()
	n.Deliveries = slices.DeleteFunc(n.Deliveries, func(d ImageDelivery) bool {
		return d.settled() && d.UpdatedAt < cutoff
	})
	for len(n.Deliveries) >= maxNotifyDeliveries {
		oldest := -1
		for i, d := range n.Deliveries {
			if d.settled() && (oldest < 0 || d.UpdatedAt < n.Deliveries[oldest].UpdatedAt) {
				oldest = i
			}
		}
		if oldest < 0 {
			return
		}
		n.Deliveries = slices.Delete(n.Deliveries, oldest, oldest+1)
	}
}

func (n *ImageNotification) find(repository, digest string) int {
	return slices.IndexFunc(n.Deliveries, func(d ImageDelivery) bool { return d.Repository == repository && d.Digest == digest })
}

func (d ImageDelivery) settled() bool { return d.State == NotifySent || d.State == NotifyAbandoned }

func (d ImageDelivery) due(now time.Time) bool {
	switch d.State {
	case "", NotifyFailed:
		return len(d.Event) > 0
	case NotifyPending:
		return now.Sub(time.Unix(d.UpdatedAt, 0)) >= notifyClaimTimeout
	default:
		return false
	}
}

// Pending reports whether claim is still the outstanding attempt of its delivery.
func (n ImageNotification) Pending(claim NotifyClaim) bool {
	i := n.find(claim.Repository, claim.Digest)
	return i >= 0 && n.Deliveries[i].State == NotifyPending && n.Deliveries[i].Attempts == claim.Attempt
}

// Release returns a claim that was not attempted, without using up an attempt.
func (n *ImageNotification) Release(claim NotifyClaim) bool {
	if !n.Pending(claim) {
		return false
	}
	d := &n.Deliveries[n.find(claim.Repository, claim.Digest)]
	d.Attempts--
	d.State = NotifyFailed
	if d.Attempts == 0 {
		d.State = ""
	}

	return true
}

// Settle records the outcome of a claimed attempt. It reports false when the
// claim is no longer current, for example after the target was cleared.
func (n *ImageNotification) Settle(claim NotifyClaim, sent bool, now time.Time) bool {
	if !n.Pending(claim) {
		return false
	}
	d := &n.Deliveries[n.find(claim.Repository, claim.Digest)]
	switch {
	case sent:
		d.State, d.Event = NotifySent, nil
	case d.Attempts >= NotifyMaxAttempts:
		d.State = NotifyAbandoned
	default:
		d.State = NotifyFailed
	}
	d.UpdatedAt = now.Unix()

	return true
}

// DeliveryState returns the state of the delivery for repository and digest.
func (n ImageNotification) DeliveryState(repository, digest string) string {
	if i := n.find(repository, digest); i >= 0 {
		return n.Deliveries[i].State
	}

	return ""
}

// RemoveStackNotifications drops the targets and delivery state of a deleted
// stack and reports whether anything changed.
func (r *Record) RemoveStackNotifications(environmentID, stackID int) bool {
	changed := false
	r.ImageNotifications = slices.DeleteFunc(r.ImageNotifications, func(n ImageNotification) bool {
		remove := n.EnvironmentID == environmentID && n.StackID == stackID
		changed = changed || remove
		return remove
	})
	for _, policy := range r.ImageSchedules() {
		if policy.EnvironmentID == environmentID && policy.StackID == stackID && (policy.NotifyConfigured || policy.NotifyNeedsConfiguration) {
			policy.NotifyConfigured = false
			policy.NotifyNeedsConfiguration = false
			r.SetImageSchedule(policy)
			changed = true
		}
	}

	return changed
}
