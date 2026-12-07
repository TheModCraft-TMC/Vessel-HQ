package nativeextensions

import "time"

const (
	// NotifyMaxAttempts bounds the deliveries of one notification, including retries on later runs.
	NotifyMaxAttempts = 3
	// notifyClaimTimeout lets a later run retry a claim whose send never reported back,
	// for example because the server stopped with the send still queued.
	notifyClaimTimeout = 10 * time.Minute
	maxNotifiedImages  = 200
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
	Images        []NotifiedImage `json:"images,omitempty"`
}

// NotifiedImage remembers the newest registry digest notified for one image
// reference (repository and tag), so each new digest is sent once.
type NotifiedImage struct {
	Image     string `json:"image"`
	Digest    string `json:"digest"`
	State     string `json:"state"`
	Attempts  int    `json:"attempts"`
	UpdatedAt int64  `json:"updatedAt"`
}

// NotifyCandidate is an image for which the registry reports a digest that a
// workload does not run.
type NotifyCandidate struct {
	Image  string
	Digest string
}

// NotifyClaim is a notification a run must send, with its attempt number.
type NotifyClaim struct {
	Image   string
	Digest  string
	Attempt int
}

func (r Record) ImageNotification(environmentID, stackID int) ImageNotification {
	for _, notification := range r.ImageNotifications {
		if notification.EnvironmentID == environmentID && notification.StackID == stackID {
			notification.Images = append([]NotifiedImage(nil), notification.Images...)
			return notification
		}
	}

	return ImageNotification{EnvironmentID: environmentID, StackID: stackID}
}

func (r *Record) SetImageNotification(notification ImageNotification) {
	for i, current := range r.ImageNotifications {
		if current.EnvironmentID == notification.EnvironmentID && current.StackID == notification.StackID {
			r.ImageNotifications[i] = notification
			return
		}
	}

	r.ImageNotifications = append(r.ImageNotifications, notification)
}

// Claim decides which candidates are due and marks them pending. A digest is
// claimed once; a failed delivery is claimed again by later runs until
// NotifyMaxAttempts is reached. State for images no longer seen is dropped.
func (n *ImageNotification) Claim(candidates []NotifyCandidate, seen map[string]bool, now time.Time) []NotifyClaim {
	kept := n.Images[:0]
	for _, image := range n.Images {
		if seen[image.Image] {
			kept = append(kept, image)
		}
	}
	n.Images = kept

	var claims []NotifyClaim
	for _, candidate := range candidates {
		index := -1
		for i := range n.Images {
			if n.Images[i].Image == candidate.Image {
				index = i
				break
			}
		}

		if index < 0 {
			if len(n.Images) >= maxNotifiedImages {
				continue
			}
			n.Images = append(n.Images, NotifiedImage{Image: candidate.Image})
			index = len(n.Images) - 1
		}

		image := &n.Images[index]
		if image.Digest != candidate.Digest {
			*image = NotifiedImage{Image: candidate.Image, Digest: candidate.Digest}
		} else if !image.due(now) {
			continue
		}

		if image.Attempts >= NotifyMaxAttempts {
			image.State = NotifyAbandoned
			continue
		}

		image.Attempts++
		image.State = NotifyPending
		image.UpdatedAt = now.Unix()
		claims = append(claims, NotifyClaim{Image: image.Image, Digest: image.Digest, Attempt: image.Attempts})
	}

	return claims
}

func (i NotifiedImage) due(now time.Time) bool {
	switch i.State {
	case "", NotifyFailed:
		return true
	case NotifyPending:
		return now.Sub(time.Unix(i.UpdatedAt, 0)) >= notifyClaimTimeout
	default:
		return false
	}
}

// Settle records the outcome of a claimed attempt. It reports false when the
// claim is no longer current, for example after a newer digest was claimed.
func (n *ImageNotification) Settle(claim NotifyClaim, sent bool, now time.Time) bool {
	for i := range n.Images {
		image := &n.Images[i]
		if image.Image != claim.Image || image.Digest != claim.Digest || image.Attempts != claim.Attempt || image.State != NotifyPending {
			continue
		}

		switch {
		case sent:
			image.State = NotifySent
		case image.Attempts >= NotifyMaxAttempts:
			image.State = NotifyAbandoned
		default:
			image.State = NotifyFailed
		}
		image.UpdatedAt = now.Unix()

		return true
	}

	return false
}
