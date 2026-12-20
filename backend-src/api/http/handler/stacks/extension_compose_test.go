package stacks

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/datastore"
	dockerclient "github.com/portainer/portainer/api/docker/client"
	"github.com/portainer/portainer/api/filesystem"
	"github.com/portainer/portainer/api/internal/testhelpers"
	"github.com/portainer/portainer/api/nativeextensions/delivery"
	"github.com/portainer/portainer/api/stacks/deployhistory"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
	"github.com/stretchr/testify/require"
)

func TestExtensionComposeTargetNeverReplacesStacks(t *testing.T) {
	_, store := datastore.MustNewTestStore(t, true, false)
	require.NoError(t, store.Endpoint().Create(&portainer.Endpoint{ID: 1, Name: "local", Type: portainer.DockerEnvironment}))
	owner := portainer.StackExtensionOwner{RegistrationID: 3, ExtensionID: "org.example.release"}
	require.NoError(t, store.Stack().Create(&portainer.Stack{ID: 1, Name: "shop", EndpointID: 1, Type: portainer.DockerSwarmStack}))
	require.NoError(t, store.Stack().Create(&portainer.Stack{ID: 2, Name: "mine", EndpointID: 1, Type: portainer.DockerComposeStack, ExtensionOwner: &owner, ProjectPath: t.TempDir(), EntryPoint: "docker-compose.yml", Env: []portainer.Pair{{Name: "A", Value: "b"}}}))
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

	folder := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(folder, ".env"), []byte("A=b\n"), 0o600))
	require.NoError(t, store.Stack().Create(&portainer.Stack{ID: 5, Name: "dotenv", EndpointID: 1, Type: portainer.DockerComposeStack, ExtensionOwner: &owner, ProjectPath: folder, EntryPoint: "docker-compose.yml"}))
	_, err = handler.ResolveExtensionComposeTarget(ctx, 1, 5, "", owner)
	require.NotNil(t, err)
	require.Equal(t, 409, err.StatusCode, "a .env file next to the stack file would set unset variables")
}

func TestExtensionResourcesStayInTheirProject(t *testing.T) {
	_, store := datastore.MustNewTestStore(t, true, false)
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/_ping":
			w.Header().Set("API-Version", "1.44")
			_, _ = io.WriteString(w, "OK")
		case strings.HasSuffix(r.URL.Path, "/volumes/shop_data"), strings.HasSuffix(r.URL.Path, "/volumes/shop_old"):
			_, _ = io.WriteString(w, `{"Name":"x","Labels":{"com.docker.compose.project":"shop"}}`)
		case strings.HasSuffix(r.URL.Path, "/networks/shop_default"):
			_, _ = io.WriteString(w, `{"Name":"shop_default","Id":"n1","Labels":{"com.docker.compose.project":"shop"}}`)
		case strings.HasSuffix(r.URL.Path, "/networks/my_app_default"):
			_, _ = io.WriteString(w, `{"Name":"my_app_default","Id":"n2","Labels":{"com.docker.compose.project":"my_app"}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"not found"}`)
		}
	}))
	defer engine.Close()
	require.NoError(t, store.Endpoint().Create(&portainer.Endpoint{ID: 1, Type: portainer.DockerEnvironment, URL: engine.URL}))
	owner := portainer.StackExtensionOwner{RegistrationID: 3, ExtensionID: "org.example.release"}
	require.NoError(t, store.Stack().Create(&portainer.Stack{ID: 1, Name: "shop", EndpointID: 1, Type: portainer.DockerComposeStack, ExtensionOwner: &owner, ExtensionResources: &portainer.StackExtensionResources{Volumes: []string{"shop_data"}, Networks: []string{"shop_default"}}}))
	require.NoError(t, store.Stack().Create(&portainer.Stack{ID: 2, Name: "other", EndpointID: 1, Type: portainer.DockerComposeStack, ExtensionOwner: &owner, ExtensionResources: &portainer.StackExtensionResources{Volumes: []string{"claimed_data"}, Networks: []string{"a_b_default"}}}))
	handler := NewHandler(testhelpers.NewTestRequestBouncer(), nil)
	handler.DataStore = store
	handler.DockerClientFactory = dockerclient.NewClientFactory(nil, nil)
	ctx := t.Context()

	conflict := func(err *httperror.HandlerError, why string) {
		t.Helper()
		require.NotNil(t, err, why)
		require.Equal(t, 409, err.StatusCode, why)
	}
	require.Nil(t, handler.CheckExtensionResources(ctx, 1, 1, "shop", []string{"shop_data", "shop_new"}, []string{"shop_default", "shop_web"}), "an update reuses what it claimed")
	conflict(handler.CheckExtensionResources(ctx, 1, 1, "shop", []string{"shop_old"}, nil), "a volume left by a deleted project of the same name")
	conflict(handler.CheckExtensionResources(ctx, 1, 0, "shop", []string{"shop_data"}, nil), "a new stack never reuses a volume")
	conflict(handler.CheckExtensionResources(ctx, 1, 0, "my", nil, []string{"my_app_default"}), "another project's network")
	conflict(handler.CheckExtensionResources(ctx, 1, 0, "a", nil, []string{"a_b_default"}), "a name another extension stack claimed, even before Docker has it")
	conflict(handler.CheckExtensionResources(ctx, 1, 1, "shop", []string{"claimed_data"}, nil), "a volume another extension stack claimed")
	require.Nil(t, handler.CheckExtensionResources(ctx, 1, 0, "c", []string{"a_b_default"}, nil), "volumes and networks are separate name spaces")
}

