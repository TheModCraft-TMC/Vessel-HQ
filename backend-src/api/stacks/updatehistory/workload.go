// Package updatehistory records which image digests Vessel deployed to the
// workloads of Docker stacks, what started each update and how it ended.
package updatehistory

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/swarm"
	mobyclient "github.com/moby/moby/client"
	portainer "github.com/portainer/portainer/api"
	dockerclient "github.com/portainer/portainer/api/docker/client"
	"github.com/portainer/portainer/api/docker/images"
	"go.podman.io/image/v5/docker/reference"
)

// Workload kinds stored in history entries.
const (
	KindComposeService = "compose-service"
	KindSwarmService   = "swarm-service"
	KindContainer      = "container"
	// KindStack marks an entry for a whole stack that had no running workload to attribute it to.
	KindStack = "stack"
)

const (
	composeProjectLabel = "com.docker.compose.project"
	composeServiceLabel = "com.docker.compose.service"
	swarmNamespaceLabel = "com.docker.stack.namespace"
	inspectTimeout      = 15 * time.Second
)

// StackWorkloadKey identifies a stack service independently of its containers,
// which change on every recreate: environment, stack name and service name.
func StackWorkloadKey(environmentID portainer.EndpointID, stackName, service string) string {
	return strconv.Itoa(int(environmentID)) + "/" + stackName + "/" + service
}

// ContainerWorkloadKey identifies a standalone container by environment and name.
func ContainerWorkloadKey(environmentID portainer.EndpointID, containerName string) string {
	return strconv.Itoa(int(environmentID)) + "//" + containerName
}

// Workload is the image state of one stack service at a point in time.
type Workload struct {
	Key  string
	Name string
	Kind string
	// Image is the configured reference without digest
	Image string
	// Digest is the repository digest the workload runs, "" when unknown or when replicas differ
	Digest string
	// Converged is false while a Swarm service still replaces tasks
	Converged bool
	// Failure is set when Swarm paused or rolled back the service update
	Failure string
	// Version is the Swarm service version; it changes with every service update
	// and when Swarm records the progress of one
	Version uint64
	// Spec is the image a Swarm service is set to run, digest included: it
	// identifies a rollout
	Spec string
	// ScaledToZero is a replicated Swarm service set to run no task
	ScaledToZero bool
}

// Inspector reads the current workloads of a stack.
type Inspector interface {
	Workloads(ctx context.Context, endpoint *portainer.Endpoint, stack *portainer.Stack) ([]Workload, error)
}

type dockerAPI interface {
	ContainerList(ctx context.Context, options mobyclient.ContainerListOptions) (mobyclient.ContainerListResult, error)
	ContainerInspect(ctx context.Context, containerID string, options mobyclient.ContainerInspectOptions) (mobyclient.ContainerInspectResult, error)
	ImageInspect(ctx context.Context, imageID string, inspectOpts ...mobyclient.ImageInspectOption) (mobyclient.ImageInspectResult, error)
	ServiceList(ctx context.Context, options mobyclient.ServiceListOptions) (mobyclient.ServiceListResult, error)
	Info(ctx context.Context, options mobyclient.InfoOptions) (mobyclient.SystemInfoResult, error)
	TaskList(ctx context.Context, options mobyclient.TaskListOptions) (mobyclient.TaskListResult, error)
}

// DockerInspector reads stack workloads from the Docker engine of the environment.
type DockerInspector struct {
	factory *dockerclient.ClientFactory
}

// NewDockerInspector returns an inspector, or nil when no client factory is available.
func NewDockerInspector(factory *dockerclient.ClientFactory) Inspector {
	if factory == nil {
		return nil
	}

	return &DockerInspector{factory: factory}
}

// Workloads lists the services of a Compose or Swarm stack with the digests they run.
func (i *DockerInspector) Workloads(ctx context.Context, endpoint *portainer.Endpoint, stack *portainer.Stack) ([]Workload, error) {
	ctx, cancel := context.WithTimeout(ctx, inspectTimeout)
	defer cancel()

	timeout := 10 * time.Second
	cli, err := i.factory.CreateClientWithContext(ctx, endpoint, "", &timeout)
	if err != nil {
		return nil, err
	}
	defer func() { _ = cli.Close() }()

	return readWorkloads(ctx, cli, stack)
}

