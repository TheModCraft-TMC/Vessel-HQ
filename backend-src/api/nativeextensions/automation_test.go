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
