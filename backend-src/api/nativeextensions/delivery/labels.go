package delivery

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	moby "github.com/moby/moby/client"
	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	dockerclient "github.com/portainer/portainer/api/docker/client"
	"github.com/portainer/portainer/api/nativeextensions/composepolicy"
)

const (
	maxLabelWorkloads = 100
	maxLabelsPerItem  = 64
)

// WorkloadLabels is one stack workload with only its approved labels.
type WorkloadLabels struct {
	Name    string `json:"name"`
	Service string `json:"service"`
	Kind    string `json:"kind"`
	// State is the container state (running, exited, ...) or "service" for Swarm.
	State  string            `json:"state"`
	Labels map[string]string `json:"labels"`
}

// LabelSnapshot is the projection of stacks.labels.read.
type LabelSnapshot struct {
	EnvironmentID int              `json:"environmentId"`
	StackID       int              `json:"stackId"`
	Workloads     []WorkloadLabels `json:"workloads"`
}

// FilterLabels keeps the labels in approved, non-reserved namespaces. Image
// labels are included, because Docker merges them into container labels.
func FilterLabels(labels map[string]string, prefixes []string) map[string]string {
	result := map[string]string{}
	keys := make([]string, 0, len(labels))
	for key := range labels {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if len(result) >= maxLabelsPerItem {
			break
		}
		if composepolicy.LabelAllowed(key, prefixes) {
			value := labels[key]
			if len(value) > composepolicy.MaxLabelValue {
				value = value[:composepolicy.MaxLabelValue]
			}
			result[key] = value
		}
	}
	return result
}

// ReadLabels lists an already authorized stack's workloads with approved labels only.
func ReadLabels(ctx context.Context, store dataservices.DataStore, factory *dockerclient.ClientFactory, environmentID, stackID int, prefixes []string) (LabelSnapshot, error) {
	result := LabelSnapshot{EnvironmentID: environmentID, StackID: stackID, Workloads: []WorkloadLabels{}}
	if factory == nil {
		return result, errors.New("Docker adapter unavailable")
	}
	stack, err := store.Stack().Read(portainer.StackID(stackID))
	if err != nil {
		return result, err
	}
	if int(stack.EndpointID) != environmentID || (stack.Type != portainer.DockerComposeStack && stack.Type != portainer.DockerSwarmStack) {
		return result, errors.New("unsupported stack scope")
	}
	endpoint, err := store.Endpoint().Endpoint(stack.EndpointID)
	if err != nil {
		return result, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	timeout := 10 * time.Second
	client, err := factory.CreateClientWithContext(ctx, endpoint, "", &timeout)
	if err != nil {
		return result, err
	}
	defer client.Close()
	if stack.Type == portainer.DockerComposeStack {
		list, err := client.ContainerList(ctx, moby.ContainerListOptions{All: true, Filters: moby.Filters{}.Add("label", "com.docker.compose.project="+stack.Name)})
		if err != nil {
			return result, err
		}
		for _, item := range list.Items {
			if item.Labels["com.docker.compose.project"] != stack.Name {
				continue
			}
			name := item.ID
			if len(item.Names) > 0 {
				name = strings.TrimPrefix(item.Names[0], "/")
			}
			result.Workloads = append(result.Workloads, WorkloadLabels{Name: name, Service: item.Labels["com.docker.compose.service"], Kind: "container", State: string(item.State), Labels: FilterLabels(item.Labels, prefixes)})
		}
	} else {
		list, err := client.ServiceList(ctx, moby.ServiceListOptions{Filters: moby.Filters{}.Add("label", "com.docker.stack.namespace="+stack.Name)})
		if err != nil {
			return result, err
		}
		for _, item := range list.Items {
			if item.Spec.Labels["com.docker.stack.namespace"] != stack.Name {
				continue
			}
			result.Workloads = append(result.Workloads, WorkloadLabels{Name: item.Spec.Name, Service: strings.TrimPrefix(item.Spec.Name, stack.Name+"_"), Kind: "service", State: "service", Labels: FilterLabels(item.Spec.Labels, prefixes)})
		}
	}
	if len(result.Workloads) > maxLabelWorkloads {
		return LabelSnapshot{EnvironmentID: environmentID, StackID: stackID, Workloads: []WorkloadLabels{}}, errors.New("label reads support at most 100 stack workloads")
	}
	sort.Slice(result.Workloads, func(i, j int) bool { return result.Workloads[i].Name < result.Workloads[j].Name })
	return result, nil
}
