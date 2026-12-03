package stacks

import (
	"context"
	"github.com/pkg/errors"
	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/datastore"
	dockerclient "github.com/portainer/portainer/api/docker/client"
	"github.com/portainer/portainer/api/filesystem"
	"github.com/portainer/portainer/api/http/security"
	"github.com/portainer/portainer/api/internal/testhelpers"
	"github.com/portainer/portainer/api/stacks/deployments"
	"github.com/portainer/portainer/api/stacks/stackutils"
	"github.com/portainer/portainer/pkg/libhttp/ssrf"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Stubs
type stubComposeStackManager struct {
	portainer.ComposeStackManager
}

func (s *stubComposeStackManager) NormalizeStackName(name string) string { return name }

type stubStackDeployer struct {
	deployments.StackDeployer
	deployErr       error
	composeDeployed bool
	deployedStack   *portainer.Stack
	// secretEnv is what ResolveStackSecrets adds, the way Vault mappings resolve
	secretEnv []portainer.Pair
}

func (s *stubStackDeployer) GetDockerClientFactory() *dockerclient.ClientFactory {
	return nil
}

func (s *stubStackDeployer) ResolveStackSecrets(_ context.Context, stack *portainer.Stack) (*portainer.Stack, error) {
	if len(s.secretEnv) == 0 {
		return stack, nil
	}

	resolved := *stack
	resolved.Env = append(slices.Clone(stack.Env), s.secretEnv...)
	resolved.SecretMappings = nil

	return &resolved, nil
}

func (s *stubStackDeployer) DeployComposeStack(_ context.Context, stack *portainer.Stack, _ *portainer.Endpoint, _ []portainer.Registry, _, _, _ bool) error {
	s.composeDeployed = true
	s.deployedStack = stack

	return s.deployErr
}

func stackStartRequest(stackID portainer.StackID, endpointID portainer.EndpointID) *http.Request {
	url := "/stacks/" + strconv.Itoa(int(stackID)) + "/start?endpointId=" + strconv.Itoa(int(endpointID))
	return mockCreateStackRequestWithSecurityContext(http.MethodPost, url, nil)
}

func newStackStartHandler(t *testing.T) (*Handler, *datastore.Store) {
	t.Helper()
	_, store := datastore.MustNewTestStore(t, true, false)
	h := NewHandler(testhelpers.NewTestRequestBouncer(), nil)
	h.DataStore = store
	return h, store
}

func newStackStartStatusHandler(t *testing.T, status portainer.StackStatus) (*Handler, *portainer.Stack) {
	t.Helper()
	h, store := newStackStartHandler(t)
	_, err := mockCreateUser(store)
	require.NoError(t, err)
	endpoint, err := mockCreateEndpoint(store)
	require.NoError(t, err)
	stack := newStartableStack(endpoint.ID)
	stack.Status = status
	require.NoError(t, store.Stack().Create(stack))

	return h, stack
}

func TestStackStart_ActiveStack_ReturnsConflict(t *testing.T) {
	t.Parallel()
	h, stack := newStackStartStatusHandler(t, portainer.StackStatusActive)

	w := httptest.NewRecorder()
	h.ServeHTTP(w, stackStartRequest(stack.ID, stack.EndpointID))

	assert.Equal(t, http.StatusConflict, w.Code)
}

func TestStackStart_DeployingStack_ReturnsConflict(t *testing.T) {
	t.Parallel()
	h, stack := newStackStartStatusHandler(t, portainer.StackStatusDeploying)

	w := httptest.NewRecorder()
	h.ServeHTTP(w, stackStartRequest(stack.ID, stack.EndpointID))

	assert.Equal(t, http.StatusConflict, w.Code)
}

func TestStackStart_ErrorStack_ReturnsConflict(t *testing.T) {
	t.Parallel()
	h, stack := newStackStartStatusHandler(t, portainer.StackStatusError)

	w := httptest.NewRecorder()
	h.ServeHTTP(w, stackStartRequest(stack.ID, stack.EndpointID))

	assert.Equal(t, http.StatusConflict, w.Code)
}

func TestStackStart_StatusIsHiddenWithoutAccess(t *testing.T) {
	t.Parallel()

	const secretMessage = "pull access denied for registry.internal.example/secret-image"

	errorStack := func(endpointID portainer.EndpointID) *portainer.Stack {
		stack := newStartableStack(endpointID)
		stack.Status = portainer.StackStatusError
		stack.DeploymentStatus = []portainer.StackDeploymentStatus{{Status: portainer.StackStatusError, Message: secretMessage}}

		return stack
	}

	owner := &portainer.User{ID: 3, Username: "owner", Role: portainer.StandardUserRole}

	testCases := []struct {
		name              string
		createEndpoint    bool
		requestEndpointID portainer.EndpointID
		resourceControl   *portainer.ResourceControl
		expectedStatus    int
	}{
		{
			name:              "stack owned by another user",
			createEndpoint:    true,
			requestEndpointID: 1,
			resourceControl: &portainer.ResourceControl{
				ResourceID:   stackutils.ResourceControlID(1, "test-stack"),
				Type:         portainer.StackResourceControl,
				UserAccesses: []portainer.UserResourceAccess{{UserID: owner.ID, AccessLevel: portainer.ReadWriteAccessLevel}},
			},
			expectedStatus: http.StatusForbidden,
		},
		{
			name:              "stack without resource control",
			createEndpoint:    true,
			requestEndpointID: 1,
			expectedStatus:    http.StatusForbidden,
		},
		{
			name:              "environment that is not the stack's",
			createEndpoint:    true,
			requestEndpointID: 2,
			expectedStatus:    http.StatusForbidden,
		},
		{
			name:              "missing environment",
			requestEndpointID: 1,
			expectedStatus:    http.StatusNotFound,
		},
	}

	for _, tc := range testCases {
		for stackTypeName, stackType := range map[string]portainer.StackType{"compose": portainer.DockerComposeStack, "kubernetes": portainer.KubernetesStack} {
			t.Run(tc.name+"/"+stackTypeName, func(t *testing.T) {
				t.Parallel()
				h, store := newStackStartHandler(t)

				user := &portainer.User{ID: 2, Username: "user", Role: portainer.StandardUserRole}
				require.NoError(t, store.User().Create(user))
				require.NoError(t, store.User().Create(owner))

				if tc.createEndpoint {
					_, err := mockCreateEndpoint(store)
					require.NoError(t, err)
				}

				stack := errorStack(1)
				stack.Type = stackType
				require.NoError(t, store.Stack().Create(stack))

				if tc.resourceControl != nil {
					require.NoError(t, store.ResourceControl().Create(tc.resourceControl))
				}

				deployer := &stubStackDeployer{}
				h.ComposeStackManager = &stubComposeStackManager{}
				h.StackDeployer = deployer

				req := httptest.NewRequest(http.MethodPost, "/stacks/"+strconv.Itoa(int(stack.ID))+"/start?endpointId="+strconv.Itoa(int(tc.requestEndpointID)), nil)
				req = req.WithContext(security.StoreRestrictedRequestContext(req, &security.RestrictedRequestContext{UserID: user.ID, User: user}))

				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)

				require.Equal(t, tc.expectedStatus, w.Code)
				require.NotContains(t, w.Body.String(), secretMessage)
				require.NotContains(t, w.Body.String(), "error state")
				require.NotContains(t, strings.ToLower(w.Body.String()), "kubernetes")
				require.False(t, deployer.composeDeployed)
			})
		}
	}
}

