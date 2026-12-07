package updatehistory

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/datastore"
	"github.com/portainer/portainer/api/filesystem"

	"github.com/stretchr/testify/require"
)

// sequenceInspector returns its results in order and then repeats the last one.
type sequenceInspector struct {
	mu      sync.Mutex
	results [][]Workload
	errs    []error
	calls   int
}

func (s *sequenceInspector) Workloads(context.Context, *portainer.Endpoint, *portainer.Stack) ([]Workload, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	i := min(s.calls, len(s.results)-1)
	s.calls++

	var err error
	if i < len(s.errs) {
		err = s.errs[i]
	}

	return s.results[i], err
}

func (s *sequenceInspector) set(results ...[]Workload) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.results = results
	s.calls = 0
}

type deployFunc func() error

func (f deployFunc) Deploy(context.Context) error   { return f() }
func (f deployFunc) Undeploy(context.Context) error { return nil }
func (f deployFunc) GetResponse() string            { return "" }

const (
	digestA = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	digestB = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	digestC = "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
)

var (
	testEndpoint = &portainer.Endpoint{ID: 1}
	composeStack = &portainer.Stack{ID: 7, Name: "web", EndpointID: 1, Type: portainer.DockerComposeStack}
	swarmStack   = &portainer.Stack{ID: 8, Name: "edge", EndpointID: 1, Type: portainer.DockerSwarmStack}
	admin        = Actor{UserID: 1, Name: "admin"}

	manualRepull = Options{Trigger: portainer.ImageUpdateTriggerManual, Actor: admin, Repull: true}
	gitOps       = Options{Trigger: portainer.ImageUpdateTriggerGitOps, Actor: System, Repull: true}
)

func composeWorkload(name, digest string) Workload {
	return Workload{Key: StackWorkloadKey(1, "web", name), Name: name, Kind: KindComposeService, Image: "nginx:latest", Digest: digest, Converged: true}
}

func swarmService(name, digest string, converged bool, version uint64) Workload {
	return Workload{Key: StackWorkloadKey(1, "edge", name), Name: name, Kind: KindSwarmService, Image: "nginx:latest", Digest: digest, Converged: converged, Version: version}
}

func withSpec(w Workload, spec string) Workload {
	w.Spec = spec

	return w
}

func newTestRecorder(t *testing.T, inspector Inspector) (*Recorder, dataservices.DataStore) {
	t.Helper()

	_, store := datastore.MustNewTestStore(t, false, false)
	require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		if err := tx.Endpoint().Create(&portainer.Endpoint{ID: testEndpoint.ID, Name: "local"}); err != nil {
			return err
		}

		for _, stack := range []*portainer.Stack{composeStack, swarmStack} {
			if err := tx.Stack().Create(&portainer.Stack{ID: stack.ID, Name: stack.Name, EndpointID: stack.EndpointID, Type: stack.Type}); err != nil {
				return err
			}
		}

		return nil
	}))

	recorder := NewRecorder(t.Context(), store, inspector)
	recorder.convergeInterval = 5 * time.Millisecond
	recorder.convergeTimeout = time.Second

	return recorder, store
}

func history(t *testing.T, store dataservices.DataStore, stackID portainer.StackID) []portainer.ImageUpdateHistoryEntry {
	t.Helper()

	entries, err := store.ImageUpdateHistory().ReadByStack(stackID)
	require.NoError(t, err)

	return entries
}

func activity(t *testing.T, store dataservices.DataStore) []portainer.ActivityLog {
	t.Helper()

	logs, err := store.ActivityLog().ReadAll()
	require.NoError(t, err)

	return logs
}

func TestManualRepullRecordsPreviousAndDeployedDigests(t *testing.T) {
	t.Parallel()

	inspector := &sequenceInspector{results: [][]Workload{{composeWorkload("nginx", digestA)}, {composeWorkload("nginx", digestB)}}}
	recorder, store := newTestRecorder(t, inspector)

	var pendingDuringDeploy []portainer.ImageUpdateHistoryEntry
	deployment := recorder.Deployment(deployFunc(func() error {
		pendingDuringDeploy = history(t, store, composeStack.ID)
		return nil
	}), testEndpoint, composeStack, manualRepull)
	require.NoError(t, deployment.Deploy(t.Context()))

	require.Len(t, pendingDuringDeploy, 1)
	require.Equal(t, portainer.ImageUpdateOutcomePending, pendingDuringDeploy[0].Outcome)

	entries := history(t, store, composeStack.ID)
	require.Len(t, entries, 1)
	entry := entries[0]
	require.Equal(t, StackWorkloadKey(1, "web", "nginx"), entry.WorkloadKey)
	require.Equal(t, "nginx", entry.Workload)
	require.Equal(t, KindComposeService, entry.WorkloadKind)
	require.Equal(t, "nginx:latest", entry.Image)
	require.Equal(t, digestA, entry.PreviousDigest)
	require.Equal(t, digestB, entry.DeployedDigest)
	require.Equal(t, portainer.ImageUpdateTriggerManual, entry.Trigger)
	require.Equal(t, portainer.UserID(1), entry.ActorUserID)
	require.Equal(t, "admin", entry.Actor)
	require.Equal(t, portainer.ImageUpdateOutcomeSuccess, entry.Outcome)
	require.NotZero(t, entry.FinishedAt)
	require.NotEmpty(t, entry.RunID)

	logs := activity(t, store)
	require.Len(t, logs, 1)
	require.Equal(t, "image.update.success", logs[0].Action)
	require.Equal(t, "admin", logs[0].Username)
	payload, err := base64.StdEncoding.DecodeString(logs[0].Payload)
	require.NoError(t, err)
	require.Contains(t, string(payload), digestB)
}

