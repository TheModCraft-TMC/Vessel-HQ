package docker

import (
	"bytes"
	"io"
	"maps"
	"net/http"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/pkg/authorization"

	"github.com/segmentio/encoding/json"
	"github.com/stretchr/testify/require"
)

func TestFindSystemNetworkResourceControl(t *testing.T) {
	t.Parallel()

	f := func(name, driver string, ingress bool, wantSystem bool) {
		t.Helper()

		resourceControl := findSystemNetworkResourceControl(map[string]any{
			networkObjectIdentifier: "networkid",
			networkObjectName:       name,
			networkObjectDriver:     driver,
			networkObjectIngress:    ingress,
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
	f("bridge", "bridge", false, true)

	// the Windows "nat" network is a system network
	f("nat", "nat", false, true)

	// a user-made "nat" network on Linux is not a system network
	f("nat", "bridge", false, false)

	// the swarm ingress network is a system network
	f("ingress", "overlay", true, true)

	// a user-made local "ingress" network is not a system network
	f("ingress", "bridge", false, false)

	// a user-made network is not a system network
	f("mynet", "bridge", false, false)
}

func newNetworkJSONResponse(t *testing.T, body any) *http.Response {
	t.Helper()

	data, err := json.Marshal(body)
	require.NoError(t, err)

	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(data)),
	}
}

func TestNetworkAccessControl_SystemNetworkResourceControl(t *testing.T) {
	t.Parallel()

	const (
		userID  = portainer.UserID(2)
		otherID = portainer.UserID(3)
	)

	transport := &Transport{endpoint: &portainer.Endpoint{ID: 1}}

	windowsNAT := map[string]any{networkObjectIdentifier: "natid", networkObjectName: "nat", networkObjectDriver: "nat"}
	bridge := map[string]any{networkObjectIdentifier: "bridgeid", networkObjectName: "bridge", networkObjectDriver: "bridge"}

	restricted := []portainer.ResourceControl{
		*authorization.NewPrivateResourceControl("natid", portainer.NetworkResourceControl, otherID),
	}

	newExecutor := func(isAdmin bool, resourceControls []portainer.ResourceControl) *operationExecutor {
		return &operationExecutor{operationContext: &restrictedDockerOperationContext{
			isAdmin:          isAdmin,
			userID:           userID,
			resourceControls: resourceControls,
		}}
	}

	inspect := func(object map[string]any, executor *operationExecutor) (int, map[string]any) {
		t.Helper()

		response := newNetworkJSONResponse(t, maps.Clone(object))
		defer func() { require.NoError(t, response.Body.Close()) }()

		require.NoError(t, transport.networkInspectOperation(response, executor))

		var body map[string]any
		require.NoError(t, json.NewDecoder(response.Body).Decode(&body))

		return response.StatusCode, body
	}

	list := func(executor *operationExecutor) []string {
		t.Helper()

		response := newNetworkJSONResponse(t, []any{maps.Clone(windowsNAT), maps.Clone(bridge)})
		defer func() { require.NoError(t, response.Body.Close()) }()

		require.NoError(t, transport.networkListOperation(response, executor))

		var body []map[string]any
		require.NoError(t, json.NewDecoder(response.Body).Decode(&body))

		names := make([]string, 0, len(body))
		for _, n := range body {
			names = append(names, n[networkObjectName].(string))
		}

		return names
	}

	resourceControlOf := func(body map[string]any) map[string]any {
		return body["Portainer"].(map[string]any)["ResourceControl"].(map[string]any)
	}

	// a system network without a resource control is visible as a system network
	status, body := inspect(windowsNAT, newExecutor(false, nil))
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, true, resourceControlOf(body)["System"])
	require.Equal(t, []string{"nat", "bridge"}, list(newExecutor(false, nil)))

	// an explicit private resource control on a system network hides it from other users
	status, _ = inspect(windowsNAT, newExecutor(false, restricted))
	require.Equal(t, http.StatusForbidden, status)
	require.Equal(t, []string{"bridge"}, list(newExecutor(false, restricted)))

	// administrators still see it, decorated with the explicit resource control
	status, body = inspect(windowsNAT, newExecutor(true, restricted))
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, false, resourceControlOf(body)["System"])
	require.Equal(t, []string{"nat", "bridge"}, list(newExecutor(true, restricted)))
}
