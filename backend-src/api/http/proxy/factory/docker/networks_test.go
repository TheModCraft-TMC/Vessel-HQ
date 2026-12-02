package docker

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFindSystemNetworkResourceControl(t *testing.T) {
	t.Parallel()

	f := func(name, driver string, wantSystem bool) {
		t.Helper()

		resourceControl := findSystemNetworkResourceControl(map[string]any{
			networkObjectIdentifier: "networkid",
			networkObjectName:       name,
			networkObjectDriver:     driver,
		})
		if !wantSystem {
			require.Nil(t, resourceControl)

			return
		}

		require.NotNil(t, resourceControl)
		require.True(t, resourceControl.System)
		require.Equal(t, "networkid", resourceControl.ResourceID)
	}

	// Docker's built-in networks are system networks
	f("bridge", "bridge", true)

	// the Windows "nat" network is a system network
	f("nat", "nat", true)

	// a user-made "nat" network on Linux is not a system network
	f("nat", "bridge", false)

	// a user-made network is not a system network
	f("mynet", "bridge", false)
}
