package stackutils

import (
	"context"
	"strings"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
)

// ImageOverrides returns the images a deployment runs instead of the stack
// file's, by Compose service name: the stack's digest pins.
func ImageOverrides(stack *portainer.Stack) map[string]string {
	if stack == nil || len(stack.ImagePins) == 0 {
		return nil
	}

	overrides := make(map[string]string, len(stack.ImagePins))
	for service, pin := range stack.ImagePins {
		if pin.Image != "" {
			overrides[service] = pin.Image
		}
	}

	return overrides
}

type selectedServicesKey struct{}

// WithSelectedServices limits the Compose deployments started with ctx to the
// given services, without their dependencies.
func WithSelectedServices(ctx context.Context, services []string) context.Context {
	if len(services) == 0 {
		return ctx
	}

	return context.WithValue(ctx, selectedServicesKey{}, services)
}

// SelectedServices returns the services passed with WithSelectedServices, or nil for all.
func SelectedServices(ctx context.Context) []string {
	services, _ := ctx.Value(selectedServicesKey{}).([]string)

	return services
}

// KeepStoredImagePinsTx copies the stored pins onto a stack read before a long
// operation, so writing it back does not undo pins set or cleared meanwhile.
func KeepStoredImagePinsTx(tx dataservices.DataStoreTx, stack *portainer.Stack) error {
	stored, err := tx.Stack().Read(stack.ID)
	if err != nil {
		return err
	}

	stack.ImagePins = stored.ImagePins

	return nil
}

// SwarmServicePinTx returns the pin of a Swarm service, by its full service name,
// when it belongs to a Swarm stack Vessel manages in the environment.
func SwarmServicePinTx(tx dataservices.DataStoreTx, endpointID portainer.EndpointID, stackName, serviceName string) (portainer.StackImagePin, bool, error) {
	if stackName == "" || !strings.HasPrefix(serviceName, stackName+"_") {
		return portainer.StackImagePin{}, false, nil
	}

	stacks, err := tx.Stack().ReadAll(func(s portainer.Stack) bool {
		return s.EndpointID == endpointID && s.Type == portainer.DockerSwarmStack && s.Name == stackName
	})
	if err != nil || len(stacks) == 0 {
		return portainer.StackImagePin{}, false, err
	}

	pin, ok := stacks[0].ImagePins[strings.TrimPrefix(serviceName, stackName+"_")]

	return pin, ok, nil
}

// PinnedServiceMessage explains why a pinned service cannot be updated directly.
func PinnedServiceMessage(service string, pin portainer.StackImagePin) string {
	return "The service " + service + " is pinned to " + pin.Digest + " by a rollback; unpin it on the stack page first"
}