func readWorkloads(ctx context.Context, cli dockerAPI, stack *portainer.Stack) ([]Workload, error) {
	switch stack.Type {
	case portainer.DockerComposeStack:
		return composeWorkloads(ctx, cli, stack)
	case portainer.DockerSwarmStack:
		return swarmWorkloads(ctx, cli, stack)
	}

	return nil, errors.New("image update history supports Compose and Swarm stacks only")
}

func composeWorkloads(ctx context.Context, cli dockerAPI, stack *portainer.Stack) ([]Workload, error) {
	list, err := cli.ContainerList(ctx, mobyclient.ContainerListOptions{
		All:     true,
		Filters: mobyclient.Filters{}.Add("label", composeProjectLabel+"="+stack.Name),
	})
	if err != nil {
		return nil, err
	}

	byService := map[string][]container.Summary{}
	for _, item := range list.Items {
		service := item.Labels[composeServiceLabel]
		if item.Labels[composeProjectLabel] != stack.Name || service == "" {
			continue
		}
		byService[service] = append(byService[service], item)
	}

	repoDigests := map[string][]string{}
	workloads := make([]Workload, 0, len(byService))
	for service, containers := range byService {
		running := slices.DeleteFunc(slices.Clone(containers), func(c container.Summary) bool {
			return c.State != container.StateRunning
		})
		if len(running) > 0 {
			containers = running
		}

		w := Workload{Key: StackWorkloadKey(stack.EndpointID, stack.Name, service), Name: service, Kind: KindComposeService, Converged: true}
		digests := make([]string, 0, len(containers))
		for _, c := range containers {
			inspect, err := cli.ContainerInspect(ctx, c.ID, mobyclient.ContainerInspectOptions{})
			if err != nil || inspect.Container.Config == nil {
				digests = append(digests, "")
				continue
			}

			ref := inspect.Container.Config.Image
			if w.Image == "" {
				w.Image = DisplayReference(ref)
			}

			imageID := inspect.Container.Image
			if _, ok := repoDigests[imageID]; !ok {
				imageInspect, err := cli.ImageInspect(ctx, imageID)
				if err == nil {
					repoDigests[imageID] = imageInspect.RepoDigests
				}
			}
			digests = append(digests, images.LocalRepoDigest(repoDigests[imageID], ref).String())
		}
		w.Digest = uniform(digests)
		workloads = append(workloads, w)
	}

	sortWorkloads(workloads)

	return workloads, nil
}

func swarmWorkloads(ctx context.Context, cli dockerAPI, stack *portainer.Stack) ([]Workload, error) {
	list, err := cli.ServiceList(ctx, mobyclient.ServiceListOptions{
		Filters: mobyclient.Filters{}.Add("label", swarmNamespaceLabel+"="+stack.Name),
	})
	if err != nil {
		return nil, err
	}

	// Tasks without a pinned digest are resolved through their container, which
	// can only be inspected on the node this client talks to
	var localNodeID string
	if info, err := cli.Info(ctx, mobyclient.InfoOptions{}); err == nil {
		localNodeID = info.Info.Swarm.NodeID
	}

	resolve := func(task swarm.Task) string {
		if localNodeID == "" || task.NodeID != localNodeID || task.Status.ContainerStatus == nil || task.Spec.ContainerSpec == nil {
			return ""
		}

		inspect, err := cli.ContainerInspect(ctx, task.Status.ContainerStatus.ContainerID, mobyclient.ContainerInspectOptions{})
		if err != nil {
			return ""
		}

		imageInspect, err := cli.ImageInspect(ctx, inspect.Container.Image)
		if err != nil {
			return ""
		}

		return images.LocalRepoDigest(imageInspect.RepoDigests, task.Spec.ContainerSpec.Image).String()
	}

	workloads := make([]Workload, 0, len(list.Items))
	for _, service := range list.Items {
		if service.Spec.Labels[swarmNamespaceLabel] != stack.Name {
			continue
		}

		tasks, err := cli.TaskList(ctx, mobyclient.TaskListOptions{
			Filters: mobyclient.Filters{}.Add("service", service.ID).Add("desired-state", string(swarm.TaskStateRunning)),
		})
		if err != nil {
			return nil, err
		}

		w := swarmWorkload(service, tasks.Items, resolve)
		w.Key = StackWorkloadKey(stack.EndpointID, stack.Name, w.Name)
		workloads = append(workloads, w)
	}

	sortWorkloads(workloads)

	return workloads, nil
}

