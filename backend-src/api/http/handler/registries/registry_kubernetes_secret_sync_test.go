package registries

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/datastore"
	"github.com/portainer/portainer/api/http/security"
	"github.com/portainer/portainer/api/internal/registryutils"
	"github.com/portainer/portainer/api/internal/testhelpers"
	kubecli "github.com/portainer/portainer/api/kubernetes/cli"
	"github.com/portainer/portainer/api/pendingactions/actions"
	"github.com/portainer/portainer/api/pendingactions/handlers"

	"github.com/gorilla/mux"
	"github.com/segmentio/encoding/json"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

const (
	dockerEndpointID  portainer.EndpointID = 1
	onlineEndpointID  portainer.EndpointID = 2
	offlineEndpointID portainer.EndpointID = 3
)

// fakeCluster is a Kubernetes API that can be switched offline
type fakeCluster struct {
	clientset *kfake.Clientset
	offline   atomic.Bool
}

func newFakeCluster(namespaces ...string) *fakeCluster {
	objects := make([]runtime.Object, 0, len(namespaces))
	for _, ns := range namespaces {
		objects = append(objects, &v1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	}

	c := &fakeCluster{clientset: kfake.NewSimpleClientset(objects...)}
	c.clientset.PrependReactor("*", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
		if c.offline.Load() {
			return true, nil, errors.New("dial tcp 192.0.2.10:9001: connect: no route to host")
		}

		return false, nil, nil
	})

	return c
}

// password returns the password in the registry pull secret of the namespace
func (c *fakeCluster) password(t *testing.T, registryID portainer.RegistryID, namespace string) string {
	t.Helper()

	// Read the stored object directly, so this also works while offline
	obj, err := c.clientset.Tracker().Get(v1.SchemeGroupVersion.WithResource("secrets"), namespace, registryutils.RegistrySecretName(registryID))
	require.NoError(t, err)
	secret := obj.(*v1.Secret)

	var config struct {
		Auths map[string]struct {
			Password string `json:"password"`
		} `json:"auths"`
	}
	require.NoError(t, json.Unmarshal(secret.Data[".dockerconfigjson"], &config))

	for _, auth := range config.Auths {
		return auth.Password
	}

	return ""
}

type secretSyncFixture struct {
	handler  *Handler
	store    *datastore.Store
	registry *portainer.Registry
	online   *fakeCluster
	offline  *fakeCluster
}

// newSecretSyncFixture sets up a registry shared by a Docker environment, a
// reachable Kubernetes environment and an unreachable one
func newSecretSyncFixture(t *testing.T) *secretSyncFixture {
	t.Helper()

	_, store := datastore.MustNewTestStore(t, true, false)

	for _, endpoint := range []*portainer.Endpoint{
		{ID: dockerEndpointID, Name: "docker", Type: portainer.AgentOnDockerEnvironment},
		{ID: onlineEndpointID, Name: "cluster-online", Type: portainer.AgentOnKubernetesEnvironment},
		{ID: offlineEndpointID, Name: "cluster-offline", Type: portainer.AgentOnKubernetesEnvironment},
	} {
		require.NoError(t, store.Endpoint().Create(endpoint))
	}

	registry := &portainer.Registry{
		Type:           portainer.DockerHubRegistry,
		Name:           "hub",
		URL:            "docker.io",
		Authentication: true,
		Username:       "user",
		Password:       "old-token",
		RegistryAccesses: portainer.RegistryAccesses{
			dockerEndpointID:  {},
			onlineEndpointID:  {Namespaces: []string{"apps"}},
			offlineEndpointID: {Namespaces: []string{"apps", "jobs"}},
		},
	}
	require.NoError(t, store.Registry().Create(registry))

	online := newFakeCluster("apps")
	offline := newFakeCluster("apps", "jobs")

	// Both clusters start with the old credential
	for _, c := range []*fakeCluster{online, offline} {
		kcl := kubecli.NewTestKubeClient(c.clientset)
		for _, ns := range []string{"apps", "jobs"} {
			require.NoError(t, kcl.CreateRegistrySecret(registry, ns))
		}
	}

	offline.offline.Store(true)

	handler := NewHandler(testhelpers.NewTestRequestBouncer())
	handler.DataStore = store
	handler.K8sClientFactory = kubecli.NewTestClientFactoryWithClients(map[portainer.EndpointID]*kubecli.KubeClient{
		onlineEndpointID:  kubecli.NewTestKubeClient(online.clientset),
		offlineEndpointID: kubecli.NewTestKubeClient(offline.clientset),
	})

	return &secretSyncFixture{handler: handler, store: store, registry: registry, online: online, offline: offline}
}

func (f *secretSyncFixture) serve(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()

	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}

	r := httptest.NewRequest(method, path, reader)
	r = r.WithContext(security.StoreRestrictedRequestContext(r, &security.RestrictedRequestContext{IsAdmin: true, UserID: 1}))
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)

	return w
}

