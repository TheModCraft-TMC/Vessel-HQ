package updatehistory

import (
	"testing"

	portainer "github.com/portainer/portainer/api"

	"github.com/stretchr/testify/require"
)

func updateEntry(stack *portainer.Stack, workload, previous, deployed string, trigger portainer.ImageUpdateTrigger, outcome portainer.ImageUpdateOutcome) portainer.ImageUpdateHistoryEntry {
	return portainer.ImageUpdateHistoryEntry{
		WorkloadKey:    StackWorkloadKey(stack.EndpointID, stack.Name, workload),
		EnvironmentID:  stack.EndpointID,
		StackID:        stack.ID,
		Workload:       workload,
		Image:          "nginx:latest",
		PreviousDigest: previous,
		DeployedDigest: deployed,
		Trigger:        trigger,
		Outcome:        outcome,
	}
}

func TestPlanRollbackReturnsToThePreviousDigestOfTheLastUpdate(t *testing.T) {
	t.Parallel()

	entries := []portainer.ImageUpdateHistoryEntry{
		// Newest first: a repull that changed nothing, then the update to roll back
		updateEntry(composeStack, "nginx", digestB, digestB, portainer.ImageUpdateTriggerManual, portainer.ImageUpdateOutcomeSuccess),
		updateEntry(composeStack, "nginx", digestA, digestB, portainer.ImageUpdateTriggerSchedule, portainer.ImageUpdateOutcomeSuccess),
		updateEntry(composeStack, "nginx", digestC, digestA, portainer.ImageUpdateTriggerManual, portainer.ImageUpdateOutcomeSuccess),
	}

	targets, refusals := PlanRollback(composeStack, entries, []Workload{composeWorkload("nginx", digestB)}, []string{"nginx"})
	require.Empty(t, refusals)
	require.Equal(t, []RollbackTarget{{
		Service:     "nginx",
		Workload:    "nginx",
		WorkloadKey: StackWorkloadKey(1, "web", "nginx"),
		Image:       "nginx:latest",
		FromDigest:  digestB,
		ToDigest:    digestA,
		PinnedImage: "nginx:latest@" + digestA,
	}}, targets)
}

func TestPlanRollbackUsesFailedUpdates(t *testing.T) {
	t.Parallel()

	entries := []portainer.ImageUpdateHistoryEntry{
		updateEntry(composeStack, "nginx", digestA, digestB, portainer.ImageUpdateTriggerGitOps, portainer.ImageUpdateOutcomeFailed),
	}

	targets, refusals := PlanRollback(composeStack, entries, []Workload{composeWorkload("nginx", digestB)}, nil)
	require.Empty(t, refusals)
	require.Len(t, targets, 1)
	require.Equal(t, digestA, targets[0].ToDigest)
}

func TestPlanRollbackKeysSwarmPinsByTheStackFileName(t *testing.T) {
	t.Parallel()

	entries := []portainer.ImageUpdateHistoryEntry{
		updateEntry(swarmStack, "edge_api", digestA, digestB, portainer.ImageUpdateTriggerWebhook, portainer.ImageUpdateOutcomeSuccess),
	}
	api := swarmService("edge_api", digestB, true)
	api.Image = "registry.example.com/team/api:2"
	entries[0].PreviousImage = "registry.example.com/team/api:2"

	for _, name := range []string{"api", "edge_api"} {
		targets, refusals := PlanRollback(swarmStack, entries, []Workload{api}, []string{name})
		require.Empty(t, refusals, name)
		require.Len(t, targets, 1)
		require.Equal(t, "api", targets[0].Service)
		require.Equal(t, "edge_api", targets[0].Workload)
		require.Equal(t, "registry.example.com/team/api:2@"+digestA, targets[0].PinnedImage)
	}
}

