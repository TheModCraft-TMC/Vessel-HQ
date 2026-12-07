package updatehistory

import (
	"testing"
	"time"

	portainer "github.com/portainer/portainer/api"

	"github.com/stretchr/testify/require"
)

func TestObservedChangeIsRecordedAsObserved(t *testing.T) {
	t.Parallel()

	inspector := &sequenceInspector{results: [][]Workload{{composeWorkload("nginx", digestA)}, {composeWorkload("nginx", digestB)}}}
	recorder, store := newTestRecorder(t, inspector)

	// Vessel deployed digest B
	run := recorder.Begin(t.Context(), testEndpoint, composeStack, manualRepull)
	run.Finish(t.Context(), nil)
	checkedAt := time.Now().Add(2 * time.Second)

	// Seen running B again: nothing new
	observed, err := recorder.Observe(composeStack, []Workload{composeWorkload("nginx", digestB)}, checkedAt)
	require.NoError(t, err)
	require.Empty(t, observed)

	// Something else replaced it with A
	observed, err = recorder.Observe(composeStack, []Workload{composeWorkload("nginx", digestA)}, checkedAt)
	require.NoError(t, err)
	require.Len(t, observed, 1)

	entries := history(t, store, composeStack.ID)
	require.Len(t, entries, 2)
	latest := entries[0]
	require.Equal(t, portainer.ImageUpdateTriggerObserved, latest.Trigger)
	require.Equal(t, portainer.ImageUpdateOutcomeObserved, latest.Outcome)
	require.Equal(t, digestB, latest.PreviousDigest)
	require.Equal(t, digestA, latest.DeployedDigest)
	require.Equal(t, SystemActor, latest.Actor)
	require.Len(t, activity(t, store), 2)

	// The observed digest is the new baseline
	observed, err = recorder.Observe(composeStack, []Workload{composeWorkload("nginx", digestA)}, time.Now().Add(4*time.Second))
	require.NoError(t, err)
	require.Empty(t, observed)
}

func TestObserveNeedsABaseline(t *testing.T) {
	t.Parallel()

	recorder, store := newTestRecorder(t, nil)

	observed, err := recorder.Observe(composeStack, []Workload{composeWorkload("nginx", digestA)}, time.Now())
	require.NoError(t, err)
	require.Empty(t, observed)
	require.Empty(t, history(t, store, composeStack.ID))
}

func TestObserveIgnoresAnotherStackWithTheSameName(t *testing.T) {
	t.Parallel()

	recorder, store := newTestRecorder(t, nil)
	// The deleted stack "web" ran digest A; a new stack "web" runs digest B
	require.NoError(t, store.ImageUpdateHistory().Create(&portainer.ImageUpdateHistoryEntry{
		WorkloadKey: StackWorkloadKey(1, "web", "nginx"), EnvironmentID: 1, StackID: 3, StackName: "web",
		DeployedDigest: digestA, Outcome: portainer.ImageUpdateOutcomeSuccess, StartedAt: 1, FinishedAt: 1,
	}))

	observed, err := recorder.Observe(composeStack, []Workload{composeWorkload("nginx", digestB)}, time.Now())
	require.NoError(t, err)
	require.Empty(t, observed)
}

func TestObserveIgnoresHistoryFromAnotherEnvironment(t *testing.T) {
	t.Parallel()

	recorder, store := newTestRecorder(t, nil)
	// Recorded before the stack was migrated to environment 1
	require.NoError(t, store.ImageUpdateHistory().Create(&portainer.ImageUpdateHistoryEntry{
		WorkloadKey: StackWorkloadKey(1, "web", "nginx"), EnvironmentID: 2, StackID: composeStack.ID, StackName: "web",
		DeployedDigest: digestA, Outcome: portainer.ImageUpdateOutcomeSuccess, StartedAt: 1, FinishedAt: 1,
	}))

	observed, err := recorder.Observe(composeStack, []Workload{composeWorkload("nginx", digestB)}, time.Now())
	require.NoError(t, err)
	require.Empty(t, observed)
}