func TestManualRepullWithoutNewImageIsKept(t *testing.T) {
	t.Parallel()

	for _, trigger := range []portainer.ImageUpdateTrigger{portainer.ImageUpdateTriggerManual, portainer.ImageUpdateTriggerExtension} {
		inspector := &sequenceInspector{results: [][]Workload{{composeWorkload("nginx", digestA)}}}
		recorder, store := newTestRecorder(t, inspector)

		run := recorder.Begin(t.Context(), testEndpoint, composeStack, Options{Trigger: trigger, Actor: admin, Repull: true})
		run.Finish(t.Context(), nil)

		entries := history(t, store, composeStack.ID)
		require.Len(t, entries, 1, trigger)
		require.Equal(t, digestA, entries[0].DeployedDigest)
		require.Equal(t, portainer.ImageUpdateOutcomeSuccess, entries[0].Outcome)
	}
}

func TestPeriodicRunsWithoutNewImageAreNotRecorded(t *testing.T) {
	t.Parallel()

	for _, trigger := range []portainer.ImageUpdateTrigger{portainer.ImageUpdateTriggerGitOps, portainer.ImageUpdateTriggerWebhook, portainer.ImageUpdateTriggerSchedule} {
		inspector := &sequenceInspector{results: [][]Workload{{composeWorkload("nginx", digestA), composeWorkload("db", digestB)}}}
		recorder, store := newTestRecorder(t, inspector)

		for range 25 {
			run := recorder.Begin(t.Context(), testEndpoint, composeStack, Options{Trigger: trigger, Actor: System, Repull: true})
			run.Finish(t.Context(), nil)
		}

		require.Empty(t, history(t, store, composeStack.ID), trigger)
		require.Empty(t, activity(t, store), trigger)
	}
}

func TestRedeployWithoutImageChangeIsNotAnImageUpdate(t *testing.T) {
	t.Parallel()

	inspector := &sequenceInspector{results: [][]Workload{{composeWorkload("nginx", digestA)}}}
	recorder, store := newTestRecorder(t, inspector)

	run := recorder.Begin(t.Context(), testEndpoint, composeStack, Options{Trigger: portainer.ImageUpdateTriggerManual, Actor: admin})
	run.Finish(t.Context(), nil)

	// Digests unknown both times and the same reference: nothing changed either
	inspector.set([]Workload{composeWorkload("nginx", "")})
	run = recorder.Begin(t.Context(), testEndpoint, composeStack, Options{Trigger: portainer.ImageUpdateTriggerManual, Actor: admin})
	run.Finish(t.Context(), nil)

	require.Empty(t, history(t, store, composeStack.ID))
	require.Empty(t, activity(t, store))
}

func TestFailedDeployIsRecordedAsFailedWithTheAttemptedImage(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filesystem.JoinPaths(dir, "docker-compose.yml"), []byte("services:\n  nginx:\n    image: nginx:does-not-exist\n"), 0o600))
	stack := *composeStack
	stack.ProjectPath = dir
	stack.EntryPoint = "docker-compose.yml"

	inspector := &sequenceInspector{results: [][]Workload{{composeWorkload("nginx", digestA)}}}
	recorder, store := newTestRecorder(t, inspector)

	deployErr := errors.New("registry password=hunter2 rejected")
	deployment := recorder.Deployment(deployFunc(func() error { return deployErr }), testEndpoint, &stack, Options{Trigger: portainer.ImageUpdateTriggerManual, Actor: admin})
	require.ErrorIs(t, deployment.Deploy(t.Context()), deployErr)

	entries := history(t, store, composeStack.ID)
	require.Len(t, entries, 1)
	require.Equal(t, portainer.ImageUpdateOutcomeFailed, entries[0].Outcome)
	require.Equal(t, digestA, entries[0].DeployedDigest, "the digest still running after the failure")
	require.Equal(t, "nginx:latest", entries[0].Image)
	require.Equal(t, "nginx:does-not-exist", entries[0].AttemptedImage)
	require.NotContains(t, entries[0].Message, "hunter2")

	logs := activity(t, store)
	require.Len(t, logs, 1)
	require.Equal(t, "image.update.failed", logs[0].Action)
	require.NotContains(t, logs[0].Payload, base64.StdEncoding.EncodeToString([]byte("hunter2")))
}

func TestFailedDeployThatRemovedTheServiceKeepsTheAttemptedImage(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filesystem.JoinPaths(dir, "docker-compose.yml"), []byte("services:\n  nginx:\n    image: nginx:does-not-exist\n"), 0o600))
	stack := *composeStack
	stack.ProjectPath = dir
	stack.EntryPoint = "docker-compose.yml"

	inspector := &sequenceInspector{results: [][]Workload{{composeWorkload("nginx", digestA)}, {}}}
	recorder, store := newTestRecorder(t, inspector)

	run := recorder.Begin(t.Context(), testEndpoint, &stack, manualRepull)
	run.Finish(t.Context(), errors.New("pull failed"))

	entries := history(t, store, composeStack.ID)
	require.Len(t, entries, 1)
	require.Equal(t, portainer.ImageUpdateOutcomeFailed, entries[0].Outcome)
	require.Empty(t, entries[0].DeployedDigest)
	require.Equal(t, "nginx:does-not-exist", entries[0].AttemptedImage)
}

func TestFailedDeployWithoutWorkloadsRecordsTheStack(t *testing.T) {
	t.Parallel()

	recorder, store := newTestRecorder(t, nil)

	run := recorder.Begin(t.Context(), testEndpoint, composeStack, Options{Trigger: portainer.ImageUpdateTriggerWebhook, Actor: System, Repull: true})
	run.Finish(t.Context(), errors.New("boom"))

	entries := history(t, store, composeStack.ID)
	require.Len(t, entries, 1)
	require.Equal(t, KindStack, entries[0].WorkloadKind)
	require.Equal(t, portainer.ImageUpdateOutcomeFailed, entries[0].Outcome)
	require.Equal(t, SystemActor, entries[0].Actor)
}

