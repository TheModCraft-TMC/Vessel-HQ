package stacks

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices/source"
	"github.com/portainer/portainer/api/datastore"
	"github.com/portainer/portainer/api/http/security"
	"github.com/portainer/portainer/api/internal/testhelpers"
	"github.com/portainer/portainer/api/stacks/stackutils"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"

	"github.com/segmentio/encoding/json"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func createTestVaultSource(t *testing.T, store *datastore.Store, src portainer.Source) portainer.SourceID {
	t.Helper()

	src.Type = portainer.SourceTypeVault
	src.Vault = &portainer.VaultConfig{Address: "https://vault.example.test", KVVersion: 2}
	require.NoError(t, store.Source().Create(source.InsecureNewAdminContext(), &src))

	return src.ID
}

func standardUserRequest(t *testing.T, user *portainer.User, url string, payload any) *http.Request {
	t.Helper()

	body, err := json.Marshal(payload)
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, url, bytes.NewReader(body))

	return req.WithContext(security.StoreRestrictedRequestContext(req, &security.RestrictedRequestContext{
		UserID:          user.ID,
		User:            user,
		UserMemberships: []portainer.TeamMembership{},
	}))
}

// Every create route refuses a mapping to a Vault source the user may not read, before anything
// is saved or deployed
func TestCreateStack_RefusesUnreadableSecretSource(t *testing.T) {
	t.Parallel()

	type createFunc func(h *Handler, w http.ResponseWriter, r *http.Request, endpoint *portainer.Endpoint, userID portainer.UserID) *httperror.HandlerError

	routes := map[string]createFunc{
		"compose string":    (*Handler).createComposeStackFromFileContent,
		"compose git":       (*Handler).createComposeStackFromGitRepository,
		"swarm string":      (*Handler).createSwarmStackFromFileContent,
		"swarm git":         (*Handler).createSwarmStackFromGitRepository,
		"kubernetes string": (*Handler).createKubernetesStackFromFileContent,
		"kubernetes git":    (*Handler).createKubernetesStackFromGitRepository,
	}

	for name, create := range routes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, store := datastore.MustNewTestStore(t, true, false)

			user := &portainer.User{ID: 2, Username: "standard", Role: portainer.StandardUserRole}
			require.NoError(t, store.User().Create(user))

			private := createTestVaultSource(t, store, portainer.Source{Name: "private"})

			endpoint := &portainer.Endpoint{ID: 1, Name: "local", Type: portainer.KubernetesLocalEnvironment}
			if !strings.HasPrefix(name, "kubernetes") {
				endpoint.Type = portainer.DockerEnvironment
			}
			require.NoError(t, store.Endpoint().Create(endpoint))

			h := NewHandler(testhelpers.NewTestRequestBouncer(), nil)
			h.DataStore = store

			payload := map[string]any{
				"Name":                    "app",
				"StackName":               "app",
				"SwarmID":                 "swarm",
				"Namespace":               "default",
				"StackFileContent":        "services: {}",
				"ComposeFile":             "docker-compose.yml",
				"ManifestFile":            "app.yml",
				"RepositoryURL":           "https://example.test/repo.git",
				"RepositoryReferenceName": "refs/heads/main",
				"SecretMappings": []portainer.StackSecretMapping{
					{Name: "TOKEN", SourceID: private, Path: "kv/app", Key: "token"},
				},
			}

			w := httptest.NewRecorder()
			httpErr := create(h, w, standardUserRequest(t, user, "/stacks/create", payload), endpoint, user.ID)

			require.NotNil(t, httpErr)
			assert.Equal(t, http.StatusForbidden, httpErr.StatusCode, httpErr.Message)

			stacks, err := store.Stack().ReadAll()
			require.NoError(t, err)
			assert.Empty(t, stacks)
		})
	}
}

