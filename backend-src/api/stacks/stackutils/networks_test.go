package stackutils

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/docker/consts"
	"github.com/portainer/portainer/pkg/authorization"

	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
	"github.com/segmentio/encoding/json"
	"github.com/stretchr/testify/require"
)

func newNetworkInspectClient(t *testing.T, networks ...network.Inspect) *client.Client {
	t.Helper()

	byReference := make(map[string]network.Inspect, len(networks)*2)
	for _, n := range networks {
		byReference[n.ID] = n
		byReference[n.Name] = n
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead && r.URL.Path == "/_ping" {
			w.Header().Add("Api-Version", "1.51")
			_, _ = w.Write([]byte{})

			return
		}

		if n, ok := byReference[strings.TrimPrefix(r.URL.Path, "/v1.51/networks/")]; ok {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(n)

			return
		}

		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	cli, err := client.New(client.WithHost(srv.URL), client.WithHTTPClient(http.DefaultClient), client.WithAPIVersion("1.51"))
	require.NoError(t, err)

	return cli
}

var unrestrictedNetworks = &NetworkAccess{Unrestricted: true}

const (
	networkTestEndpointID = portainer.EndpointID(1)
	networkTestUserID     = portainer.UserID(2)
	networkTestOtherID    = portainer.UserID(3)
	networkTestTeamID     = portainer.TeamID(7)
)

func newNetworkTestFixtures(t *testing.T) (*client.Client, *NetworkAccess) {
	t.Helper()

	dockerClient := newNetworkInspectClient(t,
		network.Inspect{Network: network.Network{ID: "bridgeid", Name: "bridge"}},
		network.Inspect{Network: network.Network{ID: "ownnetid", Name: "ownnet"}},
		network.Inspect{Network: network.Network{ID: "othernetid", Name: "othernet"}},
		network.Inspect{Network: network.Network{ID: "orphannetid", Name: "orphannet"}},
		network.Inspect{Network: network.Network{ID: "teamnetid", Name: "teamnet"}},
		network.Inspect{Network: network.Network{ID: "publicnetid", Name: "publicnet"}},
		network.Inspect{Network: network.Network{ID: "ownstacknetid", Name: "ownstack_backend", Labels: map[string]string{consts.ComposeStackNameLabel: "ownstack"}}},
		network.Inspect{Network: network.Network{ID: "otherstacknetid", Name: "otherstack_backend", Labels: map[string]string{consts.SwarmStackNameLabel: "otherstack"}}},
		network.Inspect{Network: network.Network{ID: "mystacktakenid", Name: "mystack_taken"}},
		network.Inspect{Network: network.Network{ID: "mystackownid", Name: "mystack_own", Labels: map[string]string{consts.ComposeStackNameLabel: "mystack"}}},
	)

	access := &NetworkAccess{
		EndpointID:  networkTestEndpointID,
		UserID:      networkTestUserID,
		UserTeamIDs: []portainer.TeamID{networkTestTeamID},
		ResourceControls: []portainer.ResourceControl{
			*authorization.NewPrivateResourceControl("ownnetid", portainer.NetworkResourceControl, networkTestUserID),
			*authorization.NewPrivateResourceControl("othernetid", portainer.NetworkResourceControl, networkTestOtherID),
			*authorization.NewRestrictedResourceControl("teamnetid", portainer.NetworkResourceControl, nil, []portainer.TeamID{networkTestTeamID}),
			*authorization.NewPublicResourceControl("publicnetid", portainer.NetworkResourceControl),
			*authorization.NewPrivateResourceControl(ResourceControlID(networkTestEndpointID, "ownstack"), portainer.StackResourceControl, networkTestUserID),
			*authorization.NewPrivateResourceControl(ResourceControlID(networkTestEndpointID, "otherstack"), portainer.StackResourceControl, networkTestOtherID),
			*authorization.NewPrivateResourceControl("mystacktakenid", portainer.NetworkResourceControl, networkTestOtherID),
			*authorization.NewPrivateResourceControl(ResourceControlID(networkTestEndpointID, "mystack"), portainer.StackResourceControl, networkTestUserID),
		},
	}

	return dockerClient, access
}

func TestNetworkAccess_AuthorizeNetworks(t *testing.T) {
	t.Parallel()

	dockerClient, access := newNetworkTestFixtures(t)

	f := func(access *NetworkAccess, networkNames []string, allowMissing bool, wantForbidden bool) {
		t.Helper()

		err := access.AuthorizeNetworks(t.Context(), dockerClient, networkNames, allowMissing)
		if wantForbidden {
			require.ErrorIs(t, err, ErrNetworkAccessForbidden)

			return
		}

		require.NoError(t, err)
	}

	// a network the user owns is allowed, by name and by ID
	f(access, []string{"ownnet", "ownnetid"}, false, false)

	// a network privately owned by another user is forbidden
	f(access, []string{"othernet"}, false, true)

	// referencing that network by ID is forbidden too
	f(access, []string{"othernetid"}, false, true)

	// one forbidden network among allowed ones is enough to forbid the request
	f(access, []string{"ownnet", "othernet"}, false, true)

	// a network without any resource control is forbidden
	f(access, []string{"orphannet"}, false, true)

	// Docker's built-in networks are allowed, even when referenced by ID
	f(access, []string{"bridgeid"}, false, false)

	// a network shared with one of the user's teams is allowed
	f(access, []string{"teamnet"}, false, false)

	// a public network is allowed
	f(access, []string{"publicnet"}, false, false)

	// a network inherits the access of the compose stack that created it
	f(access, []string{"ownstack_backend"}, false, false)

	// a network created by another user's swarm stack is forbidden
	f(access, []string{"otherstack_backend"}, false, true)

	// a missing network is skipped when it is allowed to be missing
	f(access, []string{"missingnet"}, true, false)

	// unrestricted access allows any network
	f(&NetworkAccess{Unrestricted: true}, []string{"othernet", "orphannet"}, false, false)

	// a missing network fails when it must exist, without being reported as forbidden
	err := access.AuthorizeNetworks(t.Context(), dockerClient, []string{"missingnet"}, false)
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrNetworkAccessForbidden)
}