func TestPlanRollbackRefusals(t *testing.T) {
	t.Parallel()

	update := updateEntry(composeStack, "nginx", digestA, digestB, portainer.ImageUpdateTriggerManual, portainer.ImageUpdateOutcomeSuccess)
	running := composeWorkload("nginx", digestB)

	replacing := running
	replacing.Converged = false

	unknown := running
	unknown.Digest = ""

	noPrevious := update
	noPrevious.PreviousDigest = ""

	pending := update
	pending.Outcome = portainer.ImageUpdateOutcomePending

	otherEnvironment := update
	otherEnvironment.EnvironmentID = 2

	rolledBack := updateEntry(composeStack, "nginx", digestB, digestA, portainer.ImageUpdateTriggerRollback, portainer.ImageUpdateOutcomeSuccess)

	for name, tc := range map[string]struct {
		entries  []portainer.ImageUpdateHistoryEntry
		current  Workload
		services []string
		reason   string
	}{
		"running digest differs from the recorded one": {[]portainer.ImageUpdateHistoryEntry{update}, composeWorkload("nginx", digestC), nil, ReasonMismatch},
		"no history":                       {nil, running, []string{"nginx"}, ReasonNoPrevious},
		"no previous digest":               {[]portainer.ImageUpdateHistoryEntry{noPrevious}, running, []string{"nginx"}, ReasonNoPrevious},
		"update still pending":             {[]portainer.ImageUpdateHistoryEntry{pending}, running, []string{"nginx"}, ReasonNoPrevious},
		"history of another environment":   {[]portainer.ImageUpdateHistoryEntry{otherEnvironment}, running, []string{"nginx"}, ReasonNoPrevious},
		"already rolled back":              {[]portainer.ImageUpdateHistoryEntry{rolledBack, update}, composeWorkload("nginx", digestA), []string{"nginx"}, ReasonAlreadyRolled},
		"running digest unknown":           {[]portainer.ImageUpdateHistoryEntry{update}, unknown, nil, ReasonRunningUnknown},
		"Swarm still replacing tasks":      {[]portainer.ImageUpdateHistoryEntry{update}, replacing, nil, ReasonReplacing},
		"unknown service":                  {[]portainer.ImageUpdateHistoryEntry{update}, running, []string{"db"}, ReasonUnknownService},
		"nothing to return to for any one": {nil, running, nil, ReasonNothingToReturn},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			targets, refusals := PlanRollback(composeStack, tc.entries, []Workload{tc.current}, tc.services)
			require.Empty(t, targets)
			require.Len(t, refusals, 1)
			require.Equal(t, tc.reason, refusals[0].Reason)
		})
	}
}

func TestPlanRollbackOfAllServicesSkipsServicesWithoutPreviousDigest(t *testing.T) {
	t.Parallel()

	entries := []portainer.ImageUpdateHistoryEntry{
		updateEntry(composeStack, "nginx", digestA, digestB, portainer.ImageUpdateTriggerManual, portainer.ImageUpdateOutcomeSuccess),
	}
	current := []Workload{composeWorkload("nginx", digestB), composeWorkload("db", digestC)}

	targets, refusals := PlanRollback(composeStack, entries, current, nil)
	require.Empty(t, refusals)
	require.Len(t, targets, 1)
	require.Equal(t, "nginx", targets[0].Service)

	// Named explicitly, a service without previous digest refuses the rollback
	_, refusals = PlanRollback(composeStack, entries, current, []string{"nginx", "db"})
	require.Equal(t, []RollbackRefusal{{Workload: "db", Reason: ReasonNoPrevious}}, refusals)
}

// After an update that changed the image, the rollback pins the image the service
// ran before, not the current one with the old digest.
func TestPlanRollbackPinsThePreviousImage(t *testing.T) {
	t.Parallel()

	update := updateEntry(composeStack, "nginx", digestA, digestB, portainer.ImageUpdateTriggerManual, portainer.ImageUpdateOutcomeSuccess)
	update.PreviousImage = "alpine:3.20"
	update.Image = "registry.example.com/web/nginx:1.29"
	running := composeWorkload("nginx", digestB)
	running.Image = "registry.example.com/web/nginx:1.29"

	targets, refusals := PlanRollback(composeStack, []portainer.ImageUpdateHistoryEntry{update}, []Workload{running}, nil)
	require.Empty(t, refusals)
	require.Equal(t, "alpine:3.20@"+digestA, targets[0].PinnedImage)
	require.Equal(t, "alpine:3.20", targets[0].Image)
}

