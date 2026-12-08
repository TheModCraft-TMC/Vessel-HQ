package webhooks

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/swarm"
	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/datastore"
	dockerclient "github.com/portainer/portainer/api/docker/client"
	"github.com/portainer/portainer/api/docker/consts"
	"github.com/stretchr/testify/require"
)

// A service webhook resolves the tag again: it is refused for a service a rollback
// pinned, so the service does not leave its digest while the stack says it is pinned.
func TestServiceWebhookRefusesPinnedServices(t *testing.T) {
	const pinnedDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	updated := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/_ping":
			w.Header().Set("API-Version", "1.41")
			_, _ = w.Write([]byte("OK"))
		case strings.HasSuffix(r.URL.Path, "/update"):
			updated = true
			_ = json.NewEncoder(w).Encode(swarm.ServiceUpdateResponse{})
		case strings.Contains(r.URL.Path, "/services/"):
			_ = json.NewEncoder(w).Encode(swarm.Service{ID: "svc", Spec: swarm.ServiceSpec{
				Annotations:  swarm.Annotations{Name: "shop_web", Labels: map[string]string{consts.SwarmStackNameLabel: "shop"}},
				TaskTemplate: swarm.TaskSpec{ContainerSpec: &swarm.ContainerSpec{Image: "nginx:1.27@" + pinnedDigest}},
			}})
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer server.Close()

	_, store := datastore.MustNewTestStore(t, false, false)
	endpoint := &portainer.Endpoint{ID: 1, Type: portainer.DockerEnvironment, URL: strings.Replace(server.URL, "http://", "tcp://", 1)}
	require.NoError(t, store.Endpoint().Create(endpoint))
	require.NoError(t, store.Stack().Create(&portainer.Stack{
		ID: 1, Name: "shop", EndpointID: 1, Type: portainer.DockerSwarmStack,
		ImagePins: map[string]portainer.StackImagePin{"web": {Image: "nginx:1.27@" + pinnedDigest, Digest: pinnedDigest}},
	}))

	handler := &Handler{DataStore: store, DockerClientFactory: dockerclient.NewClientFactory(nil, nil)}
	result := handler.executeServiceWebhook(t.Context(), httptest.NewRecorder(), endpoint, "svc", 0, "")
	require.NotNil(t, result)
	require.Equal(t, http.StatusConflict, result.StatusCode)
	require.Contains(t, result.Message, "pinned")
	require.False(t, updated)
}