func setupSecretMappingGitStack(t *testing.T) (*Handler, *datastore.Store, *portainer.Stack, *portainer.Endpoint, *portainer.User) {
	t.Helper()

	handler, store, stack, endpoint, _ := setupStackUpdateGitRelativePathTest(t)

	user := &portainer.User{ID: 2, Username: "standard", Role: portainer.StandardUserRole}
	require.NoError(t, store.User().Create(user))

	// The standard user may manage the stack and read its Git source
	endpoint.SecuritySettings.AllowStackManagementForRegularUsers = true
	require.NoError(t, store.Endpoint().UpdateEndpoint(endpoint.ID, endpoint))

	// A second environment the stack can be migrated to
	target := &portainer.Endpoint{ID: 124, Name: "target", Type: portainer.DockerEnvironment}
	target.SecuritySettings.AllowStackManagementForRegularUsers = true
	require.NoError(t, store.Endpoint().Create(target))

	rc, err := store.ResourceControl().ResourceControlByResourceIDAndType(stackutils.ResourceControlID(stack.EndpointID, stack.Name), portainer.StackResourceControl)
	require.NoError(t, err)
	rc.UserAccesses = []portainer.UserResourceAccess{{UserID: user.ID, AccessLevel: portainer.ReadWriteAccessLevel}}
	require.NoError(t, store.ResourceControl().Update(rc.ID, rc))

	wf, err := store.Workflow().Read(stack.WorkflowID)
	require.NoError(t, err)
	gitSrc, err := store.Source().Read(source.InsecureNewAdminContext(), wf.Artifacts[0].Files[0].SourceID)
	require.NoError(t, err)
	gitSrc.Public = true
	gitSrc.AdministratorsOnly = false
	require.NoError(t, store.Source().Update(source.InsecureNewAdminContext(), gitSrc.ID, gitSrc))

	return handler, store, stack, endpoint, user
}

func TestStackUpdateGit_SecretMappingAccess(t *testing.T) {
	t.Parallel()

	updatePayload := func(mappings []portainer.StackSecretMapping) map[string]any {
		return map[string]any{
			"ConfigFilePath":          "docker-compose.yml",
			"RepositoryReferenceName": "refs/heads/main",
			"SecretMappings":          mappings,
		}
	}

	t.Run("refuses a source the user may not read", func(t *testing.T) {
		t.Parallel()
		handler, store, stack, endpoint, user := setupSecretMappingGitStack(t)
		private := createTestVaultSource(t, store, portainer.Source{Name: "private"})

		mappings := []portainer.StackSecretMapping{{Name: "TOKEN", SourceID: private, Path: "kv/app", Key: "token"}}
		rr := serveStackUpdateGit(t, handler, stack, endpoint, user, updatePayload(mappings))

		require.Equal(t, http.StatusForbidden, rr.Code, rr.Body.String())
		updated, err := store.Stack().Read(stack.ID)
		require.NoError(t, err)
		assert.Empty(t, updated.SecretMappings)
	})

	t.Run("accepts a source shared with the user", func(t *testing.T) {
		t.Parallel()
		handler, store, stack, endpoint, user := setupSecretMappingGitStack(t)
		shared := createTestVaultSource(t, store, portainer.Source{Name: "shared", UserAccesses: []portainer.UserID{user.ID}})

		mappings := []portainer.StackSecretMapping{{Name: "TOKEN", SourceID: shared, Path: "kv/app", Key: "token"}}
		rr := serveStackUpdateGit(t, handler, stack, endpoint, user, updatePayload(mappings))

		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		updated, err := store.Stack().Read(stack.ID)
		require.NoError(t, err)
		assert.Equal(t, mappings, updated.SecretMappings)
	})

	t.Run("refuses a stored mapping the user may not read", func(t *testing.T) {
		t.Parallel()
		handler, store, stack, endpoint, user := setupSecretMappingGitStack(t)
		private := createTestVaultSource(t, store, portainer.Source{Name: "private"})

		// An administrator set the mapping up; the editor may change where the stack's files
		// come from, so keeping it would let them read the value
		stored := []portainer.StackSecretMapping{{Name: "TOKEN", SourceID: private, Path: "kv/app", Key: "token"}}
		stack.SecretMappings = stored
		require.NoError(t, store.Stack().Update(stack.ID, stack))

		payload := updatePayload(stored)
		payload["RepositoryURL"] = "https://example.test/other.git"
		rr := serveStackUpdateGit(t, handler, stack, endpoint, user, payload)
		require.Equal(t, http.StatusForbidden, rr.Code, rr.Body.String())

		updated, err := store.Stack().Read(stack.ID)
		require.NoError(t, err)
		assert.Equal(t, stored, updated.SecretMappings)
	})
}