func TestRetryCapturesDigestsBeforeTheRecoveryTeardown(t *testing.T) {
	t.Parallel()

	// After the teardown nothing runs; the redeploy brings digest B
	inspector := &sequenceInspector{results: [][]Workload{{composeWorkload("nginx", digestA)}, {}, {composeWorkload("nginx", digestB)}}}
	recorder, store := newTestRecorder(t, inspector)

	deployment := recorder.Deployment(deployFunc(func() error { return nil }), testEndpoint, composeStack, manualRepull)
	require.NoError(t, deployment.Undeploy(t.Context()))
	inspector.set([]Workload{composeWorkload("nginx", digestB)})
	require.NoError(t, deployment.Deploy(t.Context()))

	entries := history(t, store, composeStack.ID)
	require.Len(t, entries, 1)
	require.Equal(t, digestA, entries[0].PreviousDigest)
	require.Equal(t, digestB, entries[0].DeployedDigest)
}

func TestAddedAndRemovedServices(t *testing.T) {
	t.Parallel()

	inspector := &sequenceInspector{results: [][]Workload{
		{composeWorkload("old", digestA)},
		{composeWorkload("new", digestB)},
	}}
	recorder, store := newTestRecorder(t, inspector)

	run := recorder.Begin(t.Context(), testEndpoint, composeStack, manualRepull)
	run.Finish(t.Context(), nil)

	entries := history(t, store, composeStack.ID)
	require.Len(t, entries, 1, "a removed service is not an image update")
	require.Equal(t, "new", entries[0].Workload)
	require.Empty(t, entries[0].PreviousDigest)
	require.Equal(t, digestB, entries[0].DeployedDigest)
}

func TestSingleServiceRunsOnlyRecordThatService(t *testing.T) {
	t.Parallel()

	inspector := &sequenceInspector{results: [][]Workload{
		{composeWorkload("nginx", digestA), composeWorkload("db", digestA)},
		{composeWorkload("nginx", digestB), composeWorkload("db", digestB)},
	}}
	recorder, store := newTestRecorder(t, inspector)

	run := recorder.Begin(t.Context(), testEndpoint, composeStack, Options{Trigger: portainer.ImageUpdateTriggerManual, Actor: admin, Repull: true, Workload: "nginx"})
	run.Finish(t.Context(), nil)

	entries := history(t, store, composeStack.ID)
	require.Len(t, entries, 1)
	require.Equal(t, "nginx", entries[0].Workload)
}

func TestSwarmStaysPendingUntilTasksConverge(t *testing.T) {
	t.Parallel()

	inspector := &sequenceInspector{results: [][]Workload{
		{swarmService("api", digestA, true, 1)},
		{swarmService("api", digestA, false, 2)},
		{swarmService("api", digestA, false, 2)},
		{swarmService("api", digestB, true, 2)},
	}}
	recorder, store := newTestRecorder(t, inspector)

	run := recorder.Begin(t.Context(), testEndpoint, swarmStack, manualRepull)
	run.Finish(t.Context(), nil)
	recorder.Wait()

	entries := history(t, store, swarmStack.ID)
	require.Len(t, entries, 1)
	require.Equal(t, portainer.ImageUpdateOutcomeSuccess, entries[0].Outcome)
	require.Equal(t, digestA, entries[0].PreviousDigest)
	require.Equal(t, digestB, entries[0].DeployedDigest)
	require.Empty(t, entries[0].Message)
	require.Len(t, activity(t, store), 1)
}

func TestSwarmFollowUpOnlySettlesPendingEntries(t *testing.T) {
	t.Parallel()

	// "db" did not change and is dropped at Finish; "api" is still rolling out
	inspector := &sequenceInspector{results: [][]Workload{
		{swarmService("api", digestA, true, 1), swarmService("db", digestA, true, 1)},
		{swarmService("api", digestA, false, 2), swarmService("db", digestA, true, 2)},
		{swarmService("api", digestB, true, 2), swarmService("db", digestA, true, 2)},
	}}
	recorder, store := newTestRecorder(t, inspector)

	run := recorder.Begin(t.Context(), testEndpoint, swarmStack, gitOps)
	run.Finish(t.Context(), nil)
	recorder.Wait()

	entries := history(t, store, swarmStack.ID)
	require.Len(t, entries, 1, "the follow-up does not re-add the unchanged service")
	require.Equal(t, "api", entries[0].Workload)
	require.Equal(t, portainer.ImageUpdateOutcomeSuccess, entries[0].Outcome)
}

func TestSwarmFollowUpDoesNotAdoptALaterRollout(t *testing.T) {
	t.Parallel()

	inspector := &sequenceInspector{results: [][]Workload{
		{withSpec(swarmService("api", digestA, true, 1), "nginx@"+digestA)},
		{withSpec(swarmService("api", digestA, false, 2), "nginx@"+digestB)},
		// Someone else set the service to another image meanwhile
		{withSpec(swarmService("api", digestC, true, 3), "nginx@"+digestC)},
	}}
	recorder, store := newTestRecorder(t, inspector)

	run := recorder.Begin(t.Context(), testEndpoint, swarmStack, manualRepull)
	run.Finish(t.Context(), nil)
	recorder.Wait()

	entries := history(t, store, swarmStack.ID)
	require.Len(t, entries, 1)
	require.Equal(t, portainer.ImageUpdateOutcomeUnknown, entries[0].Outcome)
	require.Empty(t, entries[0].DeployedDigest)
	require.Equal(t, supersededMessage, entries[0].Message)
}

