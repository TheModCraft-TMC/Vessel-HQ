package nativeextensions

import (
	"testing"

	"github.com/segmentio/encoding/json"
	"github.com/stretchr/testify/require"
)

const backupSecret = "T0KEN-backup-s3cret"

func TestStripNotificationTargetsDropsTargetsAndDeliveryState(t *testing.T) {
	t.Parallel()

	record := Record{ID: 4, Revision: 2, Status: "approved"}
	record.SetImageSchedule(ImageAutomation{Version: 3, Enabled: true, Mode: "monitor-only", IntervalMinutes: 5, EnvironmentID: 1, StackID: 2, NotifyConfigured: true})
	record.SetImageSchedule(ImageAutomation{Version: 1, Enabled: true, Mode: "automatic", IntervalMinutes: 60, EnvironmentID: 1, StackID: 3})
	record.SetImageNotification(ImageNotification{EnvironmentID: 1, StackID: 2, WebhookURL: "https://hooks.example.com/notify?token=" + backupSecret, Deliveries: []ImageDelivery{{Repository: "nginx", Digest: "sha256:a", State: NotifyFailed, Attempts: 1, Event: json.RawMessage(`{"target":"` + backupSecret + `"}`)}}})
	value, err := json.Marshal(record)
	require.NoError(t, err)

	out, changed, err := StripNotificationTargets(value)
	require.NoError(t, err)
	require.True(t, changed)
	require.NotContains(t, string(out), backupSecret)
	require.NotContains(t, string(out), "imageNotifications")

	var stripped Record
	require.NoError(t, json.Unmarshal(out, &stripped))
	require.Empty(t, stripped.ImageNotifications)
	require.Empty(t, stripped.ImageNotification(1, 2).Deliveries, "no delivery is left to send")

	alerted := stripped.ImageSchedule(1, 2)
	require.False(t, alerted.NotifyConfigured)
	require.True(t, alerted.NotifyNeedsConfiguration)
	require.Equal(t, 3, alerted.Version, "the schedule itself is kept")
	require.True(t, alerted.Enabled)

	silent := stripped.ImageSchedule(1, 3)
	require.False(t, silent.NotifyConfigured)
	require.False(t, silent.NotifyNeedsConfiguration, "a schedule without a target needs nothing")
	require.Equal(t, 4, stripped.ID)
	require.Equal(t, "approved", stripped.Status)

	again, changed, err := StripNotificationTargets(out)
	require.NoError(t, err)
	require.False(t, changed, "a rewritten value is left as it is")
	require.Equal(t, out, again)
}

func TestStripNotificationTargetsKeepsFieldsItDoesNotKnow(t *testing.T) {
	t.Parallel()

	value := []byte(`{"id":7,"futureField":{"kept":true},"imageAutomations":[{"environmentId":1,"stackId":2,"notifyConfigured":true,"futureSetting":"x"}],"imageNotifications":[{"environmentId":1,"stackId":2,"webhookUrl":"https://hooks.example.com/` + backupSecret + `","futureState":1}]}`)

	out, changed, err := StripNotificationTargets(value)
	require.NoError(t, err)
	require.True(t, changed)
	require.NotContains(t, string(out), backupSecret)

	var decoded map[string]any
	require.NoError(t, json.Unmarshal(out, &decoded))
	require.Equal(t, map[string]any{"kept": true}, decoded["futureField"])
	policy := decoded["imageAutomations"].([]any)[0].(map[string]any)
	require.Equal(t, "x", policy["futureSetting"])
	require.Equal(t, false, policy["notifyConfigured"])
	require.Equal(t, true, policy["notifyNeedsConfiguration"])
}

func TestStripNotificationTargetsCoversTheLegacySchedule(t *testing.T) {
	t.Parallel()

	record := Record{ImageAutomation: &ImageAutomation{Version: 1, Enabled: true, Mode: "monitor-only", IntervalMinutes: 5, EnvironmentID: 1, StackID: 2, NotifyConfigured: true}}
	record.ImageNotifications = []ImageNotification{{EnvironmentID: 1, StackID: 2, WebhookURL: "https://hooks.example.com/" + backupSecret}}
	value, err := json.Marshal(record)
	require.NoError(t, err)

	out, changed, err := StripNotificationTargets(value)
	require.NoError(t, err)
	require.True(t, changed)

	var stripped Record
	require.NoError(t, json.Unmarshal(out, &stripped))
	policy := stripped.ImageSchedule(1, 2)
	require.NotNil(t, policy)
	require.False(t, policy.NotifyConfigured)
	require.True(t, policy.NotifyNeedsConfiguration)
}

func TestStripNotificationTargetsLeavesRecordsWithoutAlertsUnchanged(t *testing.T) {
	t.Parallel()

	record := Record{ID: 1, Status: "approved"}
	record.SetImageSchedule(ImageAutomation{Version: 1, Enabled: true, Mode: "monitor-only", IntervalMinutes: 5, EnvironmentID: 1, StackID: 2})
	value, err := json.Marshal(record)
	require.NoError(t, err)

	out, changed, err := StripNotificationTargets(value)
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, value, out)

	_, _, err = StripNotificationTargets([]byte("not json"))
	require.Error(t, err, "a value that cannot be read fails the backup instead of being copied")
}

func TestRemoveStackNotificationsClearsTheNeedsConfigurationFlag(t *testing.T) {
	t.Parallel()

	record := Record{}
	record.SetImageSchedule(ImageAutomation{Version: 1, Mode: "monitor-only", IntervalMinutes: 5, EnvironmentID: 1, StackID: 2, NotifyNeedsConfiguration: true})

	require.True(t, record.RemoveStackNotifications(1, 2))
	require.False(t, record.ImageSchedule(1, 2).NotifyNeedsConfiguration)
}

func TestStripNotificationTargetsMarksSchedulesByTheirTarget(t *testing.T) {
	t.Parallel()

	// notifyConfigured is false here, so only the stored target marks the schedule.
	value := []byte(`{"imageAutomations":[{"environmentId":1,"stackId":2,"notifyConfigured":false},{"environmentId":1,"stackId":3}],"imageNotifications":[{"environmentId":1,"stackId":2,"webhookUrl":"https://hooks.example.com/` + backupSecret + `"},{"environmentId":1,"stackId":3}]}`)

	out, changed, err := StripNotificationTargets(value)
	require.NoError(t, err)
	require.True(t, changed)

	var stripped Record
	require.NoError(t, json.Unmarshal(out, &stripped))
	require.True(t, stripped.ImageSchedule(1, 2).NotifyNeedsConfiguration)
	require.False(t, stripped.ImageSchedule(1, 3).NotifyNeedsConfiguration, "an entry without a target marks nothing")
}