func newStartableStack(endpointID portainer.EndpointID) *portainer.Stack {
	return &portainer.Stack{
		ID:         1,
		EndpointID: endpointID,
		Type:       portainer.DockerComposeStack,
		Name:       "test-stack",
	}
}

func TestStackStart_StartSuccess_StackStatusSetToActive(t *testing.T) {
	t.Parallel()
	h, store := newStackStartHandler(t)
	_, err := mockCreateUser(store)
	require.NoError(t, err)
	endpoint, err := mockCreateEndpoint(store)
	require.NoError(t, err)
	stack := newStartableStack(endpoint.ID)
	require.NoError(t, store.Stack().Create(stack))
	h.ComposeStackManager = &stubComposeStackManager{}
	h.StackDeployer = &stubStackDeployer{}

	w := httptest.NewRecorder()
	h.ServeHTTP(w, stackStartRequest(stack.ID, endpoint.ID))

	require.Equal(t, http.StatusOK, w.Code)
	updated, err := store.Stack().Read(stack.ID)
	require.NoError(t, err)
	assert.Equal(t, portainer.StackStatusActive, updated.Status)
	require.Len(t, updated.DeploymentStatus, 1)
	assert.Equal(t, portainer.StackStatusActive, updated.DeploymentStatus[0].Status)
}