func TestObserveNeverLabelsUnfinishedVesselUpdates(t *testing.T) {
	t.Parallel()

	for _, last := range []portainer.ImageUpdateHistoryEntry{
		{PreviousDigest: digestA, Outcome: portainer.ImageUpdateOutcomePending},
		{PreviousDigest: digestA, Outcome: portainer.ImageUpdateOutcomeUnknown, Message: timeoutMessage},
		{PreviousDigest: digestA, Outcome: portainer.ImageUpdateOutcomeFailed, Message: interruptedMessage},
	} {
		recorder, store := newTestRecorder(t, nil)
		baseline := portainer.ImageUpdateHistoryEntry{
			WorkloadKey: StackWorkloadKey(1, "web", "nginx"), EnvironmentID: 1, StackID: composeStack.ID,
			DeployedDigest: digestA, Outcome: portainer.ImageUpdateOutcomeSuccess, StartedAt: 1, FinishedAt: 1,
		}
		require.NoError(t, store.ImageUpdateHistory().Create(&baseline))
		last.WorkloadKey, last.EnvironmentID, last.StackID, last.StartedAt = baseline.WorkloadKey, 1, composeStack.ID, 2
		require.NoError(t, store.ImageUpdateHistory().Create(&last))

		observed, err := recorder.Observe(composeStack, []Workload{composeWorkload("nginx", digestB)}, time.Now())
		require.NoError(t, err)
		require.Empty(t, observed, last.Outcome)
	}
}

func TestObserveSkipsWorkloadsUpdatedAfterTheyWereRead(t *testing.T) {
	t.Parallel()

	recorder, store := newTestRecorder(t, nil)
	checkedAt := time.Now()

	// Vessel finished an update to B after the check read A
	require.NoError(t, store.ImageUpdateHistory().Create(&portainer.ImageUpdateHistoryEntry{
		WorkloadKey: StackWorkloadKey(1, "web", "nginx"), EnvironmentID: 1, StackID: composeStack.ID,
		PreviousDigest: digestA, DeployedDigest: digestB, Outcome: portainer.ImageUpdateOutcomeSuccess,
		StartedAt: checkedAt.Unix() - 5, FinishedAt: checkedAt.Unix() + 1,
	}))

	observed, err := recorder.Observe(composeStack, []Workload{composeWorkload("nginx", digestA)}, checkedAt)
	require.NoError(t, err)
	require.Empty(t, observed, "the stale reading would record a reversed change")
}

func TestObserveSkipsStacksWithARunningUpdate(t *testing.T) {
	t.Parallel()

	inspector := &sequenceInspector{results: [][]Workload{{composeWorkload("nginx", digestA)}}}
	recorder, store := newTestRecorder(t, inspector)
	run := recorder.Begin(t.Context(), testEndpoint, composeStack, manualRepull)
	run.Finish(t.Context(), nil)

	running := recorder.Begin(t.Context(), testEndpoint, composeStack, manualRepull)
	observed, err := recorder.Observe(composeStack, []Workload{composeWorkload("nginx", digestB)}, time.Now().Add(2*time.Second))
	require.NoError(t, err)
	require.Empty(t, observed)
	running.Finish(t.Context(), nil)

	require.Len(t, history(t, store, composeStack.ID), 2)
}

func TestObserveSkipsUnconvergedAndUnknownDigests(t *testing.T) {
	t.Parallel()

	recorder, store := newTestRecorder(t, nil)

	require.NoError(t, store.ImageUpdateHistory().Create(&portainer.ImageUpdateHistoryEntry{
		WorkloadKey: StackWorkloadKey(1, "edge", "api"), EnvironmentID: 1, StackID: swarmStack.ID, DeployedDigest: digestA,
		Outcome: portainer.ImageUpdateOutcomeSuccess, StartedAt: 1, FinishedAt: 1,
	}))

	observed, err := recorder.Observe(swarmStack, []Workload{swarmService("api", digestB, false, 1), swarmService("api", "", true, 1)}, time.Now())
	require.NoError(t, err)
	require.Empty(t, observed)
}
