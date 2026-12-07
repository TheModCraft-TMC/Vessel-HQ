package updatehistory

import (
	"context"
	"encoding/base64"
	"errors"
	"sync"
	"testing"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/datastore"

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

type fakeDeployment struct{ err error }

func (f fakeDeployment) Deploy(context.Context) error   { return f.err }
func (f fakeDeployment) Undeploy(context.Context) error { return nil }
func (f fakeDeployment) GetResponse() string            { return "" }

const (
	digestA = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	digestB = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

var (
	testEndpoint = &portainer.Endpoint{ID: 1}
	composeStack = &portainer.Stack{ID: 7, Name: "web", EndpointID: 1, Type: portainer.DockerComposeStack}
	swarmStack   = &portainer.Stack{ID: 8, Name: "edge", EndpointID: 1, Type: portainer.DockerSwarmStack}
	admin        = Actor{UserID: 1, Name: "admin"}
)

func composeWorkload(name, digest string) Workload {
	return Workload{Key: StackWorkloadKey(1, "web", name), Name: name, Kind: KindComposeService, Image: "nginx:latest", Digest: digest, Converged: true}
}

func swarmService(name, digest string, converged bool) Workload {
	return Workload{Key: StackWorkloadKey(1, "edge", name), Name: name, Kind: KindSwarmService, Image: "nginx:latest", Digest: digest, Converged: converged}
}

func newTestRecorder(t *testing.T, inspector Inspector) (*Recorder, dataservices.DataStore) {
	t.Helper()

	_, store := datastore.MustNewTestStore(t, false, false)
	recorder := NewRecorder(store, inspector)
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
	}), testEndpoint, composeStack, portainer.ImageUpdateTriggerManual, admin, true)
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

type deployFunc func() error

func (f deployFunc) Deploy(context.Context) error   { return f() }
func (f deployFunc) Undeploy(context.Context) error { return nil }
func (f deployFunc) GetResponse() string            { return "" }

func TestRepullWithoutNewImageIsKept(t *testing.T) {
	t.Parallel()

	inspector := &sequenceInspector{results: [][]Workload{{composeWorkload("nginx", digestA)}}}
	recorder, store := newTestRecorder(t, inspector)

	run := recorder.Begin(t.Context(), testEndpoint, composeStack, portainer.ImageUpdateTriggerSchedule, admin, true)
	run.Finish(t.Context(), nil)

	entries := history(t, store, composeStack.ID)
	require.Len(t, entries, 1)
	require.Equal(t, portainer.ImageUpdateTriggerSchedule, entries[0].Trigger)
	require.Equal(t, digestA, entries[0].PreviousDigest)
	require.Equal(t, digestA, entries[0].DeployedDigest)
	require.Equal(t, portainer.ImageUpdateOutcomeSuccess, entries[0].Outcome)
}

func TestRedeployWithoutImageChangeIsNotAnImageUpdate(t *testing.T) {
	t.Parallel()

	inspector := &sequenceInspector{results: [][]Workload{{composeWorkload("nginx", digestA)}}}
	recorder, store := newTestRecorder(t, inspector)

	run := recorder.Begin(t.Context(), testEndpoint, composeStack, portainer.ImageUpdateTriggerManual, admin, false)
	run.Finish(t.Context(), nil)

	require.Empty(t, history(t, store, composeStack.ID))
	require.Empty(t, activity(t, store))
}

func TestFailedDeployIsRecordedAsFailed(t *testing.T) {
	t.Parallel()

	inspector := &sequenceInspector{results: [][]Workload{{composeWorkload("nginx", digestA)}}}
	recorder, store := newTestRecorder(t, inspector)

	deployErr := errors.New("registry password=hunter2 rejected")
	deployment := recorder.Deployment(fakeDeployment{err: deployErr}, testEndpoint, composeStack, portainer.ImageUpdateTriggerManual, admin, false)
	require.ErrorIs(t, deployment.Deploy(t.Context()), deployErr)

	entries := history(t, store, composeStack.ID)
	require.Len(t, entries, 1)
	require.Equal(t, portainer.ImageUpdateOutcomeFailed, entries[0].Outcome)
	require.Equal(t, digestA, entries[0].DeployedDigest, "the digest still running after the failure")
	require.NotContains(t, entries[0].Message, "hunter2")

	logs := activity(t, store)
	require.Len(t, logs, 1)
	require.Equal(t, "image.update.failed", logs[0].Action)
	require.NotContains(t, logs[0].Payload, base64.StdEncoding.EncodeToString([]byte("hunter2")))
}

