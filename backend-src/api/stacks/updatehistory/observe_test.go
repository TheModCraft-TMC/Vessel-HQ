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
	run := recorder.Begin(t.Context(), testEndpoint, composeStack, portainer.ImageUpdateTriggerManual, admin, true)
	run.Finish(t.Context(), nil)

	// Seen running B again: nothing new
	observed, err := Observe(store, composeStack, []Workload{composeWorkload("nginx", digestB)}, time.Now())
	require.NoError(t, err)
	require.Empty(t, observed)

	// Something else replaced it with A
	observed, err = Observe(store, composeStack, []Workload{composeWorkload("nginx", digestA)}, time.Now())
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

	logs := activity(t, store)
	require.Len(t, logs, 2)

	// The observed digest is the new baseline
	observed, err = Observe(store, composeStack, []Workload{composeWorkload("nginx", digestA)}, time.Now())
	require.NoError(t, err)
	require.Empty(t, observed)
}

func TestObserveNeedsABaseline(t *testing.T) {
	t.Parallel()

	_, store := newTestRecorder(t, nil)

	observed, err := Observe(store, composeStack, []Workload{composeWorkload("nginx", digestA)}, time.Now())
	require.NoError(t, err)
	require.Empty(t, observed)
	require.Empty(t, history(t, store, composeStack.ID))
}

func TestObserveWaitsForPendingUpdates(t *testing.T) {
	t.Parallel()

	_, store := newTestRecorder(t, nil)
	now := time.Now()

	for _, entry := range []portainer.ImageUpdateHistoryEntry{
		{WorkloadKey: StackWorkloadKey(1, "web", "nginx"), StackID: composeStack.ID, DeployedDigest: digestA, Outcome: portainer.ImageUpdateOutcomeSuccess, StartedAt: now.Add(-time.Hour).Unix()},
		{WorkloadKey: StackWorkloadKey(1, "web", "nginx"), StackID: composeStack.ID, PreviousDigest: digestA, Outcome: portainer.ImageUpdateOutcomePending, StartedAt: now.Add(-time.Minute).Unix()},
	} {
		require.NoError(t, store.ImageUpdateHistory().Create(&entry))
	}

	observed, err := Observe(store, composeStack, []Workload{composeWorkload("nginx", digestB)}, now)
	require.NoError(t, err)
	require.Empty(t, observed, "an update Vessel started is still in progress")

	// A pending entry that was never finished stops hiding changes after a while
	observed, err = Observe(store, composeStack, []Workload{composeWorkload("nginx", digestB)}, now.Add(stalePendingAfter))
	require.NoError(t, err)
	require.Len(t, observed, 1)
	require.Equal(t, digestA, observed[0].PreviousDigest)
}

func TestObserveSkipsUnconvergedAndUnknownDigests(t *testing.T) {
	t.Parallel()

	_, store := newTestRecorder(t, nil)

	require.NoError(t, store.ImageUpdateHistory().Create(&portainer.ImageUpdateHistoryEntry{
		WorkloadKey: StackWorkloadKey(1, "edge", "api"), StackID: swarmStack.ID, DeployedDigest: digestA, Outcome: portainer.ImageUpdateOutcomeSuccess, StartedAt: time.Now().Unix(),
	}))

	observed, err := Observe(store, swarmStack, []Workload{swarmService("api", digestB, false), swarmService("api", "", true)}, time.Now())
	require.NoError(t, err)
	require.Empty(t, observed)
}
