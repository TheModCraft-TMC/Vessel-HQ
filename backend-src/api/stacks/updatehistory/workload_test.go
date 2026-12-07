package updatehistory

import (
	"context"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/api/types/swarm"
	mobyclient "github.com/moby/moby/client"
	portainer "github.com/portainer/portainer/api"

	"github.com/stretchr/testify/require"
)

func TestWorkloadKeys(t *testing.T) {
	t.Parallel()

	require.Equal(t, "3/web/nginx", StackWorkloadKey(3, "web", "nginx"))
	require.Equal(t, "3//proxy", ContainerWorkloadKey(3, "proxy"))
}

type fakeDocker struct {
	containers []container.Summary
	inspects   map[string]container.InspectResponse
	images     map[string]image.InspectResponse
	services   []swarm.Service
	tasks      []swarm.Task
	nodeID     string
}

func (f fakeDocker) ContainerList(context.Context, mobyclient.ContainerListOptions) (mobyclient.ContainerListResult, error) {
	return mobyclient.ContainerListResult{Items: f.containers}, nil
}

func (f fakeDocker) ContainerInspect(_ context.Context, id string, _ mobyclient.ContainerInspectOptions) (mobyclient.ContainerInspectResult, error) {
	return mobyclient.ContainerInspectResult{Container: f.inspects[id]}, nil
}

func (f fakeDocker) ImageInspect(_ context.Context, id string, _ ...mobyclient.ImageInspectOption) (mobyclient.ImageInspectResult, error) {
	return mobyclient.ImageInspectResult{InspectResponse: f.images[id]}, nil
}

func (f fakeDocker) ServiceList(context.Context, mobyclient.ServiceListOptions) (mobyclient.ServiceListResult, error) {
	return mobyclient.ServiceListResult{Items: f.services}, nil
}

func (f fakeDocker) TaskList(context.Context, mobyclient.TaskListOptions) (mobyclient.TaskListResult, error) {
	return mobyclient.TaskListResult{Items: f.tasks}, nil
}

func (f fakeDocker) Info(context.Context, mobyclient.InfoOptions) (mobyclient.SystemInfoResult, error) {
	var result mobyclient.SystemInfoResult
	result.Info.Swarm.NodeID = f.nodeID

	return result, nil
}

func composeContainer(id, service string, state container.ContainerState) container.Summary {
	return container.Summary{ID: id, State: state, Labels: map[string]string{composeProjectLabel: "web", composeServiceLabel: service}}
}

func TestComposeWorkloadsUseTheRunningRepoDigestPerService(t *testing.T) {
	t.Parallel()

	docker := fakeDocker{
		containers: []container.Summary{
			composeContainer("a1", "app", container.StateRunning),
			composeContainer("a2", "app", container.StateRunning),
			composeContainer("old", "app", container.StateExited),
			composeContainer("d1", "db", container.StateRunning),
			{ID: "other", Labels: map[string]string{composeProjectLabel: "other", composeServiceLabel: "app"}},
		},
		inspects: map[string]container.InspectResponse{
			"a1":  {Image: "sha256:img1", Config: &container.Config{Image: "ghcr.io/acme/app:2"}},
			"a2":  {Image: "sha256:img1", Config: &container.Config{Image: "ghcr.io/acme/app:2"}},
			"old": {Image: "sha256:img0", Config: &container.Config{Image: "ghcr.io/acme/app:1"}},
			"d1":  {Image: "sha256:img2", Config: &container.Config{Image: "postgres"}},
		},
		images: map[string]image.InspectResponse{
			// The same image also exists in a mirror repository
			"sha256:img1": {RepoDigests: []string{"mirror.local/app@" + digestA, "ghcr.io/acme/app@" + digestB}},
			"sha256:img2": {RepoDigests: []string{"postgres@" + digestA}},
		},
	}

	workloads, err := readWorkloads(t.Context(), docker, composeStack)
	require.NoError(t, err)
	require.Equal(t, []Workload{
		{Key: "1/web/app", Name: "app", Kind: KindComposeService, Image: "ghcr.io/acme/app:2", Digest: digestB, Converged: true},
		{Key: "1/web/db", Name: "db", Kind: KindComposeService, Image: "postgres:latest", Digest: digestA, Converged: true},
	}, workloads)
}

func TestComposeWorkloadWithDifferentReplicaDigestsHasNoDigest(t *testing.T) {
	t.Parallel()

	docker := fakeDocker{
		containers: []container.Summary{composeContainer("a1", "app", container.StateRunning), composeContainer("a2", "app", container.StateRunning)},
		inspects: map[string]container.InspectResponse{
			"a1": {Image: "sha256:img1", Config: &container.Config{Image: "nginx"}},
			"a2": {Image: "sha256:img2", Config: &container.Config{Image: "nginx"}},
		},
		images: map[string]image.InspectResponse{
			"sha256:img1": {RepoDigests: []string{"nginx@" + digestA}},
			"sha256:img2": {RepoDigests: []string{"nginx@" + digestB}},
		},
	}

	workloads, err := readWorkloads(t.Context(), docker, composeStack)
	require.NoError(t, err)
	require.Len(t, workloads, 1)
	require.Empty(t, workloads[0].Digest)
}

func TestReadWorkloadsRejectsOtherStackTypes(t *testing.T) {
	t.Parallel()

	_, err := readWorkloads(t.Context(), fakeDocker{}, &portainer.Stack{Type: portainer.KubernetesStack})
	require.Error(t, err)
}

