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
)

func UpdatePolicy(labels map[string]string) string {
	if labels["com.centurylinklabs.watchtower.enable"] == "false" || labels["com.getarcaneapp.arcane.update-check"] == "false" || labels["io.vesselhq.updates.enabled"] == "false" {
		return "excluded"
	}
	if labels["com.centurylinklabs.watchtower.monitor-only"] == "true" {
		return "monitor-only"
	}
	return "manual"
}
func ReadImages(ctx context.Context, store dataservices.DataStore, factory *dockerclient.ClientFactory, environmentID, stackID int) (Snapshot, error) {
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
	workloads, err := ReadWorkloadImages(ctx, store, factory, endpoint, stack)
	if workloads != nil {
		result.Images = workloads
	}
	return result, err
}

// ReadWorkloadImages checks the current workloads of an already authorized stack.
func ReadWorkloadImages(ctx context.Context, store dataservices.DataStore, factory *dockerclient.ClientFactory, endpoint *portainer.Endpoint, stack *portainer.Stack) ([]Image, error) {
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
			workloads = append(workloads, Image{WorkloadID: item.ID, Name: name, Kind: "container", Reference: item.Image, Policy: UpdatePolicy(item.Labels), Status: "unknown"})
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
			workloads = append(workloads, Image{WorkloadID: item.ID, Name: item.Spec.Name, Kind: "service", Reference: ref, Policy: UpdatePolicy(item.Spec.Labels), Status: "unknown"})
		}
	}
	if len(workloads) > 100 {
		return nil, errors.New("image checks support at most 100 stack workloads")
	}
	checker := images.NewClientWithRegistry(images.NewRegistryClient(store), factory)
	var wg sync.WaitGroup
	semaphore := make(chan struct{}, 4)
	for i := range workloads {
		if workloads[i].Policy == "excluded" {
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
			var status images.Status
			var err error
			if workloads[i].Kind == "service" {
				status, err = checker.ServiceImageStatus(ctx, workloads[i].WorkloadID, endpoint)
			} else {
				status, err = checker.ContainerImageStatus(ctx, workloads[i].WorkloadID, endpoint, "")
			}
			if err != nil {
				workloads[i].Status = "error"
			} else {
				workloads[i].Status = string(status)
			}
		}(i)
	}
	wg.Wait()
	sort.Slice(workloads, func(i, j int) bool { return workloads[i].WorkloadID < workloads[j].WorkloadID })
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return workloads, nil
}
