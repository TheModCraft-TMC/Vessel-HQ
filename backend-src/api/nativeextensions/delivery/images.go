package delivery

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	moby "github.com/moby/moby/client"
	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	dockerclient "github.com/portainer/portainer/api/docker/client"
	"github.com/portainer/portainer/api/docker/images"
	"github.com/portainer/portainer/api/stacks/updatehistory"
	"github.com/rs/zerolog/log"
)

// PolicyPinned marks a workload a rollback pinned to a digest: image updates skip it.
const PolicyPinned = "pinned"

// pinnedWorkloadKeys returns the workload keys of the stack's pinned services.
func pinnedWorkloadKeys(endpoint *portainer.Endpoint, stack *portainer.Stack) map[string]bool {
	keys := make(map[string]bool, len(stack.ImagePins))
	for service := range stack.ImagePins {
		name := service
		if stack.Type == portainer.DockerSwarmStack {
			name = stack.Name + "_" + service
		}
		keys[updatehistory.StackWorkloadKey(endpoint.ID, stack.Name, name)] = true
	}

	return keys
}

func UpdatePolicy(labels map[string]string) string {
	if labels["com.centurylinklabs.watchtower.enable"] == "false" || labels["com.getarcaneapp.arcane.update-check"] == "false" || labels["io.vesselhq.updates.enabled"] == "false" {
		return "excluded"
	}
	if labels["com.centurylinklabs.watchtower.monitor-only"] == "true" {
		return "monitor-only"
	}
	return "manual"
}
func ReadImages(ctx context.Context, store dataservices.DataStore, factory *dockerclient.ClientFactory, history *updatehistory.Recorder, environmentID, stackID int) (Snapshot, error) {
	result, err := Read(ctx, store, environmentID, stackID)
	if err != nil {
		return result, err
	}
	stack, err := store.Stack().Read(portainer.StackID(stackID))
	if err != nil {
		return result, err
	}
	if stack.EndpointID != portainer.EndpointID(environmentID) {
		return result, errors.New("unsupported stack scope")
	}
	endpoint, err := store.Endpoint().Endpoint(stack.EndpointID)
	if err != nil {
		return result, err
	}
	workloads, err := ReadWorkloadImages(ctx, store, factory, history, endpoint, stack)
	if workloads != nil {
		result.Images = workloads
	}
	return result, err
}

