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
	"github.com/portainer/portainer/api/internal/testhelpers"
	"github.com/stretchr/testify/require"
)

func TestExtensionComposeTargetNeverReplacesStacks(t *testing.T) {
	_, store := datastore.MustNewTestStore(t, true, false)
	require.NoError(t, store.Endpoint().Create(&portainer.Endpoint{ID: 1, Name: "local", Type: portainer.DockerEnvironment}))
	owner := portainer.StackExtensionOwner{RegistrationID: 3, ExtensionID: "org.example.release"}
	require.NoError(t, store.Stack().Create(&portainer.Stack{ID: 1, Name: "shop", EndpointID: 1, Type: portainer.DockerSwarmStack}))
	require.NoError(t, store.Stack().Create(&portainer.Stack{ID: 2, Name: "mine", EndpointID: 1, Type: portainer.DockerComposeStack, ExtensionOwner: &owner, Env: []portainer.Pair{{Name: "A", Value: "b"}}}))
	require.NoError(t, store.Stack().Create(&portainer.Stack{ID: 3, Name: "theirs", EndpointID: 1, Type: portainer.DockerComposeStack}))
	require.NoError(t, store.Stack().Create(&portainer.Stack{ID: 4, Name: "git", EndpointID: 1, Type: portainer.DockerComposeStack, ExtensionOwner: &owner, WorkflowID: 9}))

	handler := NewHandler(testhelpers.NewTestRequestBouncer(), nil)
	handler.DataStore = store
	handler.ComposeStackManager = testhelpers.NewComposeStackManager()
	ctx := t.Context()

	_, err := handler.ResolveExtensionComposeTarget(ctx, 1, 0, "shop", owner)
	require.NotNil(t, err)
	require.Equal(t, 409, err.StatusCode)
	_, readErr := store.Stack().Read(1)
	require.NoError(t, readErr, "a same-named Swarm stack is never cleaned up")

	target, err := handler.ResolveExtensionComposeTarget(ctx, 1, 0, "fresh", owner)
	require.Nil(t, err)
	require.Equal(t, "fresh", target.ProjectName)

	target, err = handler.ResolveExtensionComposeTarget(ctx, 1, 2, "", owner)
	require.Nil(t, err)
	require.Equal(t, "mine", target.ProjectName)
	require.NotEmpty(t, target.Version)
	require.Equal(t, []portainer.Pair{{Name: "A", Value: "b"}}, target.StoredEnv)

	_, err = handler.ResolveExtensionComposeTarget(ctx, 1, 3, "", owner)
	require.Equal(t, 403, err.StatusCode, "stacks the extension did not create")
	_, err = handler.ResolveExtensionComposeTarget(ctx, 1, 2, "", portainer.StackExtensionOwner{RegistrationID: 4, ExtensionID: "org.example.release"})
	require.Equal(t, 403, err.StatusCode, "another registration with the same extension ID")
	_, err = handler.ResolveExtensionComposeTarget(ctx, 2, 2, "", owner)
	require.NotNil(t, err)
	_, err = handler.ResolveExtensionComposeTarget(ctx, 1, 4, "", owner)
	require.Equal(t, 409, err.StatusCode, "stacks switched to Git are edited in Vessel")
}

func TestExtensionResourcesStayInTheirProject(t *testing.T) {
	_, store := datastore.MustNewTestStore(t, true, false)
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/_ping":
			w.Header().Set("API-Version", "1.44")
			_, _ = io.WriteString(w, "OK")
		case strings.HasSuffix(r.URL.Path, "/volumes/shop_data"):
			_, _ = io.WriteString(w, `{"Name":"shop_data","Labels":{"com.docker.compose.project":"shop"}}`)
		case strings.HasSuffix(r.URL.Path, "/networks/shop_web"):
			_, _ = io.WriteString(w, `{"Name":"shop_web","Id":"n1","Labels":{"com.docker.compose.project":"shop"}}`)
		case strings.HasSuffix(r.URL.Path, "/networks/my_app_default"):
			_, _ = io.WriteString(w, `{"Name":"my_app_default","Id":"n2","Labels":{"com.docker.compose.project":"my_app"}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"not found"}`)
		}
	}))
	defer engine.Close()
	require.NoError(t, store.Endpoint().Create(&portainer.Endpoint{ID: 1, Type: portainer.DockerEnvironment, URL: engine.URL}))
	handler := NewHandler(testhelpers.NewTestRequestBouncer(), nil)
	handler.DataStore = store
	handler.DockerClientFactory = dockerclient.NewClientFactory(nil, nil)
	ctx := t.Context()

	require.Nil(t, handler.CheckExtensionResources(ctx, 1, "shop", []string{"shop_data"}, []string{"shop_web", "shop_new"}, false), "an update reuses its own volume and network")
	err := handler.CheckExtensionResources(ctx, 1, "shop", []string{"shop_data"}, nil, true)
	require.NotNil(t, err)
	require.Equal(t, 409, err.StatusCode, "a new stack refuses a volume left behind")
	err = handler.CheckExtensionResources(ctx, 1, "my", nil, []string{"my_app_default"}, true)
	require.NotNil(t, err)
	require.Equal(t, 409, err.StatusCode, "a stack cannot join another project's network")
}