func (f *secretSyncFixture) rotate(t *testing.T, password string) registryResponse {
	t.Helper()

	w := f.serve(t, http.MethodPut, "/registries/"+strconv.Itoa(int(f.registry.ID)), registryUpdatePayload{
		Name:           new(f.registry.Name),
		URL:            new(f.registry.URL),
		Authentication: new(true),
		Username:       new(f.registry.Username),
		Password:       new(password),
	})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var resp registryResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))

	return resp
}

func (f *secretSyncFixture) queuedSyncs(t *testing.T) []portainer.PendingAction {
	t.Helper()

	queued, err := handlers.ListSyncK8sRegistrySecrets(f.store, f.registry.ID)
	require.NoError(t, err)

	return queued
}

func TestRegistryUpdate_OfflineKubernetesEnvironmentDoesNotBlockRotation(t *testing.T) {
	t.Parallel()

	f := newSecretSyncFixture(t)

	resp := f.rotate(t, "new-token")

	// The new credential is saved for every environment
	saved, err := f.store.Registry().Read(f.registry.ID)
	require.NoError(t, err)
	assert.Equal(t, "new-token", saved.Password)
	assert.Empty(t, resp.Password, "the response must not reveal the password")

	// The reachable cluster has it, the unreachable one keeps the old secrets
	assert.Equal(t, "new-token", f.online.password(t, f.registry.ID, "apps"))
	assert.Equal(t, "old-token", f.offline.password(t, f.registry.ID, "apps"))

	require.Len(t, resp.PendingKubernetesSecretSync, 1)
	pending := resp.PendingKubernetesSecretSync[0]
	assert.Equal(t, offlineEndpointID, pending.EndpointID)
	assert.Equal(t, "cluster-offline", pending.EndpointName)
	assert.Equal(t, []string{"apps", "jobs"}, pending.Namespaces)
	assert.True(t, pending.RetriesAutomatically)
	assert.Contains(t, pending.Error, "no route to host")
	assert.Contains(t, pending.Error, "namespaces jobs: not tried", "an unanswered call stops the sync of that environment")

	queued := f.queuedSyncs(t)
	require.Len(t, queued, 1)
	assert.Equal(t, offlineEndpointID, queued[0].EndpointID)

	// A later save that does not touch the credentials still reports it
	w := f.serve(t, http.MethodPut, "/registries/"+strconv.Itoa(int(f.registry.ID)), registryUpdatePayload{Name: new("hub")})
	require.Equal(t, http.StatusOK, w.Code)

	var again registryResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&again))
	require.Len(t, again.PendingKubernetesSecretSync, 1)
	assert.Equal(t, offlineEndpointID, again.PendingKubernetesSecretSync[0].EndpointID)
	assert.Empty(t, again.PendingKubernetesSecretSync[0].Error, "nothing was tried by this save")
}

func TestRegistryUpdate_SlowClusterDoesNotHoldTheRequest(t *testing.T) {
	t.Parallel()

	f := newSecretSyncFixture(t)
	f.offline.offline.Store(false)
	f.handler.secretSyncWait = 100 * time.Millisecond

	release := make(chan struct{})
	f.offline.clientset.PrependReactor("*", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		<-release

		return false, nil, nil
	})

	start := time.Now()
	resp := f.rotate(t, "new-token")
	assert.Less(t, time.Since(start), 5*time.Second)
	close(release)

	assert.Equal(t, "new-token", f.online.password(t, f.registry.ID, "apps"))
	require.Len(t, resp.PendingKubernetesSecretSync, 1)
	assert.Equal(t, offlineEndpointID, resp.PendingKubernetesSecretSync[0].EndpointID)
	assert.Contains(t, resp.PendingKubernetesSecretSync[0].Error, "did not answer in time")

	// The sync goes on in the background and clears the queue when it is done
	require.Eventually(t, func() bool {
		return len(f.queuedSyncs(t)) == 0
	}, 5*time.Second, 20*time.Millisecond)
	assert.Equal(t, "new-token", f.offline.password(t, f.registry.ID, "jobs"))
}

func TestRegistryUpdate_AllReachableLeavesNothingQueued(t *testing.T) {
	t.Parallel()

	f := newSecretSyncFixture(t)
	f.offline.offline.Store(false)

	resp := f.rotate(t, "new-token")

	assert.Empty(t, resp.PendingKubernetesSecretSync)
	assert.Equal(t, "new-token", f.online.password(t, f.registry.ID, "apps"))
	assert.Equal(t, "new-token", f.offline.password(t, f.registry.ID, "jobs"))
	assert.Empty(t, f.queuedSyncs(t))

	// The field is left out when nothing is pending
	w := f.serve(t, http.MethodPut, "/registries/"+strconv.Itoa(int(f.registry.ID)), registryUpdatePayload{Name: new("hub")})
	require.Equal(t, http.StatusOK, w.Code)
	assert.NotContains(t, w.Body.String(), "PendingKubernetesSecretSync")
}

