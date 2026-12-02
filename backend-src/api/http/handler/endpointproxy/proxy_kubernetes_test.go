package endpointproxy

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/internal/testhelpers"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProxyKubernetesAPI_RejectsNonKubernetesEnvironments(t *testing.T) {
	t.Parallel()

	h, store := setupProxyHandler(t, testhelpers.NewTestRequestBouncer())

	endpointTypes := []portainer.EndpointType{
		portainer.DockerEnvironment,
		portainer.AgentOnDockerEnvironment,
		portainer.EdgeAgentOnDockerEnvironment,
		portainer.AzureEnvironment,
	}

	for i, endpointType := range endpointTypes {
		require.NoError(t, store.Endpoint().Create(&portainer.Endpoint{
			ID:     portainer.EndpointID(i + 1),
			Name:   "env",
			Type:   endpointType,
			URL:    "tcp://docker:2375",
			EdgeID: "edge-id",
		}))
	}

	for i := range endpointTypes {
		for _, path := range []string{"/kubernetes/api/v1/namespaces", "/agent/kubernetes/v2/browse"} {
			rw := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/"+strconv.Itoa(i+1)+path, nil)

			h.ServeHTTP(rw, req)

			assert.Equal(t, http.StatusBadRequest, rw.Code, "type %d on %s", endpointTypes[i], path)
		}
	}
}

func TestProxyKubernetesAPI_PermissionCheckedBeforeEnvironmentType(t *testing.T) {
	t.Parallel()

	h, store := setupProxyHandler(t, denyBouncer{BouncerService: testhelpers.NewTestRequestBouncer()})

	require.NoError(t, store.Endpoint().Create(&portainer.Endpoint{
		ID:   1,
		Name: "docker",
		Type: portainer.DockerEnvironment,
	}))

	rw := httptest.NewRecorder()
	h.ServeHTTP(rw, httptest.NewRequest(http.MethodGet, "/1/kubernetes/api/v1/namespaces", nil))

	assert.Equal(t, http.StatusForbidden, rw.Code)
}