func TestStackStart_StartFailure_StackStatusSetToError(t *testing.T) {
	t.Parallel()
	deployErr := errors.New("failed to pull image nginx:999")
	h, store := newStackStartHandler(t)
	_, err := mockCreateUser(store)
	require.NoError(t, err)
	endpoint, err := mockCreateEndpoint(store)
	require.NoError(t, err)
	stack := newStartableStack(endpoint.ID)
	require.NoError(t, store.Stack().Create(stack))
	h.ComposeStackManager = &stubComposeStackManager{}
	h.StackDeployer = &stubStackDeployer{deployErr: deployErr}

	w := httptest.NewRecorder()
	h.ServeHTTP(w, stackStartRequest(stack.ID, endpoint.ID))

	require.Equal(t, http.StatusInternalServerError, w.Code)
	updated, err := store.Stack().Read(stack.ID)
	require.NoError(t, err)
	assert.Equal(t, portainer.StackStatusError, updated.Status)
	require.Len(t, updated.DeploymentStatus, 1)
	lastEntry := updated.DeploymentStatus[0]
	assert.Equal(t, portainer.StackStatusError, lastEntry.Status)
	assert.Equal(t, deployErr.Error(), lastEntry.Message)
}

func TestStackStart_DeploysResolvedSecretsAndStoresRedactedErrors(t *testing.T) {
	t.Parallel()
	h, store := newStackStartHandler(t)
	_, err := mockCreateUser(store)
	require.NoError(t, err)
	endpoint, err := mockCreateEndpoint(store)
	require.NoError(t, err)

	storedEnv := []portainer.Pair{{Name: "MODE", Value: "safe"}}
	mappings := []portainer.StackSecretMapping{{SourceID: 1, Path: "secret/app"}}
	stack := newStartableStack(endpoint.ID)
	stack.Env = storedEnv
	stack.SecretMappings = mappings
	require.NoError(t, store.Stack().Create(stack))

	deployer := &stubStackDeployer{
		secretEnv: []portainer.Pair{{Name: "TOKEN", Value: "vault-secret-value"}},
		deployErr: errors.New(`services.web.cpus: invalid value "vault-secret-value"`),
	}
	h.ComposeStackManager = &stubComposeStackManager{}
	h.StackDeployer = deployer

	w := httptest.NewRecorder()
	h.ServeHTTP(w, stackStartRequest(stack.ID, endpoint.ID))

	require.Equal(t, http.StatusInternalServerError, w.Code)
	require.NotContains(t, w.Body.String(), "vault-secret-value")

	require.NotNil(t, deployer.deployedStack)
	assert.Contains(t, deployer.deployedStack.Env, portainer.Pair{Name: "TOKEN", Value: "vault-secret-value"})

	updated, err := store.Stack().Read(stack.ID)
	require.NoError(t, err)
	assert.Equal(t, storedEnv, updated.Env)
	assert.Equal(t, mappings, updated.SecretMappings)
	require.Len(t, updated.DeploymentStatus, 1)
	assert.NotContains(t, updated.DeploymentStatus[0].Message, "vault-secret-value")
	assert.Contains(t, updated.DeploymentStatus[0].Message, "[redacted]")
}