func TestRegistryUpdate_RotatingAgainReplacesTheQueuedSync(t *testing.T) {
	t.Parallel()

	f := newSecretSyncFixture(t)

	f.rotate(t, "token-2")
	first := f.queuedSyncs(t)
	require.Len(t, first, 1)

	f.rotate(t, "token-3")
	second := f.queuedSyncs(t)
	require.Len(t, second, 1)
	assert.NotEqual(t, first[0].ID, second[0].ID, "a new rotation must get a new action, so a runner finishing the old one cannot remove it")
}

func TestRegistryKubernetesSecretSync_Retry(t *testing.T) {
	t.Parallel()

	f := newSecretSyncFixture(t)
	f.rotate(t, "new-token")

	path := "/registries/" + strconv.Itoa(int(f.registry.ID)) + "/kubernetes-secret-sync"

	// Still offline: still pending, with the reason
	w := f.serve(t, http.MethodPost, path, nil)
	require.Equal(t, http.StatusOK, w.Code)

	var pending []kubernetesSecretSync
	require.NoError(t, json.NewDecoder(w.Body).Decode(&pending))
	require.Len(t, pending, 1)
	assert.Contains(t, pending[0].Error, "no route to host")
	assert.Len(t, f.queuedSyncs(t), 1)

	// Back online: the secrets get the saved credential and the queue is empty
	f.offline.offline.Store(false)

	w = f.serve(t, http.MethodPost, path, nil)
	require.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, "[]", w.Body.String())

	assert.Equal(t, "new-token", f.offline.password(t, f.registry.ID, "apps"))
	assert.Equal(t, "new-token", f.offline.password(t, f.registry.ID, "jobs"))
	assert.Empty(t, f.queuedSyncs(t))
}

func TestRegistryKubernetesSecretSync_UnknownRegistry(t *testing.T) {
	t.Parallel()

	f := newSecretSyncFixture(t)

	w := f.serve(t, http.MethodPost, "/registries/99/kubernetes-secret-sync", nil)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestRegistryKubernetesSecretSync_PendingActionRunsWhenReconnected(t *testing.T) {
	t.Parallel()

	f := newSecretSyncFixture(t)
	f.rotate(t, "new-token")

	queued := f.queuedSyncs(t)
	require.Len(t, queued, 1)

	endpoint, err := f.store.Endpoint().Endpoint(offlineEndpointID)
	require.NoError(t, err)

	runner := handlers.NewHandlerSyncK8sRegistrySecrets(f.store, f.handler.K8sClientFactory)

	require.Error(t, runner.Execute(queued[0], endpoint), "an unreachable cluster keeps the action")

	f.offline.offline.Store(false)
	require.NoError(t, runner.Execute(queued[0], endpoint))
	assert.Equal(t, "new-token", f.offline.password(t, f.registry.ID, "jobs"))
}

func TestRegistryInspect_ListsPendingSyncsForAdmins(t *testing.T) {
	t.Parallel()

	f := newSecretSyncFixture(t)
	f.rotate(t, "new-token")

	inspect := func(isAdmin bool) map[string]any {
		r := httptest.NewRequest(http.MethodGet, "/registries/"+strconv.Itoa(int(f.registry.ID)), nil)
		r = mux.SetURLVars(r, map[string]string{"id": strconv.Itoa(int(f.registry.ID))})
		r = r.WithContext(security.StoreRestrictedRequestContext(r, &security.RestrictedRequestContext{IsAdmin: isAdmin, UserID: 1}))
		w := httptest.NewRecorder()

		require.Nil(t, f.handler.registryInspect(w, r))
		require.Equal(t, http.StatusOK, w.Code)

		var body map[string]any
		require.NoError(t, json.NewDecoder(w.Body).Decode(&body))

		return body
	}

	admin := inspect(true)
	pending, ok := admin["PendingKubernetesSecretSync"].([]any)
	require.True(t, ok)
	require.Len(t, pending, 1)
	entry := pending[0].(map[string]any)
	assert.Equal(t, "cluster-offline", entry["EndpointName"])
	assert.NotContains(t, entry, "Error")
	assert.Empty(t, admin["Password"])

	user := inspect(false)
	assert.NotContains(t, user, "PendingKubernetesSecretSync")
}

func TestRegistryDelete_DropsQueuedSyncs(t *testing.T) {
	t.Parallel()

	f := newSecretSyncFixture(t)
	f.rotate(t, "new-token")
	require.Len(t, f.queuedSyncs(t), 1)

	w := f.serve(t, http.MethodDelete, "/registries/"+strconv.Itoa(int(f.registry.ID)), nil)
	require.Equal(t, http.StatusNoContent, w.Code)

	assert.Empty(t, f.queuedSyncs(t))

	// The offline cluster still gets its secrets removed later
	all, err := f.store.PendingActions().ReadAll(func(pa portainer.PendingAction) bool {
		return pa.Action == actions.DeletePortainerK8sRegistrySecrets
	})
	require.NoError(t, err)
	assert.Len(t, all, 1)
}