func TestANewRunSupersedesAPendingOne(t *testing.T) {
	t.Parallel()

	inspector := &sequenceInspector{results: [][]Workload{{swarmService("api", digestA, true, 1)}, {swarmService("api", digestA, false, 2)}}}
	recorder, store := newTestRecorder(t, inspector)
	recorder.convergeInterval = time.Hour

	first := recorder.Begin(t.Context(), testEndpoint, swarmStack, manualRepull)
	first.Finish(t.Context(), nil)

	inspector.set([]Workload{swarmService("api", digestA, false, 2)}, []Workload{swarmService("api", digestB, true, 3)})
	second := recorder.Begin(t.Context(), testEndpoint, swarmStack, manualRepull)
	second.Finish(t.Context(), nil)
	recorder.Wait()

	entries := history(t, store, swarmStack.ID)
	require.Len(t, entries, 2)
	byRun := map[string]portainer.ImageUpdateHistoryEntry{}
	for _, entry := range entries {
		byRun[entry.RunID] = entry
	}
	require.Equal(t, portainer.ImageUpdateOutcomeUnknown, byRun[first.id].Outcome)
	require.Equal(t, supersededMessage, byRun[first.id].Message)
	require.Equal(t, portainer.ImageUpdateOutcomeSuccess, byRun[second.id].Outcome)
	require.Equal(t, digestB, byRun[second.id].DeployedDigest)
}

func TestSwarmRollbackIsRecordedAsFailed(t *testing.T) {
	t.Parallel()

	rolledBack := swarmService("api", digestA, true, 2)
	rolledBack.Failure = "Swarm rolled back the service update"
	inspector := &sequenceInspector{results: [][]Workload{{swarmService("api", digestA, true, 1)}, {rolledBack}}}
	recorder, store := newTestRecorder(t, inspector)

	run := recorder.Begin(t.Context(), testEndpoint, swarmStack, gitOps)
	run.Finish(t.Context(), nil)
	recorder.Wait()

	entries := history(t, store, swarmStack.ID)
	require.Len(t, entries, 1)
	require.Equal(t, portainer.ImageUpdateOutcomeFailed, entries[0].Outcome)
	require.Equal(t, rolledBack.Failure, entries[0].Message)
}

func TestAnOldRollbackOfAnUntouchedServiceIsNotThisRunsFailure(t *testing.T) {
	t.Parallel()

	untouched := swarmService("api", digestA, true, 5)
	untouched.Failure = "Swarm rolled back the service update"
	inspector := &sequenceInspector{results: [][]Workload{{untouched}}}
	recorder, store := newTestRecorder(t, inspector)

	run := recorder.Begin(t.Context(), testEndpoint, swarmStack, manualRepull)
	run.Finish(t.Context(), nil)

	entries := history(t, store, swarmStack.ID)
	require.Len(t, entries, 1)
	require.Equal(t, portainer.ImageUpdateOutcomeSuccess, entries[0].Outcome)
}

func TestSwarmThatNeverConvergesEndsUnknown(t *testing.T) {
	t.Parallel()

	inspector := &sequenceInspector{results: [][]Workload{{swarmService("api", digestA, true, 1)}, {swarmService("api", "", false, 2)}}}
	recorder, store := newTestRecorder(t, inspector)
	recorder.convergeTimeout = 20 * time.Millisecond

	run := recorder.Begin(t.Context(), testEndpoint, swarmStack, manualRepull)
	run.Finish(t.Context(), nil)
	recorder.Wait()

	entries := history(t, store, swarmStack.ID)
	require.Len(t, entries, 1)
	require.Equal(t, portainer.ImageUpdateOutcomeUnknown, entries[0].Outcome)
	require.Equal(t, timeoutMessage, entries[0].Message)
	require.NotZero(t, entries[0].FinishedAt)

	logs := activity(t, store)
	require.Len(t, logs, 1)
	require.Equal(t, "image.update.unknown", logs[0].Action)
}

func TestFollowUpsStopWithTheServer(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	inspector := &sequenceInspector{results: [][]Workload{{swarmService("api", digestA, true, 1)}, {swarmService("api", "", false, 2)}}}
	_, store := newTestRecorder(t, nil)
	recorder := NewRecorder(ctx, store, inspector)
	recorder.convergeInterval = time.Millisecond

	run := recorder.Begin(t.Context(), testEndpoint, swarmStack, manualRepull)
	run.Finish(t.Context(), nil)
	cancel()
	recorder.Wait()

	entries := history(t, store, swarmStack.ID)
	require.Len(t, entries, 1)
	require.Equal(t, portainer.ImageUpdateOutcomePending, entries[0].Outcome, "finalized at the next start")
}

func TestInterruptedUpdatesAreFinalizedAtStartup(t *testing.T) {
	t.Parallel()

	_, store := newTestRecorder(t, nil)
	pending := &portainer.ImageUpdateHistoryEntry{WorkloadKey: "1/web/nginx", StackID: 7, PreviousDigest: digestA, Outcome: portainer.ImageUpdateOutcomePending}
	done := &portainer.ImageUpdateHistoryEntry{WorkloadKey: "1/web/db", StackID: 7, DeployedDigest: digestA, Outcome: portainer.ImageUpdateOutcomeSuccess}
	require.NoError(t, store.ImageUpdateHistory().Create(pending))
	require.NoError(t, store.ImageUpdateHistory().Create(done))

	require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		return FinalizeInterruptedTx(tx, time.Now())
	}))

	finalized, err := store.ImageUpdateHistory().Read(pending.ID)
	require.NoError(t, err)
	require.Equal(t, portainer.ImageUpdateOutcomeUnknown, finalized.Outcome)
	require.Equal(t, interruptedMessage, finalized.Message)
	require.NotZero(t, finalized.FinishedAt)

	untouched, err := store.ImageUpdateHistory().Read(done.ID)
	require.NoError(t, err)
	require.Equal(t, *done, *untouched)
}