func TestPlanRollbackOfEntriesWithoutPreviousImage(t *testing.T) {
	t.Parallel()

	// Recorded before previous images were kept
	update := updateEntry(composeStack, "nginx", digestA, digestB, portainer.ImageUpdateTriggerManual, portainer.ImageUpdateOutcomeSuccess)
	update.Image = "nginx:1.29"
	running := composeWorkload("nginx", digestB)
	running.Image = "nginx:1.29"

	targets, refusals := PlanRollback(composeStack, []portainer.ImageUpdateHistoryEntry{update}, []Workload{running}, nil)
	require.Empty(t, refusals)
	require.Equal(t, "nginx:1.29@"+digestA, targets[0].PinnedImage, "same repository: the running image is used")

	// The repository changed: the image to return to is unknown
	running.Image = "registry.example.com/web/nginx:1.29"
	update.Image = "registry.example.com/web/nginx:1.29"
	update.PreviousImage = ""
	_, refusals = PlanRollback(composeStack, []portainer.ImageUpdateHistoryEntry{{
		WorkloadKey: update.WorkloadKey, EnvironmentID: 1, StackID: update.StackID, Workload: "nginx", Image: "alpine:3.20",
		PreviousDigest: digestA, DeployedDigest: digestB, Trigger: portainer.ImageUpdateTriggerManual, Outcome: portainer.ImageUpdateOutcomeSuccess,
	}}, []Workload{running}, nil)
	require.Equal(t, []RollbackRefusal{{Workload: "nginx", Reason: ReasonImageChanged}}, refusals)
}

// With services api and edge_api in stack edge, the Swarm names are edge_api and
// edge_edge_api: "edge_api" names two services and is refused.
func TestPlanRollbackMatchesStackFileNamesFirst(t *testing.T) {
	t.Parallel()

	api := swarmService("edge_api", digestB, true)
	edgeAPI := swarmService("edge_edge_api", digestB, true)
	entries := []portainer.ImageUpdateHistoryEntry{
		updateEntry(swarmStack, "edge_api", digestA, digestB, portainer.ImageUpdateTriggerManual, portainer.ImageUpdateOutcomeSuccess),
		updateEntry(swarmStack, "edge_edge_api", digestA, digestB, portainer.ImageUpdateTriggerManual, portainer.ImageUpdateOutcomeSuccess),
	}
	current := []Workload{api, edgeAPI}

	_, refusals := PlanRollback(swarmStack, entries, current, []string{"edge_api"})
	require.Equal(t, []RollbackRefusal{{Workload: "edge_api", Reason: ReasonAmbiguousService}}, refusals)

	for name, service := range map[string]string{"api": "api", "edge_edge_api": "edge_api"} {
		targets, refusals := PlanRollback(swarmStack, entries, current, []string{name})
		require.Empty(t, refusals, name)
		require.Equal(t, service, targets[0].Service, name)
	}
}

// A Swarm update that ended unknown still knows the digest the service ran before.
func TestPlanRollbackFromAnUpdateWithUnknownResult(t *testing.T) {
	t.Parallel()

	unknown := updateEntry(swarmStack, "edge_api", digestA, "", portainer.ImageUpdateTriggerManual, portainer.ImageUpdateOutcomeUnknown)
	unknown.PreviousImage = "nginx:latest"
	entries := []portainer.ImageUpdateHistoryEntry{unknown}

	targets, refusals := PlanRollback(swarmStack, entries, []Workload{swarmService("edge_api", digestB, true)}, nil)
	require.Empty(t, refusals)
	require.Equal(t, digestA, targets[0].ToDigest)

	// It did not change the digest after all
	_, refusals = PlanRollback(swarmStack, entries, []Workload{swarmService("edge_api", digestA, true)}, []string{"api"})
	require.Equal(t, []RollbackRefusal{{Workload: "edge_api", Reason: ReasonSamePrevious}}, refusals)
}

func TestPlanRollbackOfAPinnedServiceIsRefused(t *testing.T) {
	t.Parallel()

	stack := *composeStack
	stack.ImagePins = map[string]portainer.StackImagePin{"nginx": {Digest: digestA}}
	entries := []portainer.ImageUpdateHistoryEntry{
		// The rollback ended unknown, but the service runs the pinned digest
		updateEntry(&stack, "nginx", digestB, "", portainer.ImageUpdateTriggerRollback, portainer.ImageUpdateOutcomeUnknown),
		updateEntry(&stack, "nginx", digestA, digestB, portainer.ImageUpdateTriggerManual, portainer.ImageUpdateOutcomeSuccess),
	}

	_, refusals := PlanRollback(&stack, entries, []Workload{composeWorkload("nginx", digestA)}, []string{"nginx"})
	require.Equal(t, []RollbackRefusal{{Workload: "nginx", Reason: ReasonAlreadyRolled}}, refusals)
}
