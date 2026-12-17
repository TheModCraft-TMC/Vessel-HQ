package stacks

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/datastore"
	"github.com/portainer/portainer/api/http/security"
	"github.com/portainer/portainer/api/internal/testhelpers"
	"github.com/portainer/portainer/api/stacks/deployhistory"
	"github.com/portainer/portainer/pkg/fips"

	"github.com/stretchr/testify/require"
)

func runHistoryStackUpdate(t *testing.T, stackID portainer.StackID, failing bool) (*datastore.Store, portainer.StackDeployment) {
	t.Helper()
	fips.InitFIPS(false)

	stack := &portainer.Stack{ID: stackID, Name: fmt.Sprintf("deployments-%d", stackID), EntryPoint: "docker-compose.yml", Type: portainer.DockerComposeStack}
	setup := setupUpdateStackInTxTest(t, stack, &updateComposeStackPayload{
		StackFileContent: "services:\n  web:\n    image: nginx:1.28",
	})
	setup.handler.DeployHistory = deployhistory.NewRecorder(setup.store)
	if failing {
		setup.handler.StackDeployer = failingStackDeployer{testhelpers.NewTestStackDeployer()}
	}

	rec := httptest.NewRecorder()
	setup.handler.ServeHTTP(rec, setup.req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var entries []portainer.StackDeployment
	require.Eventually(t, func() bool {
		var err error
		entries, err = setup.store.StackDeployment().ReadByStack(stack.ID)
		return err == nil && len(entries) == 1 && entries[0].Outcome != portainer.StackDeploymentOutcomePending
	}, 5*time.Second, 10*time.Millisecond, "the deployment should record its outcome")

	return setup.store, entries[0]
}

func TestStackUpdateRecordsADeploymentWithTheNewFiles(t *testing.T) {
	t.Parallel()

	store, entry := runHistoryStackUpdate(t, 41, false)
	require.Equal(t, portainer.StackDeploymentActionUpdate, entry.Action)
	require.Equal(t, portainer.StackDeploymentTriggerManual, entry.Trigger)
	require.Equal(t, portainer.StackDeploymentOutcomeSuccess, entry.Outcome)
	require.Equal(t, "testuser", entry.Actor)
	require.True(t, entry.FilesStored)

	files, err := store.StackDeployment().ReadFiles(entry.StackID, entry.FilesHash)
	require.NoError(t, err)
	require.Equal(t, "services:\n  web:\n    image: nginx:1.28", string(files.Files[0].Content))
}

func TestFailedStackUpdateRecordsAFailedDeployment(t *testing.T) {
	t.Parallel()

	_, entry := runHistoryStackUpdate(t, 42, true)
	require.Equal(t, portainer.StackDeploymentOutcomeFailed, entry.Outcome)
	require.NotContains(t, entry.Message, "manifest unknown")
}

func TestStackDeploymentHistoryIsScopedToReadableStacks(t *testing.T) {
	t.Parallel()

	_, store := datastore.MustNewTestStore(t, false, true)
	_, err := mockCreateUser(store)
	require.NoError(t, err)
	reader := &portainer.User{Username: "unassigned-reader", Role: portainer.StandardUserRole}
	require.NoError(t, store.User().Create(reader))
	require.NoError(t, store.Endpoint().Create(&portainer.Endpoint{ID: 1, Type: portainer.DockerEnvironment}))
	require.NoError(t, store.Stack().Create(&portainer.Stack{ID: 1, EndpointID: 1, Name: "demo", Type: portainer.DockerComposeStack}))
	require.NoError(t, store.Stack().Create(&portainer.Stack{ID: 2, EndpointID: 1, Name: "other", Type: portainer.DockerComposeStack}))

	require.NoError(t, store.StackDeployment().SaveFiles(&portainer.StackDeploymentFiles{StackID: 1, FilesHash: "sha256:a", Files: []portainer.StackDeploymentFile{{Path: "docker-compose.yml", Content: []byte("services: {}\n")}}}))
	stored := &portainer.StackDeployment{StackID: 1, EnvironmentID: 1, StartedAt: 10, Outcome: portainer.StackDeploymentOutcomeSuccess, FilesHash: "sha256:a", FilesStored: true}
	// Recorded before the stack was migrated: the history follows the stack
	migrated := &portainer.StackDeployment{StackID: 1, EnvironmentID: 2, StartedAt: 20, Outcome: portainer.StackDeploymentOutcomeFailed}
	require.NoError(t, store.StackDeployment().SaveFiles(&portainer.StackDeploymentFiles{StackID: 1, FilesHash: "sha256:bin", Files: []portainer.StackDeploymentFile{{Path: "blob", Content: []byte{0xff, 0x00}}}}))
	binary := &portainer.StackDeployment{StackID: 1, EnvironmentID: 1, StartedAt: 5, Outcome: portainer.StackDeploymentOutcomeSuccess, FilesHash: "sha256:bin", FilesStored: true}
	require.NoError(t, store.StackDeployment().Create(binary))
	other := &portainer.StackDeployment{StackID: 2, EnvironmentID: 1, StartedAt: 30, Outcome: portainer.StackDeploymentOutcomeSuccess, FilesHash: "sha256:a", FilesStored: true}
	for _, entry := range []*portainer.StackDeployment{stored, migrated, other} {
		require.NoError(t, store.StackDeployment().Create(entry))
	}

	handler := NewHandler(testhelpers.NewTestRequestBouncer(), nil)
	handler.DataStore = store

	serve := func(req *http.Request) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	rec := serve(mockCreateStackRequestWithSecurityContext(http.MethodGet, "/stacks/1/deployment_history", nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var entries []portainer.StackDeployment
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &entries))
	require.Len(t, entries, 3)
	require.Equal(t, migrated.ID, entries[0].ID, "newest first")
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))

	rec = serve(mockCreateStackRequestWithSecurityContext(http.MethodGet, fmt.Sprintf("/stacks/1/deployment_history/%d/files", stored.ID), nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var files stackDeploymentFilesResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &files))
	require.Equal(t, "sha256:a", files.FilesHash)
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	require.Equal(t, []stackDeploymentFile{{Path: "docker-compose.yml", Content: "services: {}\n"}}, files.Files)

	rec = serve(mockCreateStackRequestWithSecurityContext(http.MethodGet, fmt.Sprintf("/stacks/1/deployment_history/%d/files", binary.ID), nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &files))
	require.Equal(t, []stackDeploymentFile{{Path: "blob", Content: "/wA=", Encoding: "base64"}}, files.Files, "bytes that are not UTF-8 stay exact")

	// Another stack's entry is not reachable through this stack, even with the same files
	rec = serve(mockCreateStackRequestWithSecurityContext(http.MethodGet, fmt.Sprintf("/stacks/1/deployment_history/%d/files", other.ID), nil))
	require.Equal(t, http.StatusNotFound, rec.Code)

	rec = serve(mockCreateStackRequestWithSecurityContext(http.MethodGet, fmt.Sprintf("/stacks/1/deployment_history/%d/files", migrated.ID), nil))
	require.Equal(t, http.StatusNotFound, rec.Code, "no copy is stored for this entry")

	rec = serve(mockCreateStackRequestWithSecurityContext(http.MethodGet, "/stacks/9/deployment_history", nil))
	require.Equal(t, http.StatusNotFound, rec.Code)

	for _, path := range []string{"/stacks/1/deployment_history", fmt.Sprintf("/stacks/1/deployment_history/%d/files", stored.ID)} {
		req := mockCreateStackRequestWithSecurityContext(http.MethodGet, path, nil)
		req = req.WithContext(security.StoreRestrictedRequestContext(req, &security.RestrictedRequestContext{UserID: reader.ID, User: reader}))
		require.Equal(t, http.StatusForbidden, serve(req).Code, path)
	}

	handler.requestBouncer = denyEnvironmentBouncer{testhelpers.NewTestRequestBouncer()}
	require.Equal(t, http.StatusForbidden, serve(mockCreateStackRequestWithSecurityContext(http.MethodGet, "/stacks/1/deployment_history", nil)).Code)
}