// ReadWorkloadImages checks the current workloads of an already authorized stack
// and records digest changes Vessel did not start in history, if given.
func ReadWorkloadImages(ctx context.Context, store dataservices.DataStore, factory *dockerclient.ClientFactory, history *updatehistory.Recorder, endpoint *portainer.Endpoint, stack *portainer.Stack) ([]Image, error) {
	if factory == nil {
		return nil, errors.New("Docker adapter unavailable")
	}
	var workloads []Image
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	timeout := 10 * time.Second
	client, err := factory.CreateClientWithContext(ctx, endpoint, "", &timeout)
	if err != nil {
		return nil, err
	}
	defer client.Close()
	if stack.Type == portainer.DockerComposeStack {
		list, err := client.ContainerList(ctx, moby.ContainerListOptions{All: true, Filters: moby.Filters{}.Add("label", "com.docker.compose.project="+stack.Name)})
		if err != nil {
			return nil, err
		}
		for _, item := range list.Items {
			if item.Labels["com.docker.compose.project"] != stack.Name {
				continue
			}
			name := item.ID
			if len(item.Names) > 0 {
				name = strings.TrimPrefix(item.Names[0], "/")
			}
			key := updatehistory.ContainerWorkloadKey(endpoint.ID, name)
			if service := item.Labels["com.docker.compose.service"]; service != "" {
				key = updatehistory.StackWorkloadKey(endpoint.ID, stack.Name, service)
			}
			workloads = append(workloads, Image{WorkloadID: item.ID, WorkloadKey: key, Name: name, Kind: "container", Reference: item.Image, Policy: UpdatePolicy(item.Labels), Status: "unknown"})
		}
	} else {
		list, err := client.ServiceList(ctx, moby.ServiceListOptions{Filters: moby.Filters{}.Add("label", "com.docker.stack.namespace="+stack.Name)})
		if err != nil {
			return nil, err
		}
		for _, item := range list.Items {
			if item.Spec.Labels["com.docker.stack.namespace"] != stack.Name {
				continue
			}
			ref := ""
			if item.Spec.TaskTemplate.ContainerSpec != nil {
				ref = item.Spec.TaskTemplate.ContainerSpec.Image
			}
			workloads = append(workloads, Image{WorkloadID: item.ID, WorkloadKey: updatehistory.StackWorkloadKey(endpoint.ID, stack.Name, item.Spec.Name), Name: item.Spec.Name, Kind: "service", Reference: ref, Policy: UpdatePolicy(item.Spec.Labels), Status: "unknown"})
		}
	}
	if len(workloads) > 100 {
		return nil, errors.New("image checks support at most 100 stack workloads")
	}
	pinned := pinnedWorkloadKeys(endpoint, stack)
	checkedAt := time.Now()
	checker := images.NewClientWithRegistry(images.NewRegistryClient(store), factory)
	var wg sync.WaitGroup
	semaphore := make(chan struct{}, 4)
	for i := range workloads {
		if pinned[workloads[i].WorkloadKey] {
			// A rollback keeps it on its digest until it is unpinned
			workloads[i].Policy = PolicyPinned
		}
		if workloads[i].Policy == "excluded" || workloads[i].Policy == PolicyPinned {
			workloads[i].Status = "skipped"
			continue
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			select {
			case semaphore <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-semaphore }()
			var check images.ImageCheck
			var err error
			if workloads[i].Kind == "service" {
				check, err = checker.ServiceImageCheck(ctx, workloads[i].WorkloadID, endpoint)
			} else {
				check, err = checker.ContainerImageCheck(ctx, workloads[i].WorkloadID, endpoint, "")
			}
			workloads[i].RunningDigest = check.LocalDigest.String()
			workloads[i].RegistryDigest = check.RemoteDigest.String()
			if err != nil {
				workloads[i].Status = "error"
			} else {
				workloads[i].Status = string(check.Status)
			}
		}(i)
	}
	wg.Wait()
	sort.Slice(workloads, func(i, j int) bool { return workloads[i].WorkloadID < workloads[j].WorkloadID })
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Record digest changes Vessel did not start; a failure must not fail the check.
	// Swarm services are read from the cluster-wide task list: this check only
	// sees the containers of the node it talks to.
	var observeErr error
	if stack.Type == portainer.DockerSwarmStack {
		_, observeErr = history.ObserveRunning(ctx, endpoint, stack)
	} else {
		_, observeErr = history.Observe(stack, observations(endpoint, stack, workloads), checkedAt)
	}
	if err := observeErr; err != nil {
		log.Debug().Err(err).Int("stack_id", int(stack.ID)).Msg("unable to record observed image changes")
	}
	return workloads, nil
}

// observations turns the checked containers of a Compose stack into one entry
// per service: replicas only count when they agree on the digest they run.
func observations(endpoint *portainer.Endpoint, stack *portainer.Stack, workloads []Image) []updatehistory.Workload {
	prefix := updatehistory.StackWorkloadKey(endpoint.ID, stack.Name, "")
	kind := updatehistory.KindComposeService

	byKey := map[string]*updatehistory.Workload{}
	var order []string
	for _, image := range workloads {
		if !strings.HasPrefix(image.WorkloadKey, prefix) {
			continue
		}

		w, ok := byKey[image.WorkloadKey]
		if !ok {
			w = &updatehistory.Workload{Key: image.WorkloadKey, Name: strings.TrimPrefix(image.WorkloadKey, prefix), Kind: kind, Image: updatehistory.DisplayReference(image.Reference), Digest: image.RunningDigest, Converged: true}
			byKey[image.WorkloadKey] = w
			order = append(order, image.WorkloadKey)
		}

		if image.RunningDigest != w.Digest {
			w.Digest = ""
		}
		if image.Status == string(images.Preparing) {
			w.Converged = false
		}
	}

	result := make([]updatehistory.Workload, 0, len(order))
	for _, key := range order {
		result = append(result, *byKey[key])
	}

	return result
}