func TestExtensionUpdateClaimsJoinTheStackUpdate(t *testing.T) {
	stack := &portainer.Stack{ExtensionResources: &portainer.StackExtensionResources{Volumes: []string{"shop_data"}}}
	plain := httptest.NewRequest(http.MethodPut, "/stacks/1", nil)
	addExtensionClaims(plain, stack)
	require.Equal(t, []string{"shop_data"}, stack.ExtensionResources.Volumes, "an ordinary update records nothing")

	claim := portainer.StackExtensionResources{Volumes: []string{"shop_cache"}, Networks: []string{"shop_default"}}
	extension := plain.WithContext(context.WithValue(plain.Context(), extensionClaimKey{}, claim))
	addExtensionClaims(extension, stack)
	require.Equal(t, []string{"shop_cache", "shop_data"}, stack.ExtensionResources.Volumes, "earlier claims are kept")
	require.Equal(t, []string{"shop_default"}, stack.ExtensionResources.Networks)
}

func TestExtensionDeploymentsJoinTheDeploymentHistory(t *testing.T) {
	_, store := datastore.MustNewTestStore(t, false, true)
	_, err := mockCreateUser(store)
	require.NoError(t, err)
	endpoint, err := mockCreateEndpoint(store)
	require.NoError(t, err)
	fileService, err := filesystem.NewService(t.TempDir(), "")
	require.NoError(t, err)
	handler := NewHandler(testhelpers.NewTestRequestBouncer(), nil)
	handler.DataStore = store
	handler.FileService = fileService
	handler.StackDeployer = testhelpers.NewTestStackDeployer()
	handler.DeployHistory = deployhistory.NewRecorder(store)

	r := mockCreateStackRequestWithSecurityContext(http.MethodPost, "/native-extensions/1/invoke", nil)
	r = r.WithContext(delivery.WithAuthorization(r.Context(), delivery.Authorization{RegistrationID: 3, EnvironmentID: int(endpoint.ID), UserID: 1}))
	require.Equal(t, portainer.StackDeploymentTriggerExtension, handler.requestAttempt(r, portainer.StackDeploymentActionUpdate).Trigger, "an extension update is recorded as one")

	stackID, httpErr := handler.DeployComposeFromExtension(r, ExtensionComposeRequest{
		Target:  ExtensionComposeTarget{EnvironmentID: int(endpoint.ID), ProjectName: "shop"},
		Content: []byte("services:\n  web:\n    image: nginx:1.29-alpine\n"),
		Owner:   portainer.StackExtensionOwner{RegistrationID: 3, ExtensionID: "org.example.release"},
	})
	require.Nil(t, httpErr)
	var entries []portainer.StackDeployment
	require.Eventually(t, func() bool {
		entries, err = store.StackDeployment().ReadByStack(portainer.StackID(stackID))
		return err == nil && len(entries) == 1 && entries[0].Outcome != portainer.StackDeploymentOutcomePending
	}, 5*time.Second, 10*time.Millisecond, "the create should record its outcome")
	require.Equal(t, portainer.StackDeploymentActionCreate, entries[0].Action)
	require.Equal(t, portainer.StackDeploymentTriggerExtension, entries[0].Trigger)
	require.Equal(t, portainer.StackDeploymentOutcomeSuccess, entries[0].Outcome)
	require.Equal(t, "testuser", entries[0].Actor)
}