func TestStackStart_NonAdminRestrictedCompose_IsRejectedWithoutErrorStatus(t *testing.T) {
	t.Parallel()
	h, store := newStackStartHandler(t)

	fileService, err := filesystem.NewService(t.TempDir(), "")
	require.NoError(t, err)

	h.FileService = fileService

	user := &portainer.User{ID: 2, Username: "user", Role: portainer.StandardUserRole}
	err = store.User().Create(user)
	require.NoError(t, err)

	endpoint := &portainer.Endpoint{ID: 1, Name: "testEndpoint", SecuritySettings: portainer.EndpointSecuritySettings{AllowStackManagementForRegularUsers: true}}
	err = store.Endpoint().Create(endpoint)
	require.NoError(t, err)

	projectPath := t.TempDir()
	err = os.WriteFile(filesystem.JoinPaths(projectPath, "docker-compose.yml"), []byte("services:\n  web:\n    image: alpine\n    volumes:\n      - /:/host\n"), 0o600)
	require.NoError(t, err)

	stack := newStartableStack(endpoint.ID)
	stack.ProjectPath = projectPath
	stack.EntryPoint = "docker-compose.yml"
	stack.Status = portainer.StackStatusInactive
	err = store.Stack().Create(stack)
	require.NoError(t, err)

	err = store.ResourceControl().Create(&portainer.ResourceControl{ResourceID: stackutils.ResourceControlID(endpoint.ID, stack.Name), Type: portainer.StackResourceControl, Public: true})
	require.NoError(t, err)

	deployer := &stubStackDeployer{}
	h.ComposeStackManager = &stubComposeStackManager{}
	h.StackDeployer = deployer

	req := httptest.NewRequest(http.MethodPost, "/stacks/"+strconv.Itoa(int(stack.ID))+"/start?endpointId="+strconv.Itoa(int(endpoint.ID)), nil)
	req = req.WithContext(security.StoreRestrictedRequestContext(req, &security.RestrictedRequestContext{UserID: user.ID, User: user}))

	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	require.Equal(t, http.StatusForbidden, w.Code)
	require.False(t, deployer.composeDeployed, "a restricted compose file must not reach the deployer")

	updated, err := store.Stack().Read(stack.ID)
	require.NoError(t, err)
	require.Equal(t, portainer.StackStatusInactive, updated.Status, "a preflight rejection must not flag the stack as errored")
	require.Empty(t, updated.DeploymentStatus)
}

func TestStackStart_KubernetesStack_ReturnsBadRequest(t *testing.T) {
	t.Parallel()
	h, stack := newStackStartStatusHandler(t, portainer.StackStatusInactive)
	stack.Type = portainer.KubernetesStack
	require.NoError(t, h.DataStore.Stack().Update(stack.ID, stack))

	w := httptest.NewRecorder()
	h.ServeHTTP(w, stackStartRequest(stack.ID, stack.EndpointID))

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

type staticAllowListService struct {
	parsed portainer.ParsedAllowList
}

func (s *staticAllowListService) ReadParsed(portainer.AllowListKey) (*portainer.ParsedAllowList, error) {
	return &s.parsed, nil
}

// Not parallel: it turns on the process-wide SSRF policy.
func TestStackStart_BlockedComposeURL_IsRejected(t *testing.T) {
	err := ssrf.Configure(&staticAllowListService{parsed: portainer.ParsedAllowList{Mode: portainer.SSRFModeEnforce}})
	require.NoError(t, err)
	t.Cleanup(func() {
		err := ssrf.Configure(&staticAllowListService{})
		require.NoError(t, err)
	})

	h, store := newStackStartHandler(t)

	fileService, err := filesystem.NewService(t.TempDir(), "")
	require.NoError(t, err)
	h.FileService = fileService

	_, err = mockCreateUser(store)
	require.NoError(t, err)
	endpoint, err := mockCreateEndpoint(store)
	require.NoError(t, err)

	projectPath := t.TempDir()
	err = os.WriteFile(filesystem.JoinPaths(projectPath, "docker-compose.yml"), []byte("services:\n  web:\n    build:\n      context: http://169.254.169.254/repo.tar.gz\n"), 0o600)
	require.NoError(t, err)

	stack := newStartableStack(endpoint.ID)
	stack.ProjectPath = projectPath
	stack.EntryPoint = "docker-compose.yml"
	stack.Status = portainer.StackStatusInactive
	require.NoError(t, store.Stack().Create(stack))

	deployer := &stubStackDeployer{}
	h.ComposeStackManager = &stubComposeStackManager{}
	h.StackDeployer = deployer

	w := httptest.NewRecorder()
	h.ServeHTTP(w, stackStartRequest(stack.ID, endpoint.ID))

	require.Equal(t, http.StatusForbidden, w.Code)
	require.False(t, deployer.composeDeployed, "a blocked compose URL must not reach the deployer")

	updated, err := store.Stack().Read(stack.ID)
	require.NoError(t, err)
	require.Equal(t, portainer.StackStatusInactive, updated.Status)
	require.Empty(t, updated.DeploymentStatus)
}