func swarmTestService(image string, update *swarm.UpdateStatus) swarm.Service {
	replicas := uint64(2)

	return swarm.Service{
		ID:   "svc",
		Meta: swarm.Meta{Version: swarm.Version{Index: 7}},
		Spec: swarm.ServiceSpec{
			Annotations:  swarm.Annotations{Name: "edge_api", Labels: map[string]string{swarmNamespaceLabel: "edge"}},
			TaskTemplate: swarm.TaskSpec{ContainerSpec: &swarm.ContainerSpec{Image: image}},
			Mode:         swarm.ServiceMode{Replicated: &swarm.ReplicatedService{Replicas: &replicas}},
		},
		UpdateStatus: update,
	}
}

func swarmTask(image string, state swarm.TaskState) swarm.Task {
	return swarm.Task{
		DesiredState: swarm.TaskStateRunning,
		Spec:         swarm.TaskSpec{ContainerSpec: &swarm.ContainerSpec{Image: image}},
		Status:       swarm.TaskStatus{State: state},
	}
}

func TestSwarmWorkloadConvergence(t *testing.T) {
	t.Parallel()

	oldImage := "nginx:1.27@" + digestA
	newImage := "nginx:1.27@" + digestB

	converged := swarmWorkload(swarmTestService(newImage, &swarm.UpdateStatus{State: swarm.UpdateStateCompleted}), []swarm.Task{
		swarmTask(newImage, swarm.TaskStateRunning),
		swarmTask(newImage, swarm.TaskStateRunning),
	}, nil)
	require.True(t, converged.Converged)
	require.Empty(t, converged.Failure)
	require.Equal(t, digestB, converged.Digest)
	require.Equal(t, "nginx:1.27", converged.Image)
	require.Equal(t, "edge_api", converged.Name)
	require.Equal(t, uint64(7), converged.Version)

	replacing := swarmWorkload(swarmTestService(newImage, nil), []swarm.Task{
		swarmTask(oldImage, swarm.TaskStateRunning),
		swarmTask(newImage, swarm.TaskStatePreparing),
	}, nil)
	require.False(t, replacing.Converged)
	require.Equal(t, digestA, replacing.Digest, "only running tasks count")

	updating := swarmWorkload(swarmTestService(newImage, &swarm.UpdateStatus{State: swarm.UpdateStateUpdating}), []swarm.Task{swarmTask(newImage, swarm.TaskStateRunning)}, nil)
	require.False(t, updating.Converged)

	rolledBack := swarmWorkload(swarmTestService(oldImage, &swarm.UpdateStatus{State: swarm.UpdateStateRollbackCompleted}), []swarm.Task{swarmTask(oldImage, swarm.TaskStateRunning)}, nil)
	require.NotEmpty(t, rolledBack.Failure)
	require.Equal(t, digestA, rolledBack.Digest)

	paused := swarmWorkload(swarmTestService(newImage, &swarm.UpdateStatus{State: swarm.UpdateStatePaused}), nil, nil)
	require.NotEmpty(t, paused.Failure)

	// Replicas wanted but no task yet: still starting, nothing known
	starting := swarmWorkload(swarmTestService(newImage, nil), nil, nil)
	require.False(t, starting.Converged)
	require.Empty(t, starting.Digest)

	global := swarmTestService(newImage, nil)
	global.Spec.Mode = swarm.ServiceMode{Global: &swarm.GlobalService{}}
	require.False(t, swarmWorkload(global, nil, nil).Converged)

	zero := swarmTestService(newImage, nil)
	none := uint64(0)
	zero.Spec.Mode.Replicated.Replicas = &none
	scaledToZero := swarmWorkload(zero, nil, nil)
	require.True(t, scaledToZero.Converged)
	require.Empty(t, scaledToZero.Digest, "nothing runs, so no digest is known")

	unpinned := swarmWorkload(swarmTestService("nginx:1.27", nil), []swarm.Task{swarmTask("nginx:1.27", swarm.TaskStateRunning)}, nil)
	require.True(t, unpinned.Converged)
	require.Empty(t, unpinned.Digest, "tasks without a resolvable digest")

	resolved := swarmWorkload(swarmTestService("nginx:1.27", nil), []swarm.Task{swarmTask("nginx:1.27", swarm.TaskStateRunning)}, func(swarm.Task) string { return digestA })
	require.Equal(t, digestA, resolved.Digest)
}

func TestSwarmWorkloadsResolveUnpinnedTasksOnTheLocalNode(t *testing.T) {
	t.Parallel()

	local := swarmTask("nginx:1.27", swarm.TaskStateRunning)
	local.NodeID = "manager"
	local.Status.ContainerStatus = &swarm.ContainerStatus{ContainerID: "c1"}

	docker := fakeDocker{
		services: []swarm.Service{swarmTestService("nginx:1.27", nil)},
		tasks:    []swarm.Task{local},
		nodeID:   "manager",
		inspects: map[string]container.InspectResponse{"c1": {Image: "sha256:img"}},
		images:   map[string]image.InspectResponse{"sha256:img": {RepoDigests: []string{"nginx@" + digestA}}},
	}

	workloads, err := readWorkloads(t.Context(), docker, swarmStack)
	require.NoError(t, err)
	require.Len(t, workloads, 1)
	require.Equal(t, StackWorkloadKey(1, "edge", "edge_api"), workloads[0].Key)
	require.Equal(t, digestA, workloads[0].Digest)

	// A task on another node cannot be inspected here
	remote := local
	remote.NodeID = "worker"
	docker.tasks = []swarm.Task{remote}
	workloads, err = readWorkloads(t.Context(), docker, swarmStack)
	require.NoError(t, err)
	require.Empty(t, workloads[0].Digest)
}