func TestStackUpdateGit_RefusesDroppingAnUnreadableMapping(t *testing.T) {
	t.Parallel()
	handler, store, stack, endpoint, user := setupSecretMappingGitStack(t)
	private := createTestVaultSource(t, store, portainer.Source{Name: "private"})

	// Dropping the mapping while changing the repository would let a stale copy of the stack,
	// written by a concurrent operation, bring it back with the new repository
	stored := []portainer.StackSecretMapping{{Name: "TOKEN", SourceID: private, Path: "kv/app", Key: "token"}}
	stack.SecretMappings = stored
	require.NoError(t, store.Stack().Update(stack.ID, stack))

	rr := serveStackUpdateGit(t, handler, stack, endpoint, user, map[string]any{
		"ConfigFilePath":          "docker-compose.yml",
		"RepositoryReferenceName": "refs/heads/main",
		"RepositoryURL":           "https://example.test/other.git",
		"SecretMappings":          []portainer.StackSecretMapping{},
	})
	require.Equal(t, http.StatusForbidden, rr.Code, rr.Body.String())

	updated, err := store.Stack().Read(stack.ID)
	require.NoError(t, err)
	assert.Equal(t, stored, updated.SecretMappings)
}

// File updates, Git redeploys and migrations change what or where the stack deploys, so they
// need access to every Vault source the stack maps
func TestStackChanges_RefuseUnreadableStoredSecretSource(t *testing.T) {
	t.Parallel()

	routes := map[string]struct {
		method, path string
		payload      map[string]any
	}{
		"file update":  {method: http.MethodPut, path: "", payload: map[string]any{"StackFileContent": "services: {}"}},
		"git redeploy": {method: http.MethodPut, path: "/git/redeploy", payload: map[string]any{"RepositoryReferenceName": "refs/heads/other"}},
		"migrate":      {method: http.MethodPost, path: "/migrate", payload: map[string]any{"EndpointID": 124, "Name": "moved"}},
	}

	for name, route := range routes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			handler, store, stack, endpoint, user := setupSecretMappingGitStack(t)
			private := createTestVaultSource(t, store, portainer.Source{Name: "private"})

			stack.SecretMappings = []portainer.StackSecretMapping{{Name: "TOKEN", SourceID: private, Path: "kv/app", Key: "token"}}
			require.NoError(t, store.Stack().Update(stack.ID, stack))

			url := "/stacks/" + strconv.Itoa(int(stack.ID)) + route.path + "?endpointId=" + strconv.Itoa(int(endpoint.ID))
			req := standardUserRequest(t, user, url, route.payload)
			req.Method = route.method

			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)

			require.Equal(t, http.StatusForbidden, rr.Code, rr.Body.String())
			assert.Contains(t, rr.Body.String(), "secret source")

			updated, err := store.Stack().Read(stack.ID)
			require.NoError(t, err)
			assert.Equal(t, portainer.StackStatus(0), updated.Status, "no deployment started")
			assert.Equal(t, endpoint.ID, updated.EndpointID, "the stack did not move")
			assert.Equal(t, stack.Name, updated.Name)
			assert.Zero(t, updated.UpdateDate, "nothing was saved")
		})
	}
}
