package nativeextensions

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestImageSchedulesPreserveLegacyPolicyAndIsolateStacks(t *testing.T) {
	legacy := ImageAutomation{EnvironmentID: 1, StackID: 2, Version: 4, Enabled: true, IntervalMinutes: 60, Mode: "monitor-only", LastCheck: 100}
	record := Record{ImageAutomation: &legacy}
	require.Equal(t, &legacy, record.ImageSchedule(1, 2))

	second := ImageAutomation{EnvironmentID: 1, StackID: 3, Version: 1, Enabled: true, IntervalMinutes: 5, Mode: "automatic"}
	record.SetImageSchedule(second)
	second.Version++
	second.LastOutcome = "no-updates"
	record.SetImageSchedule(second)
	require.Nil(t, record.ImageAutomation)
	require.Equal(t, []ImageAutomation{legacy, second}, record.ImageSchedules())
	require.Nil(t, record.ImageSchedule(2, 3))

	record.DisableImageSchedules()
	require.False(t, record.ImageSchedule(1, 2).Enabled)
	require.False(t, record.ImageSchedule(1, 3).Enabled)
	require.Equal(t, 5, record.ImageSchedule(1, 2).Version)
	require.Equal(t, 3, record.ImageSchedule(1, 3).Version)
}

func TestPauseAutomaticImageScheduleSwitchesOnlyThatStackToMonitorOnly(t *testing.T) {
	record := Record{}
	record.SetImageSchedule(ImageAutomation{EnvironmentID: 1, StackID: 2, Version: 3, Enabled: true, IntervalMinutes: 60, Mode: "automatic"})
	record.SetImageSchedule(ImageAutomation{EnvironmentID: 1, StackID: 4, Version: 1, Enabled: true, IntervalMinutes: 60, Mode: "automatic"})

	require.True(t, record.PauseAutomaticImageSchedule(1, 2))
	require.Equal(t, "monitor-only", record.ImageSchedule(1, 2).Mode)
	require.Equal(t, 4, record.ImageSchedule(1, 2).Version, "automatic runs bound to the old version are revoked")
	require.True(t, record.ImageSchedule(1, 2).Enabled, "monitoring continues")
	require.Equal(t, "automatic", record.ImageSchedule(1, 4).Mode)

	require.False(t, record.PauseAutomaticImageSchedule(1, 2), "already monitor-only")
	require.False(t, record.PauseAutomaticImageSchedule(1, 9), "no schedule")
}

func TestPauseAutomaticImageScheduleIgnoresDisabledSchedules(t *testing.T) {
	record := Record{}
	record.SetImageSchedule(ImageAutomation{EnvironmentID: 1, StackID: 2, Version: 3, Enabled: false, IntervalMinutes: 60, Mode: "automatic"})

	require.False(t, record.PauseAutomaticImageSchedule(1, 2))
	require.Equal(t, 3, record.ImageSchedule(1, 2).Version)
	require.Equal(t, "automatic", record.ImageSchedule(1, 2).Mode)
}

func TestResumeAutomaticImageScheduleOnlyResumesTheScheduleItPaused(t *testing.T) {
	record := Record{}
	record.SetImageSchedule(ImageAutomation{EnvironmentID: 1, StackID: 2, Version: 3, Enabled: true, IntervalMinutes: 60, Mode: "automatic"})
	require.True(t, record.PauseAutomaticImageSchedule(1, 2))

	// Changed by an administrator meanwhile
	changed := record
	changed.ImageAutomations = append([]ImageAutomation{}, record.ImageAutomations...)
	policy := *changed.ImageSchedule(1, 2)
	policy.Version++
	changed.SetImageSchedule(policy)
	require.False(t, changed.ResumeAutomaticImageSchedule(1, 2, 4))
	require.Equal(t, "monitor-only", changed.ImageSchedule(1, 2).Mode)

	require.True(t, record.ResumeAutomaticImageSchedule(1, 2, 4))
	require.Equal(t, "automatic", record.ImageSchedule(1, 2).Mode)
	require.Equal(t, 5, record.ImageSchedule(1, 2).Version)
	require.False(t, record.ResumeAutomaticImageSchedule(1, 2, 4), "already resumed")
}
