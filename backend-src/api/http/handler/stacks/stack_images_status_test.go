package stacks

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/datastore"
	dockerclient "github.com/portainer/portainer/api/docker/client"
	"github.com/portainer/portainer/api/http/security"
	"github.com/portainer/portainer/api/internal/testhelpers"
	"github.com/stretchr/testify/require"
)

func TestStackImageStatusChecksOnlyAuthorizedStack(t *testing.T) {
	_, store := datastore.MustNewTestStore(t, false, true)
	_, err := mockCreateUser(store)
	require.NoError(t, err)
	reader := &portainer.User{Username: "unassigned-reader", Role: portainer.StandardUserRole}
	require.NoError(t, store.User().Create(reader))
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/_ping":
			w.Header().Set("API-Version", "1.44")
			_, _ = io.WriteString(w, "OK")
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			if !strings.Contains(r.URL.Query().Get("filters"), "com.docker.compose.project=demo") {
				t.Error("Docker workload listing was not scoped to the stack")
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[
				{"Id":"demo","Labels":{"com.docker.compose.project":"demo","io.vesselhq.updates.enabled":"false"}},
				{"Id":"other","Labels":{"com.docker.compose.project":"other"}}
			]`)
		default:
			t.Errorf("unexpected Docker request: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer engine.Close()

	endpoint := &portainer.Endpoint{Type: portainer.DockerEnvironment, URL: engine.URL}
	require.NoError(t, store.Endpoint().Create(endpoint))
	stack := &portainer.Stack{ID: 1, EndpointID: endpoint.ID, Name: "demo", Type: portainer.DockerComposeStack}
	require.NoError(t, store.Stack().Create(stack))
	handler := NewHandler(testhelpers.NewTestRequestBouncer(), nil)
	handler.DataStore = store
	handler.DockerClientFactory = dockerclient.NewClientFactory(nil, nil)

	req := mockCreateStackRequestWithSecurityContext(http.MethodGet, "/stacks/1/images_status", nil)
	result := httptest.NewRecorder()
	handler.ServeHTTP(result, req)
	require.Equal(t, http.StatusOK, result.Code, result.Body.String())
	require.JSONEq(t, `{"Status":"skipped","Message":""}`, result.Body.String())

	result = httptest.NewRecorder()
	ctx := security.StoreRestrictedRequestContext(req, &security.RestrictedRequestContext{UserID: reader.ID, User: reader})
	handler.ServeHTTP(result, req.WithContext(ctx))
	require.Equal(t, http.StatusForbidden, result.Code, result.Body.String())
}