func TestFailedDeployWithoutWorkloadsRecordsTheStack(t *testing.T) {
	t.Parallel()

	recorder, store := newTestRecorder(t, nil)

	run := recorder.Begin(t.Context(), testEndpoint, composeStack, portainer.ImageUpdateTriggerWebhook, System, true)
	run.Finish(t.Context(), errors.New("boom"))

	entries := history(t, store, composeStack.ID)
	require.Len(t, entries, 1)
	require.Equal(t, KindStack, entries[0].WorkloadKind)
	require.Equal(t, portainer.ImageUpdateOutcomeFailed, entries[0].Outcome)
	require.Equal(t, SystemActor, entries[0].Actor)
}

func TestAddedAndRemovedServices(t *testing.T) {
	t.Parallel()

	inspector := &sequenceInspector{results: [][]Workload{
		{composeWorkload("old", digestA)},
		{composeWorkload("new", digestB)},
	}}
	recorder, store := newTestRecorder(t, inspector)

	run := recorder.Begin(t.Context(), testEndpoint, composeStack, portainer.ImageUpdateTriggerManual, admin, true)
	run.Finish(t.Context(), nil)

	entries := history(t, store, composeStack.ID)
	require.Len(t, entries, 1, "a removed service is not an image update")
	require.Equal(t, "new", entries[0].Workload)
	require.Empty(t, entries[0].PreviousDigest)
	require.Equal(t, digestB, entries[0].DeployedDigest)
}

func TestSwarmStaysPendingUntilTasksConverge(t *testing.T) {
	t.Parallel()

	inspector := &sequenceInspector{results: [][]Workload{
		{swarmService("api", digestA, true)},
		{swarmService("api", digestA, false)},
		{swarmService("api", digestA, false)},
		{swarmService("api", digestB, true)},
	}}
	recorder, store := newTestRecorder(t, inspector)

	run := recorder.Begin(t.Context(), testEndpoint, swarmStack, portainer.ImageUpdateTriggerManual, admin, true)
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

func TestSwarmRollbackIsRecordedAsFailed(t *testing.T) {
	t.Parallel()

	rolledBack := swarmService("api", digestA, true)
	rolledBack.Failure = "Swarm rolled back the service update"
	inspector := &sequenceInspector{results: [][]Workload{{swarmService("api", digestA, true)}, {rolledBack}}}
	recorder, store := newTestRecorder(t, inspector)

	run := recorder.Begin(t.Context(), testEndpoint, swarmStack, portainer.ImageUpdateTriggerGitOps, System, true)
	run.Finish(t.Context(), nil)
	recorder.Wait()

	entries := history(t, store, swarmStack.ID)
	require.Len(t, entries, 1)
	require.Equal(t, portainer.ImageUpdateOutcomeFailed, entries[0].Outcome)
	require.Equal(t, rolledBack.Failure, entries[0].Message)
}

func TestSwarmThatNeverConvergesStaysPending(t *testing.T) {
	t.Parallel()

	inspector := &sequenceInspector{results: [][]Workload{{swarmService("api", digestA, true)}, {swarmService("api", "", false)}}}
	recorder, store := newTestRecorder(t, inspector)
	recorder.convergeTimeout = 20 * time.Millisecond

	run := recorder.Begin(t.Context(), testEndpoint, swarmStack, portainer.ImageUpdateTriggerManual, admin, true)
	run.Finish(t.Context(), nil)
	recorder.Wait()

	entries := history(t, store, swarmStack.ID)
	require.Len(t, entries, 1)
	require.Equal(t, portainer.ImageUpdateOutcomePending, entries[0].Outcome)
	require.Equal(t, notConvergedMessage, entries[0].Message)

	logs := activity(t, store)
	require.Len(t, logs, 1)
	require.Equal(t, "image.update.pending", logs[0].Action)
}

func TestNonDockerStacksAreNotRecorded(t *testing.T) {
	t.Parallel()

	recorder, store := newTestRecorder(t, nil)
	kube := &portainer.Stack{ID: 9, Name: "kube", EndpointID: 1, Type: portainer.KubernetesStack}

	run := recorder.Begin(t.Context(), testEndpoint, kube, portainer.ImageUpdateTriggerManual, admin, true)
	require.Nil(t, run)
	run.Finish(t.Context(), nil)

	inner := fakeDeployment{}
	require.Equal(t, Deployment(inner), recorder.Deployment(inner, testEndpoint, kube, portainer.ImageUpdateTriggerManual, admin, true))
	require.Empty(t, history(t, store, kube.ID))
}

func TestNilRecorderRecordsNothing(t *testing.T) {
	t.Parallel()

	var recorder *Recorder
	run := recorder.Begin(t.Context(), testEndpoint, composeStack, portainer.ImageUpdateTriggerManual, admin, true)
	require.Nil(t, run)
	run.Finish(t.Context(), nil)

	inner := fakeDeployment{}
	require.Equal(t, Deployment(inner), recorder.Deployment(inner, testEndpoint, composeStack, portainer.ImageUpdateTriggerManual, admin, true))
}
