package authorization

import (
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/set"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFilterAuthorizedStacksMarksViewerStacksReadOnly(t *testing.T) {
	t.Parallel()

	stacks := []portainer.Stack{
		{ID: 1, ResourceControl: &portainer.ResourceControl{UserAccesses: []portainer.UserResourceAccess{{UserID: 1, AccessLevel: portainer.ReadWriteAccessLevel}}}},
		{ID: 2, ResourceControl: &portainer.ResourceControl{TeamAccesses: []portainer.TeamResourceAccess{{TeamID: 2, AccessLevel: portainer.ReadOnlyAccessLevel}}}},
		{ID: 3, ResourceControl: &portainer.ResourceControl{UserAccesses: []portainer.UserResourceAccess{{UserID: 9, AccessLevel: portainer.ReadWriteAccessLevel}}}},
	}

	filtered := FilterAuthorizedStacks(stacks, 1, []portainer.TeamID{2}, set.ToSet([]portainer.EndpointID{0}))
	require.Len(t, filtered, 2)
	require.Equal(t, portainer.StackID(1), filtered[0].ID)
	require.False(t, filtered[0].ReadOnly)
	require.Equal(t, portainer.StackID(2), filtered[1].ID)
	require.True(t, filtered[1].ReadOnly)
}

func TestFilterAuthorizedStacks(t *testing.T) {
	t.Parallel()

	const (
		userID   portainer.UserID     = 1
		teamID   portainer.TeamID     = 5
		endpoint portainer.EndpointID = 1
	)

	accessible := set.ToSet([]portainer.EndpointID{endpoint})

	public := &portainer.ResourceControl{Public: true}
	private := &portainer.ResourceControl{}
	ownedByUser := &portainer.ResourceControl{UserAccesses: []portainer.UserResourceAccess{{UserID: userID}}}
	ownedByTeam := &portainer.ResourceControl{TeamAccesses: []portainer.TeamResourceAccess{{TeamID: teamID}}}

	for _, tc := range []struct {
		name                  string
		accessibleEndpointIDs set.Set[portainer.EndpointID]
		resourceControl       *portainer.ResourceControl
		expectedAuthorized    bool
	}{
		{
			name:               "public stack without environment access",
			resourceControl:    public,
			expectedAuthorized: false,
		},
		{
			name:               "owned stack without environment access",
			resourceControl:    ownedByUser,
			expectedAuthorized: false,
		},
		{
			name:               "team stack without environment access",
			resourceControl:    ownedByTeam,
			expectedAuthorized: false,
		},
		{
			name:                  "public stack with environment access",
			accessibleEndpointIDs: accessible,
			resourceControl:       public,
			expectedAuthorized:    true,
		},
		{
			name:                  "stack owned by the user",
			accessibleEndpointIDs: accessible,
			resourceControl:       ownedByUser,
			expectedAuthorized:    true,
		},
		{
			name:                  "stack owned by the user's team",
			accessibleEndpointIDs: accessible,
			resourceControl:       ownedByTeam,
			expectedAuthorized:    true,
		},
		{
			name:                  "private stack",
			accessibleEndpointIDs: accessible,
			resourceControl:       private,
			expectedAuthorized:    false,
		},
		{
			name:                  "stack without resource control",
			accessibleEndpointIDs: accessible,
			expectedAuthorized:    false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			stack := portainer.Stack{ID: 1, EndpointID: endpoint, ResourceControl: tc.resourceControl}

			result := FilterAuthorizedStacks(
				[]portainer.Stack{stack},
				userID,
				[]portainer.TeamID{teamID},
				tc.accessibleEndpointIDs,
			)

			assert.Equal(t, tc.expectedAuthorized, len(result) == 1)
		})
	}
}
