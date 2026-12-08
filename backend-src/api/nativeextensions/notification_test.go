package nativeextensions

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const nginx = "docker.io/library/nginx"

func candidate(repository, digest string) NotifyCandidate {
	return NotifyCandidate{Repository: repository, Digest: digest, Event: json.RawMessage(`{"newDigest":"` + digest + `"}`)}
}

func TestNotificationClaimsEachDigestOnce(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_000_000, 0)
	n := ImageNotification{EnvironmentID: 1, StackID: 2, WebhookURL: "https://hooks.example.com/x"}

	claims := n.Claim([]NotifyCandidate{candidate(nginx, "sha256:a")}, 10, now)
	require.Len(t, claims, 1)
	require.Equal(t, NotifyClaim{Repository: nginx, Digest: "sha256:a", Attempt: 1, Event: json.RawMessage(`{"newDigest":"sha256:a"}`)}, claims[0])
	require.Empty(t, n.Claim([]NotifyCandidate{candidate(nginx, "sha256:a")}, 10, now.Add(time.Minute)), "in-flight claims are not repeated")

	require.True(t, n.Settle(claims[0], true, now))
	require.False(t, n.Settle(claims[0], true, now), "settling twice is ignored")
	require.Empty(t, n.Claim([]NotifyCandidate{candidate(nginx, "sha256:a")}, 10, now.Add(time.Hour)), "a sent digest is never resent")

	// The durable state survives a restart (a JSON round trip of the record).
	record := Record{}
	record.SetImageNotification(n)
	bytes, err := json.Marshal(record)
	require.NoError(t, err)
	var restored Record
	require.NoError(t, json.Unmarshal(bytes, &restored))
	n = restored.ImageNotification(1, 2)
	require.Empty(t, n.Claim([]NotifyCandidate{candidate(nginx, "sha256:a")}, 10, now.Add(2*time.Hour)))

	// A newer digest is notified; a rollback to the earlier one is not.
	claims = n.Claim([]NotifyCandidate{candidate(nginx, "sha256:b")}, 10, now.Add(3*time.Hour))
	require.Len(t, claims, 1)
	require.True(t, n.Settle(claims[0], true, now.Add(3*time.Hour)))
	require.Empty(t, n.Claim([]NotifyCandidate{candidate(nginx, "sha256:a")}, 10, now.Add(4*time.Hour)), "A -> B -> A does not resend A")
}

func TestNotificationStateSurvivesMissingImagesAndExpires(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_000_000, 0)
	n := ImageNotification{WebhookURL: "https://hooks.example.com/x"}
	claims := n.Claim([]NotifyCandidate{candidate(nginx, "sha256:a")}, 10, now)
	require.True(t, n.Settle(claims[0], true, now))

	require.Empty(t, n.Claim(nil, 10, now.Add(time.Hour)), "an empty or partial check prunes nothing")
	require.Equal(t, NotifySent, n.DeliveryState(nginx, "sha256:a"))
	require.Empty(t, n.Claim([]NotifyCandidate{candidate(nginx, "sha256:a")}, 10, now.Add(2*time.Hour)))

	later := now.Add(notifyRetention + time.Hour)
	require.Empty(t, n.Claim(nil, 10, later))
	require.Empty(t, n.Deliveries, "settled deliveries expire after the retention window")
}

func TestNotificationRetriesAreBoundedAndIndependentOfWorkloads(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_000_000, 0)
	n := ImageNotification{WebhookURL: "https://hooks.example.com/x"}
	claims := n.Claim([]NotifyCandidate{candidate(nginx, "sha256:a")}, 10, now)
	require.True(t, n.Settle(claims[0], false, now))

	// The workload now runs sha256:a (no candidate), the failed send is still retried.
	for attempt := 2; attempt <= NotifyMaxAttempts; attempt++ {
		now = now.Add(5 * time.Minute)
		claims = n.Claim(nil, 10, now)
		require.Len(t, claims, 1)
		require.Equal(t, attempt, claims[0].Attempt)
		require.JSONEq(t, `{"newDigest":"sha256:a"}`, string(claims[0].Event), "retries send the stored event")
		require.True(t, n.Settle(claims[0], false, now))
	}

	require.Equal(t, NotifyAbandoned, n.DeliveryState(nginx, "sha256:a"))
	require.Empty(t, n.Claim(nil, 10, now.Add(time.Hour)), "no more attempts for this digest")
	require.Len(t, n.Claim([]NotifyCandidate{candidate(nginx, "sha256:b")}, 10, now), 1, "a newer digest starts over")
}

func TestNotificationRetriesClaimsThatNeverReported(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_000_000, 0)
	n := ImageNotification{}
	require.Len(t, n.Claim([]NotifyCandidate{candidate(nginx, "sha256:a")}, 10, now), 1)
	require.Empty(t, n.Claim(nil, 10, now.Add(time.Minute)))
	claims := n.Claim(nil, 10, now.Add(notifyClaimTimeout))
	require.Len(t, claims, 1)
	require.Equal(t, 2, claims[0].Attempt, "a lost claim counts as an attempt")
}

func TestNotificationClaimLimitAndRelease(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_000_000, 0)
	n := ImageNotification{}
	candidates := []NotifyCandidate{candidate("a", "sha256:1"), candidate("b", "sha256:1"), candidate("c", "sha256:1")}

	claims := n.Claim(candidates, 2, now)
	require.Len(t, claims, 2, "only as many claims as the queue can take")
	require.True(t, n.Release(claims[1]))
	require.False(t, n.Release(claims[1]))
	require.Empty(t, n.DeliveryState("b", "sha256:1"), "a released claim used no attempt")

	claims = n.Claim(candidates, 10, now.Add(time.Minute))
	require.Len(t, claims, 2, "the unclaimed and the released delivery are claimed next")
	for _, claim := range claims {
		require.Equal(t, 1, claim.Attempt)
	}
}

func TestNotificationTargetChanges(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_000_000, 0)
	n := ImageNotification{EnvironmentID: 1, StackID: 2, WebhookURL: "https://old.example.com/x"}
	for range NotifyMaxAttempts {
		claims := n.Claim([]NotifyCandidate{candidate(nginx, "sha256:a")}, 10, now)
		require.True(t, n.Settle(claims[0], false, now))
	}
	require.Equal(t, NotifyAbandoned, n.DeliveryState(nginx, "sha256:a"))

	n.SetTarget("https://old.example.com/x")
	require.Equal(t, NotifyAbandoned, n.DeliveryState(nginx, "sha256:a"), "an unchanged target keeps state")

	n.SetTarget("https://new.example.com/x")
	claims := n.Claim(nil, 10, now)
	require.Len(t, claims, 1, "a corrected target gets the pending update")
	require.Equal(t, 1, claims[0].Attempt)

	record := Record{ImageAutomations: []ImageAutomation{{EnvironmentID: 1, StackID: 2, NotifyConfigured: true}}}
	record.SetImageNotification(n)
	n.SetTarget("")
	require.Empty(t, n.Deliveries)
	record.SetImageNotification(n)
	require.Empty(t, record.ImageNotifications, "clearing the target drops the notification state")

	record.SetImageNotification(ImageNotification{EnvironmentID: 1, StackID: 2, WebhookURL: "https://x.example.com/"})
	require.True(t, record.RemoveStackNotifications(1, 2))
	require.Empty(t, record.ImageNotifications)
	require.False(t, record.ImageSchedule(1, 2).NotifyConfigured)
	require.False(t, record.RemoveStackNotifications(1, 2))
}
