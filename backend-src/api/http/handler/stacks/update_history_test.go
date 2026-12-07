package stacks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/datastore"
	dockerclient "github.com/portainer/portainer/api/docker/client"
	"github.com/portainer/portainer/api/http/security"
	"github.com/portainer/portainer/api/internal/testhelpers"
	"github.com/portainer/portainer/api/nativeextensions/delivery"
	"github.com/portainer/portainer/api/stacks/updatehistory"
	"github.com/portainer/portainer/pkg/fips"

	"github.com/stretchr/testify/require"
)

type failingStackDeployer struct {
	*testhelpers.TestStackDeployer
}

func (failingStackDeployer) DeployComposeStack(context.Context, *portainer.Stack, *portainer.Endpoint, []portainer.Registry, bool, bool, bool) error {
	return errors.New("manifest unknown")
}

func runRecordedStackUpdate(t *testing.T, stackID portainer.StackID, failing bool) []portainer.ImageUpdateHistoryEntry {
	t.Helper()
	fips.InitFIPS(false)

	stack := &portainer.Stack{ID: stackID, Name: fmt.Sprintf("history-%d", stackID), EntryPoint: "docker-compose.yml", Type: portainer.DockerComposeStack}
	setup := setupUpdateStackInTxTest(t, stack, &updateComposeStackPayload{
		StackFileContent:       "services:\n  web:\n    image: nginx:latest",
		RepullImageAndRedeploy: true,
	})
	setup.handler.UpdateHistory = updatehistory.NewRecorder(t.Context(), setup.store, nil)
	if failing {
		setup.handler.StackDeployer = failingStackDeployer{testhelpers.NewTestStackDeployer()}
	}

	rec := httptest.NewRecorder()
	setup.handler.ServeHTTP(rec, setup.req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var entries []portainer.ImageUpdateHistoryEntry
	require.Eventually(t, func() bool {
		var err error
		entries, err = setup.store.ImageUpdateHistory().ReadByStack(stack.ID)
		return err == nil && len(entries) == 1 && entries[0].Outcome != portainer.ImageUpdateOutcomePending
	}, 5*time.Second, 10*time.Millisecond, "the deployment should record its outcome")

	return entries
}

func TestManualRepullRecordsUpdateHistory(t *testing.T) {
	t.Parallel()

	entries := runRecordedStackUpdate(t, 31, false)
	require.Equal(t, portainer.ImageUpdateTriggerManual, entries[0].Trigger)
	require.Equal(t, portainer.ImageUpdateOutcomeSuccess, entries[0].Outcome)
	require.Equal(t, portainer.UserID(1), entries[0].ActorUserID)
	require.Equal(t, "testuser", entries[0].Actor, "usernames are stored lower case")
}

func TestFailedStackUpdateIsRecordedAsFailed(t *testing.T) {
	t.Parallel()

	entries := runRecordedStackUpdate(t, 32, true)
	require.Equal(t, portainer.ImageUpdateOutcomeFailed, entries[0].Outcome)
	require.NotContains(t, entries[0].Message, "manifest unknown")
}

func TestUpdateTriggerTellsExtensionAndScheduledUpdatesApart(t *testing.T) {
	t.Parallel()

	user := &portainer.User{ID: 4, Username: "ops"}
	req := httptest.NewRequest(http.MethodPut, "/stacks/1", nil)
	req = req.WithContext(security.StoreRestrictedRequestContext(req, &security.RestrictedRequestContext{UserID: user.ID, User: user}))

	trigger, actor := updateTrigger(req)
	require.Equal(t, portainer.ImageUpdateTriggerManual, trigger)
	require.Equal(t, updatehistory.Actor{UserID: 4, Name: "ops"}, actor)

	extension := req.WithContext(delivery.WithAuthorization(req.Context(), delivery.Authorization{UserID: 4}))
	trigger, actor = updateTrigger(extension)
	require.Equal(t, portainer.ImageUpdateTriggerExtension, trigger)
	require.Equal(t, portainer.UserID(4), actor.UserID)

	scheduled := req.WithContext(delivery.WithAuthorization(req.Context(), delivery.Authorization{UserID: 4, AutomationVersion: 2}))
	trigger, _ = updateTrigger(scheduled)
	require.Equal(t, portainer.ImageUpdateTriggerSchedule, trigger)

	trigger, actor = updateTrigger(httptest.NewRequest(http.MethodPut, "/stacks/1", nil))
	require.Equal(t, portainer.ImageUpdateTriggerManual, trigger)
	require.Equal(t, updatehistory.System, actor)
}

func TestStackImageUpdateHistoryIsScopedToReadableStacks(t *testing.T) {
	t.Parallel()

	_, store := datastore.MustNewTestStore(t, false, true)
	_, err := mockCreateUser(store)
	require.NoError(t, err)
	reader := &portainer.User{Username: "unassigned-reader", Role: portainer.StandardUserRole}
	require.NoError(t, store.User().Create(reader))
	endpoint := &portainer.Endpoint{ID: 1, Type: portainer.DockerEnvironment}
	require.NoError(t, store.Endpoint().Create(endpoint))
	require.NoError(t, store.Stack().Create(&portainer.Stack{ID: 1, EndpointID: 1, Name: "demo", Type: portainer.DockerComposeStack}))
	require.NoError(t, store.Stack().Create(&portainer.Stack{ID: 2, EndpointID: 1, Name: "kube", Type: portainer.KubernetesStack}))

	for _, entry := range []portainer.ImageUpdateHistoryEntry{
		{WorkloadKey: "1/demo/web", EnvironmentID: 1, StackID: 1, StackName: "demo", Workload: "web", StartedAt: 10, Outcome: portainer.ImageUpdateOutcomeSuccess},
		{WorkloadKey: "1/demo/db", EnvironmentID: 1, StackID: 1, StackName: "demo", Workload: "db", StartedAt: 20, Outcome: portainer.ImageUpdateOutcomeObserved},
		{WorkloadKey: "1/other/web", StackID: 3, StackName: "other", Workload: "web", StartedAt: 30},
		// Recorded before the stack was migrated from another environment
		{WorkloadKey: "2/demo/web", EnvironmentID: 2, StackID: 1, StackName: "demo", Workload: "web", StartedAt: 40},
	} {
		require.NoError(t, store.ImageUpdateHistory().Create(&entry))
	}

	handler := NewHandler(testhelpers.NewTestRequestBouncer(), nil)
	handler.DataStore = store

	read := func(req *http.Request) (int, []portainer.ImageUpdateHistoryEntry) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		var entries []portainer.ImageUpdateHistoryEntry
		if rec.Code == http.StatusOK {
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &entries))
		}
		return rec.Code, entries
	}

	code, entries := read(mockCreateStackRequestWithSecurityContext(http.MethodGet, "/stacks/1/image_update_history", nil))
	require.Equal(t, http.StatusOK, code)
	require.Len(t, entries, 2)
	require.Equal(t, "db", entries[0].Workload, "newest first")

	code, entries = read(mockCreateStackRequestWithSecurityContext(http.MethodGet, "/stacks/1/image_update_history?workload=web", nil))
	require.Equal(t, http.StatusOK, code)
	require.Len(t, entries, 1)
	require.Equal(t, "web", entries[0].Workload)

	code, _ = read(mockCreateStackRequestWithSecurityContext(http.MethodGet, "/stacks/2/image_update_history", nil))
	require.Equal(t, http.StatusBadRequest, code)

	code, _ = read(mockCreateStackRequestWithSecurityContext(http.MethodGet, "/stacks/9/image_update_history", nil))
	require.Equal(t, http.StatusNotFound, code)

	req := mockCreateStackRequestWithSecurityContext(http.MethodGet, "/stacks/1/image_update_history", bytes.NewReader(nil))
	req = req.WithContext(security.StoreRestrictedRequestContext(req, &security.RestrictedRequestContext{UserID: reader.ID, User: reader}))
	code, _ = read(req)
	require.Equal(t, http.StatusForbidden, code)

	// The environment is authorized before the stack type is revealed
	handler.requestBouncer = denyEnvironmentBouncer{testhelpers.NewTestRequestBouncer()}
	code, _ = read(mockCreateStackRequestWithSecurityContext(http.MethodGet, "/stacks/2/image_update_history", nil))
	require.Equal(t, http.StatusForbidden, code)
}