func TestReferencedNetworkNames(t *testing.T) {
	t.Parallel()

	f := func(candidates []string, want []string) {
		t.Helper()

		require.Equal(t, want, ReferencedNetworkNames(candidates))
	}

	// named networks are kept once, in order
	f([]string{"net1", "net2", "net1"}, []string{"net1", "net2"})

	// empty and default network modes need no authorization
	f([]string{"", "default"}, nil)

	// Docker's built-in networks need no authorization
	f([]string{"bridge", "host", "none"}, nil)

	// "nat" is only built in on Windows, so it is inspected like any other network
	f([]string{"nat"}, []string{"nat"})

	// "ingress" is only built in on swarm engines, so it is inspected like any other network
	f([]string{"ingress"}, []string{"ingress"})

	// another container's or compose service's network namespace is not a network
	f([]string{"container:abc123", "service:db"}, nil)
}

func TestNetworkAccess_AuthorizeNetworks_NAT(t *testing.T) {
	t.Parallel()

	userNAT := network.Inspect{Network: network.Network{ID: "usernatid", Name: "nat", Driver: "bridge"}}
	windowsNAT := network.Inspect{Network: network.Network{ID: "windowsnatid", Name: "nat", Driver: "nat"}}

	f := func(nat network.Inspect, resourceControls []portainer.ResourceControl, wantForbidden bool) {
		t.Helper()

		access := &NetworkAccess{
			EndpointID:       networkTestEndpointID,
			UserID:           networkTestUserID,
			ResourceControls: resourceControls,
		}

		err := access.AuthorizeNetworks(t.Context(), newNetworkInspectClient(t, nat), ReferencedNetworkNames([]string{"nat"}), false)
		if wantForbidden {
			require.ErrorIs(t, err, ErrNetworkAccessForbidden)

			return
		}

		require.NoError(t, err)
	}

	// a user-made "nat" network on Linux without a resource control is forbidden
	f(userNAT, nil, true)

	// a user-made "nat" network on Linux owned by another user is forbidden
	f(userNAT, []portainer.ResourceControl{
		*authorization.NewPrivateResourceControl("usernatid", portainer.NetworkResourceControl, networkTestOtherID),
	}, true)

	// a user-made "nat" network on Linux owned by the user is allowed
	f(userNAT, []portainer.ResourceControl{
		*authorization.NewPrivateResourceControl("usernatid", portainer.NetworkResourceControl, networkTestUserID),
	}, false)

	// the built-in Windows "nat" network is allowed
	f(windowsNAT, nil, false)

	// an explicit resource control on the Windows "nat" network is honored
	f(windowsNAT, []portainer.ResourceControl{
		*authorization.NewPrivateResourceControl("windowsnatid", portainer.NetworkResourceControl, networkTestOtherID),
	}, true)
}

func TestIsSystemNetwork(t *testing.T) {
	t.Parallel()

	f := func(name, driver string, ingress bool, want bool) {
		t.Helper()

		require.Equal(t, want, IsSystemNetwork(name, driver, ingress))
	}

	f("bridge", "bridge", false, true)
	f("host", "host", false, true)
	f("none", "null", false, true)
	f("ingress", "overlay", true, true)
	f("ingress", "overlay", false, false)
	f("ingress", "bridge", false, false)
	f("nat", "nat", false, true)
	f("nat", "bridge", false, false)
	f("nat", "", false, false)
	f("mynet", "nat", false, false)
	f("mynet", "overlay", true, false)
}

func TestNetworkAccess_AuthorizeNetworks_Ingress(t *testing.T) {
	t.Parallel()

	userIngress := network.Inspect{Network: network.Network{ID: "useringressid", Name: "ingress", Driver: "bridge"}}
	swarmIngress := network.Inspect{Network: network.Network{ID: "swarmingressid", Name: "ingress", Driver: "overlay", Ingress: true}}

	f := func(ingress network.Inspect, resourceControls []portainer.ResourceControl, wantForbidden bool) {
		t.Helper()

		access := &NetworkAccess{
			EndpointID:       networkTestEndpointID,
			UserID:           networkTestUserID,
			ResourceControls: resourceControls,
		}

		err := access.AuthorizeNetworks(t.Context(), newNetworkInspectClient(t, ingress), ReferencedNetworkNames([]string{"ingress"}), false)
		if wantForbidden {
			require.ErrorIs(t, err, ErrNetworkAccessForbidden)

			return
		}

		require.NoError(t, err)
	}

	// a user-made local "ingress" network without a resource control is forbidden
	f(userIngress, nil, true)

	// a user-made local "ingress" network owned by another user is forbidden
	f(userIngress, []portainer.ResourceControl{
		*authorization.NewPrivateResourceControl("useringressid", portainer.NetworkResourceControl, networkTestOtherID),
	}, true)

	// a user-made local "ingress" network owned by the user is allowed
	f(userIngress, []portainer.ResourceControl{
		*authorization.NewPrivateResourceControl("useringressid", portainer.NetworkResourceControl, networkTestUserID),
	}, false)

	// the swarm ingress network is allowed
	f(swarmIngress, nil, false)
}
