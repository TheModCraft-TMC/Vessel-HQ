package stackutils

import (
	"context"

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