func TestNonDockerStacksAreNotRecorded(t *testing.T) {
	t.Parallel()

	recorder, store := newTestRecorder(t, nil)
	kube := &portainer.Stack{ID: 9, Name: "kube", EndpointID: 1, Type: portainer.KubernetesStack}

	run := recorder.Begin(t.Context(), testEndpoint, kube, manualRepull)
	require.Nil(t, run)
	run.Finish(t.Context(), nil)

	inner := deployFunc(func() error { return nil })
	require.NotNil(t, recorder.Deployment(inner, testEndpoint, kube, manualRepull))
	_, wrapped := recorder.Deployment(inner, testEndpoint, kube, manualRepull).(*recordedDeployment)
	require.False(t, wrapped)
	require.Empty(t, history(t, store, kube.ID))
}

func TestNilRecorderRecordsNothing(t *testing.T) {
	t.Parallel()

	var recorder *Recorder
	run := recorder.Begin(t.Context(), testEndpoint, composeStack, manualRepull)
	require.Nil(t, run)
	run.Finish(t.Context(), nil)

	inner := deployFunc(func() error { return nil })
	_, wrapped := recorder.Deployment(inner, testEndpoint, composeStack, manualRepull).(*recordedDeployment)
	require.False(t, wrapped)
	require.Nil(t, FromContext(t.Context()))
	require.Equal(t, recorder, FromContext(WithRecorder(t.Context(), recorder)))
}

func TestBeginWorkloadRecordsOnlyServicesOfManagedStacks(t *testing.T) {
	t.Parallel()

	inspector := &sequenceInspector{results: [][]Workload{
		{swarmService("edge_api", digestA, true, 1), swarmService("edge_db", digestA, true, 1)},
		{swarmService("edge_api", digestB, true, 2), swarmService("edge_db", digestA, true, 1)},
	}}
	recorder, store := newTestRecorder(t, inspector)

	// Not a stack Vessel manages: nothing to record
	require.Nil(t, recorder.BeginWorkload(t.Context(), testEndpoint, portainer.DockerSwarmStack, "other", "other_api", Options{Trigger: portainer.ImageUpdateTriggerWebhook, Actor: System}))
	require.Nil(t, recorder.BeginWorkload(t.Context(), testEndpoint, portainer.DockerComposeStack, "edge", "edge_api", Options{Trigger: portainer.ImageUpdateTriggerWebhook, Actor: System}))
	require.Nil(t, recorder.BeginWorkload(t.Context(), &portainer.Endpoint{ID: 2}, portainer.DockerSwarmStack, "edge", "edge_api", Options{Trigger: portainer.ImageUpdateTriggerWebhook, Actor: System}))

	run := recorder.BeginWorkload(t.Context(), testEndpoint, portainer.DockerSwarmStack, "edge", "edge_api", Options{Trigger: portainer.ImageUpdateTriggerWebhook, Actor: System, Repull: true})
	require.NotNil(t, run)
	run.Finish(t.Context(), nil)

	entries := history(t, store, swarmStack.ID)
	require.Len(t, entries, 1)
	require.Equal(t, "edge_api", entries[0].Workload)
	require.Equal(t, portainer.ImageUpdateTriggerWebhook, entries[0].Trigger)
	require.Equal(t, digestB, entries[0].DeployedDigest)

	// The change is Vessel's own: the image check does not call it observed
	observed, err := recorder.Observe(swarmStack, []Workload{swarmService("edge_api", digestB, true, 2)}, time.Now().Add(2*time.Second))
	require.NoError(t, err)
	require.Empty(t, observed)
}

func TestUserActor(t *testing.T) {
	t.Parallel()

	require.Equal(t, System, UserActor(nil))
	require.Equal(t, Actor{UserID: 3, Name: "ops"}, UserActor(&portainer.User{ID: 3, Username: "ops"}))
}

func stackStates(r *Recorder) int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return len(r.stacks)
}

func TestAPanickingDeploymentEndsItsRun(t *testing.T) {
	t.Parallel()

	inspector := &sequenceInspector{results: [][]Workload{{composeWorkload("nginx", digestA)}}}
	recorder, store := newTestRecorder(t, inspector)

	deployment := recorder.Deployment(deployFunc(func() error { panic("boom") }), testEndpoint, composeStack, manualRepull)
	require.PanicsWithValue(t, "boom", func() { _ = deployment.Deploy(t.Context()) })

	entries := history(t, store, composeStack.ID)
	require.Len(t, entries, 1)
	require.Equal(t, portainer.ImageUpdateOutcomeFailed, entries[0].Outcome)
	require.Zero(t, stackStates(recorder), "nothing of the run is left behind")

	// The stack is not stuck: the image check and later runs go ahead
	observed, err := recorder.Observe(composeStack, []Workload{composeWorkload("nginx", digestB)}, time.Now().Add(2*time.Second))
	require.NoError(t, err)
	require.Len(t, observed, 1)

	done := make(chan struct{})
	go func() {
		defer close(done)
		run := recorder.Begin(t.Context(), testEndpoint, composeStack, manualRepull)
		run.Finish(t.Context(), nil)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a run after the panic waited for the stack")
	}
}