// swarmWorkload reports what the tasks of a service run. It is converged once every
// task that should run does run the current service image and no update is in
// progress. resolve returns the digest of a running task whose image is not pinned
// by digest, or "" when it cannot tell.
func swarmWorkload(service swarm.Service, tasks []swarm.Task, resolve func(swarm.Task) string) Workload {
	var specImage string
	if service.Spec.TaskTemplate.ContainerSpec != nil {
		specImage = service.Spec.TaskTemplate.ContainerSpec.Image
	}

	w := Workload{
		Name: service.Spec.Name, Kind: KindSwarmService, Image: DisplayReference(specImage), Converged: true,
		Version: service.Version.Index, Spec: specImage, ScaledToZero: scaledToZero(service),
	}

	if status := service.UpdateStatus; status != nil {
		switch status.State {
		case swarm.UpdateStateUpdating, swarm.UpdateStateRollbackStarted:
			w.Converged = false
		case swarm.UpdateStatePaused:
			w.Failure = "Swarm paused the service update"
		case swarm.UpdateStateRollbackPaused, swarm.UpdateStateRollbackCompleted:
			w.Failure = "Swarm rolled back the service update"
		}
	}

	digests := make([]string, 0, len(tasks))
	for _, task := range tasks {
		if task.DesiredState != swarm.TaskStateRunning {
			continue
		}

		var taskImage string
		if task.Spec.ContainerSpec != nil {
			taskImage = task.Spec.ContainerSpec.Image
		}

		if task.Status.State != swarm.TaskStateRunning || taskImage != specImage {
			w.Converged = false
		}

		if task.Status.State != swarm.TaskStateRunning {
			continue
		}

		d := referenceDigest(taskImage)
		if d == "" && resolve != nil {
			d = resolve(task)
		}
		digests = append(digests, d)
	}

	// Only a replicated service scaled to zero is settled without tasks; nothing
	// runs, so its digest stays unknown. Any other service is still starting them.
	if len(digests) == 0 && !w.ScaledToZero {
		w.Converged = false
	}

	w.Digest = uniform(digests)

	return w
}

func scaledToZero(service swarm.Service) bool {
	replicated := service.Spec.Mode.Replicated

	return replicated != nil && replicated.Replicas != nil && *replicated.Replicas == 0
}

// DisplayReference returns the familiar reference without digest, e.g. nginx:1.27.
func DisplayReference(ref string) string {
	named, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return ref
	}
	named = reference.TagNameOnly(named)

	if tagged, ok := named.(reference.Tagged); ok {
		return reference.FamiliarName(named) + ":" + tagged.Tag()
	}

	return reference.FamiliarName(named)
}

func referenceDigest(ref string) string {
	named, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return ""
	}

	if canonical, ok := named.(reference.Canonical); ok {
		return canonical.Digest().String()
	}

	return ""
}

// uniform returns the value shared by all values, or "" when any is empty or they differ.
func uniform(values []string) string {
	if len(values) == 0 {
		return ""
	}

	for _, value := range values {
		if value == "" || value != values[0] {
			return ""
		}
	}

	return values[0]
}

func sortWorkloads(workloads []Workload) {
	sort.Slice(workloads, func(a, b int) bool { return workloads[a].Name < workloads[b].Name })
}
