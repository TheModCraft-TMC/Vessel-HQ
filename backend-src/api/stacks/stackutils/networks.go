package stackutils

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/docker/consts"
	"github.com/portainer/portainer/pkg/authorization"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

const networkModeDefault = "default"

var ErrNetworkAccessForbidden = errors.New("forbidden to join this network")

// builtInNetworkNames are the networks the Docker engine creates itself.
var builtInNetworkNames = []string{"bridge", "host", "none"}

// swarmIngressNetworkName is the default swarm routing-mesh network. Outside swarm
// mode any user can create a local network with this name, so it is only a system
// network when the engine reports it as the ingress network.
const swarmIngressNetworkName = "ingress"

// windowsNATNetworkName is the default network of Windows engines. On Linux any
// user can create a network with this name, so it is only a system network when
// it uses the Windows nat driver.
const windowsNATNetworkName = "nat"

// IsSystemNetwork reports whether a network was created by the Docker engine.
func IsSystemNetwork(name, driver string, ingress bool) bool {
	switch name {
	case windowsNATNetworkName:
		return driver == windowsNATNetworkName
	case swarmIngressNetworkName:
		return ingress
	}

	return slices.Contains(builtInNetworkNames, name)
}

type NetworkAccess struct {
	EndpointID       portainer.EndpointID
	UserID           portainer.UserID
	UserTeamIDs      []portainer.TeamID
	ResourceControls []portainer.ResourceControl
	Unrestricted     bool
}

func LoadNetworkAccess(teamMemberships dataservices.TeamMembershipService, resourceControls dataservices.ResourceControlService, endpointID portainer.EndpointID, userID portainer.UserID) (*NetworkAccess, error) {
	memberships, err := teamMemberships.TeamMembershipsByUserID(userID)
	if err != nil {
		return nil, err
	}

	controls, err := resourceControls.ReadAll()
	if err != nil {
		return nil, err
	}

	return &NetworkAccess{
		EndpointID:       endpointID,
		UserID:           userID,
		UserTeamIDs:      authorization.TeamIDs(memberships),
		ResourceControls: controls,
	}, nil
}

func needsNetworkAuthorization(name string) bool {
	return name != "" &&
		name != networkModeDefault &&
		!strings.HasPrefix(name, "container:") &&
		!strings.HasPrefix(name, "service:") &&
		!slices.Contains(builtInNetworkNames, name)
}

func ReferencedNetworkNames(candidates []string) []string {
	var names []string

	for _, name := range candidates {
		if needsNetworkAuthorization(name) && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}

	return names
}

func (access *NetworkAccess) AuthorizeNetworks(ctx context.Context, dockerClient *client.Client, networkNames []string, allowMissing bool) error {
	for _, name := range networkNames {
		inspect, err := dockerClient.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
		if allowMissing && cerrdefs.IsNotFound(err) {
			continue
		}

		if err != nil {
			return fmt.Errorf("network %q: %w", name, err)
		}

		if !access.canAccess(inspect.Network) {
			return fmt.Errorf("network %q: %w", name, ErrNetworkAccessForbidden)
		}
	}

	return nil
}

func (access *NetworkAccess) canAccess(inspect network.Inspect) bool {
	if access.Unrestricted {
		return true
	}

	resourceControl := authorization.GetResourceControlByResourceIDAndType(inspect.ID, portainer.NetworkResourceControl, access.ResourceControls)
	if stackName := cmp.Or(inspect.Labels[consts.SwarmStackNameLabel], inspect.Labels[consts.ComposeStackNameLabel]); resourceControl == nil && stackName != "" {
		resourceControl = authorization.GetResourceControlByResourceIDAndType(ResourceControlID(access.EndpointID, stackName), portainer.StackResourceControl, access.ResourceControls)
	}

	if resourceControl == nil && IsSystemNetwork(inspect.Name, inspect.Driver, inspect.Ingress) {
		return true
	}

	return authorization.UserCanAccessResource(access.UserID, access.UserTeamIDs, resourceControl)
}
