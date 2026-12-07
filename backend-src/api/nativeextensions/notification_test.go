package nativeextensions

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestNotificationClaimsEachDigestOnce(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_000_000, 0)
	seen := map[string]bool{"nginx:1.27": true, "redis:7": true}
	n := ImageNotification{EnvironmentID: 1, StackID: 2, WebhookURL: "https://hooks.example.com/x"}

	claims := n.Claim([]NotifyCandidate{{Image: "nginx:1.27", Digest: "sha256:a"}}, seen, now)
	require.Equal(t, []NotifyClaim{{Image: "nginx:1.27", Digest: "sha256:a", Attempt: 1}}, claims)
	require.Empty(t, n.Claim([]NotifyCandidate{{Image: "nginx:1.27", Digest: "sha256:a"}}, seen, now.Add(time.Minute)), "in-flight claims are not repeated")

	require.True(t, n.Settle(claims[0], true, now))
	require.False(t, n.Settle(claims[0], true, now), "settling twice is ignored")
	require.Empty(t, n.Claim([]NotifyCandidate{{Image: "nginx:1.27", Digest: "sha256:a"}}, seen, now.Add(time.Hour)), "a sent digest is never resent")

	// The durable state survives a restart (a JSON round trip of the record).
	record := Record{}
	record.SetImageNotification(n)
	bytes, err := json.Marshal(record)
	require.NoError(t, err)
	var restored Record
	require.NoError(t, json.Unmarshal(bytes, &restored))
	n = restored.ImageNotification(1, 2)
	require.Empty(t, n.Claim([]NotifyCandidate{{Image: "nginx:1.27", Digest: "sha256:a"}}, seen, now.Add(2*time.Hour)))

	claims = n.Claim([]NotifyCandidate{{Image: "nginx:1.27", Digest: "sha256:b"}, {Image: "redis:7", Digest: "sha256:c"}}, seen, now.Add(3*time.Hour))
	require.Equal(t, []NotifyClaim{{Image: "nginx:1.27", Digest: "sha256:b", Attempt: 1}, {Image: "redis:7", Digest: "sha256:c", Attempt: 1}}, claims, "a newer digest is notified again")
}

func TestNotificationRetriesAreBounded(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_000_000, 0)
	seen := map[string]bool{"nginx:1.27": true}
	candidates := []NotifyCandidate{{Image: "nginx:1.27", Digest: "sha256:a"}}
	n := ImageNotification{}

	for attempt := 1; attempt <= NotifyMaxAttempts; attempt++ {
		claims := n.Claim(candidates, seen, now)
		require.Equal(t, []NotifyClaim{{Image: "nginx:1.27", Digest: "sha256:a", Attempt: attempt}}, claims)
		require.True(t, n.Settle(claims[0], false, now))
		now = now.Add(5 * time.Minute)
	}

	require.Equal(t, NotifyAbandoned, n.Images[0].State)
	require.Empty(t, n.Claim(candidates, seen, now.Add(time.Hour)), "no more attempts for this digest")
	require.Len(t, n.Claim([]NotifyCandidate{{Image: "nginx:1.27", Digest: "sha256:b"}}, seen, now), 1, "a newer digest starts over")
}

func TestNotificationRetriesClaimsThatNeverReported(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_000_000, 0)
	seen := map[string]bool{"nginx:1.27": true}
	candidates := []NotifyCandidate{{Image: "nginx:1.27", Digest: "sha256:a"}}
	n := ImageNotification{}

	require.Len(t, n.Claim(candidates, seen, now), 1)
	require.Empty(t, n.Claim(candidates, seen, now.Add(time.Minute)))
	claims := n.Claim(candidates, seen, now.Add(notifyClaimTimeout))
	require.Equal(t, []NotifyClaim{{Image: "nginx:1.27", Digest: "sha256:a", Attempt: 2}}, claims, "a lost claim counts as an attempt")
}

func TestNotificationDropsStateForImagesNoLongerSeen(t *testing.T) {
	t.Parallel()

	n := ImageNotification{Images: []NotifiedImage{{Image: "old:1", Digest: "sha256:x", State: NotifySent}, {Image: "nginx:1.27", Digest: "sha256:a", State: NotifySent}}}
	require.Empty(t, n.Claim(nil, map[string]bool{"nginx:1.27": true}, time.Now()))
	require.Equal(t, []NotifiedImage{{Image: "nginx:1.27", Digest: "sha256:a", State: NotifySent}}, n.Images)
}