func TestAServiceUpdateDoesNotWaitForAStackDeployment(t *testing.T) {
	t.Parallel()

	inspector := &sequenceInspector{results: [][]Workload{{composeWorkload("nginx", digestA), composeWorkload("db", digestA)}}}
	recorder, store := newTestRecorder(t, inspector)

	release := make(chan struct{})
	deploying := make(chan struct{})
	deployed := make(chan struct{})
	go func() {
		defer close(deployed)
		deployment := recorder.Deployment(deployFunc(func() error {
			close(deploying)
			<-release
			return nil
		}), testEndpoint, composeStack, gitOps)
		_ = deployment.Deploy(t.Context())
	}()
	<-deploying

	// While the stack deploys, the image check stays away from it
	observed, err := recorder.Observe(composeStack, []Workload{composeWorkload("nginx", digestB)}, time.Now().Add(2*time.Second))
	require.NoError(t, err)
	require.Empty(t, observed)

	// A single-service update of the same stack runs without waiting
	inspector.set([]Workload{composeWorkload("nginx", digestB), composeWorkload("db", digestA)})
	done := make(chan struct{})
	go func() {
		defer close(done)
		run := recorder.Begin(t.Context(), testEndpoint, composeStack, Options{Trigger: portainer.ImageUpdateTriggerManual, Actor: admin, Repull: true, Workload: "nginx"})
		run.Finish(t.Context(), nil)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the service update waited for the stack deployment")
	}

	close(release)
	<-deployed

	byWorkload := map[string]portainer.ImageUpdateHistoryEntry{}
	for _, entry := range history(t, store, composeStack.ID) {
		byWorkload[entry.Workload+"/"+string(entry.Trigger)] = entry
	}
	require.Equal(t, portainer.ImageUpdateOutcomeSuccess, byWorkload["nginx/manual"].Outcome)
	require.Equal(t, digestB, byWorkload["nginx/manual"].DeployedDigest)
	require.Equal(t, portainer.ImageUpdateOutcomeUnknown, byWorkload["nginx/gitops"].Outcome, "the service update overlapped it")
	_, dbRecorded := byWorkload["db/gitops"]
	require.False(t, dbRecorded, "db did not change")
	require.Zero(t, stackStates(recorder))
}

func TestAServiceUpdateOnlySupersedesThatService(t *testing.T) {
	t.Parallel()

	inspector := &sequenceInspector{results: [][]Workload{
		{swarmService("edge_api", digestA, true, 1), swarmService("edge_db", digestA, true, 1)},
		{swarmService("edge_api", digestA, false, 2), swarmService("edge_db", digestA, false, 2)},
	}}
	recorder, store := newTestRecorder(t, inspector)
	recorder.convergeInterval = 20 * time.Millisecond

	stackRun := recorder.Begin(t.Context(), testEndpoint, swarmStack, gitOps)
	stackRun.Finish(t.Context(), nil)

	// A force update of edge_api while both services still converge
	inspector.set([]Workload{swarmService("edge_api", digestA, false, 2), swarmService("edge_db", digestA, false, 2)},
		[]Workload{swarmService("edge_api", digestB, true, 3), swarmService("edge_db", digestB, true, 2)})
	serviceRun := recorder.BeginWorkload(t.Context(), testEndpoint, portainer.DockerSwarmStack, "edge", "edge_api",
		Options{Trigger: portainer.ImageUpdateTriggerManual, Actor: admin, Repull: true})
	require.NotNil(t, serviceRun)
	serviceRun.Finish(t.Context(), nil)
	recorder.Wait()

	byRun := map[string]portainer.ImageUpdateHistoryEntry{}
	for _, entry := range history(t, store, swarmStack.ID) {
		byRun[entry.RunID+"/"+entry.Workload] = entry
	}
	require.Equal(t, portainer.ImageUpdateOutcomeUnknown, byRun[stackRun.id+"/edge_api"].Outcome)
	require.Equal(t, supersededMessage, byRun[stackRun.id+"/edge_api"].Message)
	require.Equal(t, portainer.ImageUpdateOutcomeSuccess, byRun[stackRun.id+"/edge_db"].Outcome, "the other service was not touched")
	require.Equal(t, digestB, byRun[stackRun.id+"/edge_db"].DeployedDigest)
	require.Equal(t, portainer.ImageUpdateOutcomeSuccess, byRun[serviceRun.id+"/edge_api"].Outcome)
	require.Zero(t, stackStates(recorder))
}

func TestNothingIsWrittenBackForADeletedStack(t *testing.T) {
	t.Parallel()

	inspector := &sequenceInspector{results: [][]Workload{{composeWorkload("nginx", digestA)}, {composeWorkload("nginx", digestB)}}}
	recorder, store := newTestRecorder(t, inspector)

	run := recorder.Begin(t.Context(), testEndpoint, composeStack, manualRepull)
	// The stack is deleted while it deploys
	require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		if err := tx.Stack().Delete(composeStack.ID); err != nil {
			return err
		}

		return tx.ImageUpdateHistory().DeleteByStack(composeStack.ID)
	}))
	run.Finish(t.Context(), nil)

	require.Empty(t, history(t, store, composeStack.ID))
	require.Empty(t, activity(t, store))
	require.Zero(t, stackStates(recorder))
}

// R2: Swarm writes its own update status, which bumps the service version
func TestSwarmProgressUpdatesDoNotSupersedeTheRollout(t *testing.T) {
	t.Parallel()

	spec := "nginx@" + digestB
	inspector := &sequenceInspector{results: [][]Workload{
		{withSpec(swarmService("api", digestA, true, 1), "nginx@"+digestA)},
		{withSpec(swarmService("api", digestA, false, 2), spec)},
		{withSpec(swarmService("api", digestA, false, 3), spec)},
		{withSpec(swarmService("api", digestB, true, 4), spec)},
	}}
	recorder, store := newTestRecorder(t, inspector)

	run := recorder.Begin(t.Context(), testEndpoint, swarmStack, manualRepull)
	run.Finish(t.Context(), nil)
	recorder.Wait()

	entries := history(t, store, swarmStack.ID)
	require.Len(t, entries, 1)
	require.Equal(t, portainer.ImageUpdateOutcomeSuccess, entries[0].Outcome)
	require.Equal(t, digestB, entries[0].DeployedDigest)
}