func TestImageCheckRecordsChangesVesselDidNotStart(t *testing.T) {
	t.Parallel()

	const (
		deployed = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		running  = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)

	_, store := datastore.MustNewTestStore(t, false, true)
	_, err := mockCreateUser(store)
	require.NoError(t, err)
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/_ping":
			w.Header().Set("API-Version", "1.44")
			_, _ = w.Write([]byte("OK"))
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			_, _ = w.Write([]byte(`[{"Id":"c1","Image":"127.0.0.1:1/nginx:1.27","State":"running","Labels":{"com.docker.compose.project":"demo","com.docker.compose.service":"web"}}]`))
		case strings.HasSuffix(r.URL.Path, "/containers/c1/json"):
			// The registry is unreachable: the check reports an error but still reads the running digest
			_, _ = w.Write([]byte(`{"Id":"c1","Image":"sha256:img","Config":{"Image":"127.0.0.1:1/nginx:1.27"}}`))
		case strings.HasSuffix(r.URL.Path, "/images/sha256:img/json"):
			_, _ = w.Write([]byte(`{"Id":"sha256:img","RepoDigests":["127.0.0.1:1/nginx@` + running + `"]}`))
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
	key := updatehistory.StackWorkloadKey(endpoint.ID, "demo", "web")
	require.NoError(t, store.ImageUpdateHistory().Create(&portainer.ImageUpdateHistoryEntry{
		WorkloadKey: key, EnvironmentID: endpoint.ID, StackID: 1, StackName: "demo", Workload: "web", DeployedDigest: deployed,
		Trigger: portainer.ImageUpdateTriggerManual, Outcome: portainer.ImageUpdateOutcomeSuccess, StartedAt: time.Now().Add(-time.Hour).Unix(),
	}))

	handler := NewHandler(testhelpers.NewTestRequestBouncer(), nil)
	handler.DataStore = store
	handler.DockerClientFactory = dockerclient.NewClientFactory(nil, nil)
	handler.UpdateHistory = updatehistory.NewRecorder(t.Context(), store, nil)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, mockCreateStackRequestWithSecurityContext(http.MethodGet, "/stacks/1/images_status", nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	entries, err := store.ImageUpdateHistory().ReadByWorkload(key)
	require.NoError(t, err)
	require.Len(t, entries, 2)
	require.Equal(t, portainer.ImageUpdateTriggerObserved, entries[0].Trigger)
	require.Equal(t, portainer.ImageUpdateOutcomeObserved, entries[0].Outcome)
	require.Equal(t, deployed, entries[0].PreviousDigest)
	require.Equal(t, running, entries[0].DeployedDigest)
	require.Equal(t, "127.0.0.1:1/nginx:1.27", entries[0].Image)

	// Checking again records nothing new
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, mockCreateStackRequestWithSecurityContext(http.MethodGet, "/stacks/1/images_status", nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	entries, err = store.ImageUpdateHistory().ReadByWorkload(key)
	require.NoError(t, err)
	require.Len(t, entries, 2)
}

type denyEnvironmentBouncer struct {
	security.BouncerService
}

func (denyEnvironmentBouncer) AuthorizedEndpointOperation(*http.Request, *portainer.Endpoint) error {
	return errors.New("denied")
}