// R2: Finish could not read the services; the first read seeds the rollout
func TestFollowUpSeedsTheRolloutWhenFinishCouldNotRead(t *testing.T) {
	t.Parallel()

	spec := "nginx@" + digestB
	inspector := &sequenceInspector{
		results: [][]Workload{
			{withSpec(swarmService("api", digestA, true, 1), "nginx@"+digestA)},
			nil,
			{withSpec(swarmService("api", digestA, false, 3), spec)},
			{withSpec(swarmService("api", digestB, true, 4), spec)},
		},
		errs: []error{nil, errors.New("engine unavailable")},
	}
	recorder, store := newTestRecorder(t, inspector)

	run := recorder.Begin(t.Context(), testEndpoint, swarmStack, manualRepull)
	run.Finish(t.Context(), nil)
	recorder.Wait()

	entries := history(t, store, swarmStack.ID)
	require.Len(t, entries, 1)
	require.Equal(t, portainer.ImageUpdateOutcomeSuccess, entries[0].Outcome)
	require.Equal(t, digestB, entries[0].DeployedDigest)
}

// R3: nothing is written back for a deleted environment
func TestNothingIsWrittenBackForADeletedEnvironment(t *testing.T) {
	t.Parallel()

	inspector := &sequenceInspector{results: [][]Workload{{composeWorkload("nginx", digestA)}, {composeWorkload("nginx", digestB)}}}
	recorder, store := newTestRecorder(t, inspector)

	run := recorder.Begin(t.Context(), testEndpoint, composeStack, manualRepull)
	require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		if err := tx.Endpoint().DeleteEndpoint(testEndpoint.ID); err != nil {
			return err
		}

		return tx.ImageUpdateHistory().DeleteByEnvironment(testEndpoint.ID)
	}))
	run.Finish(t.Context(), nil)

	require.Empty(t, history(t, store, composeStack.ID))
	require.Empty(t, activity(t, store))
}

// R3: the image check does not restore the history of a deleted stack
func TestObserveDoesNotWriteForADeletedStack(t *testing.T) {
	t.Parallel()

	recorder, store := newTestRecorder(t, nil)
	require.NoError(t, store.ImageUpdateHistory().Create(&portainer.ImageUpdateHistoryEntry{
		WorkloadKey: StackWorkloadKey(1, "web", "nginx"), EnvironmentID: 1, StackID: composeStack.ID,
		DeployedDigest: digestA, Outcome: portainer.ImageUpdateOutcomeSuccess, StartedAt: 1, FinishedAt: 1,
	}))
	require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		// The stack record goes first; its history in the same teardown
		return tx.Stack().Delete(composeStack.ID)
	}))

	observed, err := recorder.Observe(composeStack, []Workload{composeWorkload("nginx", digestB)}, time.Now())
	require.NoError(t, err)
	require.Empty(t, observed)
	require.Len(t, history(t, store, composeStack.ID), 1, "only the entry that existed")
	require.Empty(t, activity(t, store))
}

// R4: a periodic run over a service scaled to zero records nothing
func TestUnchangedServiceScaledToZeroIsNotRecorded(t *testing.T) {
	t.Parallel()

	idle := withSpec(swarmService("worker", "", true, 1), "nginx@"+digestA)
	idle.ScaledToZero = true
	after := idle
	after.Version = 2
	inspector := &sequenceInspector{results: [][]Workload{{idle}, {after}}}
	recorder, store := newTestRecorder(t, inspector)

	for range 3 {
		inspector.set([]Workload{idle}, []Workload{after})
		run := recorder.Begin(t.Context(), testEndpoint, swarmStack, gitOps)
		run.Finish(t.Context(), nil)
	}
	recorder.Wait()

	require.Empty(t, history(t, store, swarmStack.ID))
	require.Empty(t, activity(t, store))
}

// R5: a follow-up past its deadline does not record success
func TestAnExpiredFollowUpDoesNotRecordSuccess(t *testing.T) {
	t.Parallel()

	spec := "nginx@" + digestB
	inspector := &sequenceInspector{results: [][]Workload{
		{withSpec(swarmService("api", digestA, true, 1), "nginx@"+digestA)},
		{withSpec(swarmService("api", digestA, false, 2), spec)},
		{withSpec(swarmService("api", digestB, true, 2), spec)},
	}}
	recorder, store := newTestRecorder(t, inspector)
	recorder.convergeTimeout = 0

	run := recorder.Begin(t.Context(), testEndpoint, swarmStack, manualRepull)
	run.Finish(t.Context(), nil)
	recorder.Wait()

	entries := history(t, store, swarmStack.ID)
	require.Len(t, entries, 1)
	require.Equal(t, portainer.ImageUpdateOutcomeUnknown, entries[0].Outcome)
	require.Equal(t, timeoutMessage, entries[0].Message)
}

// R6: an overlapping run does not claim a service another running run added
func TestOverlappingRunsDoNotClaimEachOthersNewServices(t *testing.T) {
	t.Parallel()

	inspector := &sequenceInspector{results: [][]Workload{{composeWorkload("nginx", digestA)}}}
	recorder, store := newTestRecorder(t, inspector)

	first := recorder.Begin(t.Context(), testEndpoint, composeStack, manualRepull)
	second := recorder.Begin(t.Context(), testEndpoint, composeStack, manualRepull)

	// The second run adds "cache"; the first is still deploying
	inspector.set([]Workload{composeWorkload("nginx", digestA), composeWorkload("cache", digestB)})
	second.Finish(t.Context(), nil)
	first.Finish(t.Context(), nil)

	byRun := map[string][]string{}
	for _, entry := range history(t, store, composeStack.ID) {
		byRun[entry.RunID] = append(byRun[entry.RunID], entry.Workload)
	}
	require.NotContains(t, byRun[first.id], "cache")
	require.Contains(t, byRun[second.id], "cache")
}

// R6: the image check leaves alone a workload whose Vessel update is unfinished
func TestObserveSkipsWorkloadsOwnedByAnUnfinishedRun(t *testing.T) {
	t.Parallel()

	spec := "nginx@" + digestB
	inspector := &sequenceInspector{results: [][]Workload{
		{withSpec(swarmService("api", digestA, true, 1), "nginx@"+digestA), withSpec(swarmService("db", digestA, true, 1), "db@"+digestA)},
		{withSpec(swarmService("api", digestA, false, 2), spec), withSpec(swarmService("db", digestB, true, 2), "db@"+digestB)},
	}}
	recorder, _ := newTestRecorder(t, inspector)
	recorder.convergeInterval = time.Hour

	run := recorder.Begin(t.Context(), testEndpoint, swarmStack, manualRepull)
	run.Finish(t.Context(), nil)

	// api is still rolling out: running B on some node is this run's doing
	observed, err := recorder.Observe(swarmStack, []Workload{withSpec(swarmService("api", digestB, true, 3), spec)}, time.Now().Add(2*time.Second))
	require.NoError(t, err)
	require.Empty(t, observed)
}

type panickingInspector struct{}

func (panickingInspector) Workloads(context.Context, *portainer.Endpoint, *portainer.Stack) ([]Workload, error) {
	panic("inspect")
}

// R9: a panic while Begin or Finish read the stack leaves nothing behind
func TestPanicsWhileReadingTheStackLeaveNothingBehind(t *testing.T) {
	t.Parallel()

	_, store := newTestRecorder(t, nil)
	recorder := NewRecorder(t.Context(), store, panickingInspector{})

	require.PanicsWithValue(t, "inspect", func() {
		recorder.Begin(t.Context(), testEndpoint, composeStack, manualRepull)
	})
	require.Zero(t, stackStates(recorder))

	recorder.inspector = nil
	run := recorder.Begin(t.Context(), testEndpoint, composeStack, manualRepull)
	recorder.inspector = panickingInspector{}
	require.PanicsWithValue(t, "inspect", func() { run.Finish(t.Context(), nil) })
	require.Zero(t, stackStates(recorder))

	// The image check is not blocked by a run that never finished
	recorder.inspector = nil
	require.NoError(t, store.ImageUpdateHistory().Create(&portainer.ImageUpdateHistoryEntry{
		WorkloadKey: StackWorkloadKey(1, "web", "nginx"), EnvironmentID: 1, StackID: composeStack.ID,
		DeployedDigest: digestA, Outcome: portainer.ImageUpdateOutcomeSuccess, StartedAt: 1, FinishedAt: 1,
	}))
	observed, err := recorder.Observe(composeStack, []Workload{composeWorkload("nginx", digestB)}, time.Now().Add(2*time.Second))
	require.NoError(t, err)
	require.Len(t, observed, 1)
}

// R7: Swarm services are observed from the cluster-wide reading only when settled
func TestObserveRunningUsesTheClusterWideReading(t *testing.T) {
	t.Parallel()

	inspector := &sequenceInspector{results: [][]Workload{{swarmService("api", digestB, false, 2)}}}
	recorder, store := newTestRecorder(t, inspector)
	require.NoError(t, store.ImageUpdateHistory().Create(&portainer.ImageUpdateHistoryEntry{
		WorkloadKey: StackWorkloadKey(1, "edge", "api"), EnvironmentID: 1, StackID: swarmStack.ID,
		DeployedDigest: digestA, Outcome: portainer.ImageUpdateOutcomeSuccess, StartedAt: 1, FinishedAt: 1,
	}))

	// Tasks on some node still run another digest
	observed, err := recorder.ObserveRunning(t.Context(), testEndpoint, swarmStack)
	require.NoError(t, err)
	require.Empty(t, observed)

	inspector.set([]Workload{swarmService("api", digestB, true, 3)})
	observed, err = recorder.ObserveRunning(t.Context(), testEndpoint, swarmStack)
	require.NoError(t, err)
	require.Len(t, observed, 1)
}

// R10: time spent waiting to record does not shorten the deployment
func TestRecordingDoesNotEatTheDeploymentDeadline(t *testing.T) {
	t.Parallel()

	recorder, _ := newTestRecorder(t, nil)
	state := recorder.acquire(composeStack.ID)
	state.mu.Lock()
	go func() {
		time.Sleep(300 * time.Millisecond)
		state.mu.Unlock()
		recorder.release(composeStack.ID, state)
	}()

	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()

	var left time.Duration
	deployment := recorder.Deployment(deadlineReader{left: &left}, testEndpoint, composeStack, manualRepull)
	require.NoError(t, deployment.Deploy(ctx))
	require.Greater(t, left, 350*time.Millisecond, "the deployment kept the time it had when it was started")
}

type deadlineReader struct {
	deployFunc
	left *time.Duration
}

func (d deadlineReader) Deploy(ctx context.Context) error {
	deadline, _ := ctx.Deadline()
	*d.left = time.Until(deadline)

	return nil
}
