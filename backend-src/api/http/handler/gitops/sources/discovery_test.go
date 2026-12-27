package sources

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/datastore"
	gittypes "github.com/portainer/portainer/api/git/types"

	"github.com/gorilla/mux"
	"github.com/segmentio/encoding/json"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type recordingRunner struct {
	mu    sync.Mutex
	calls []portainer.StackDeploymentTrigger
	done  chan struct{}
}

func (r *recordingRunner) Run(_ context.Context, _ portainer.SourceID, trigger portainer.StackDeploymentTrigger) error {
	r.mu.Lock()
	r.calls = append(r.calls, trigger)
	r.mu.Unlock()
	r.done <- struct{}{}

	return nil
}

func (r *recordingRunner) wait(t *testing.T) {
	t.Helper()

	select {
	case <-r.done:
	case <-time.After(5 * time.Second):
		t.Fatal("discovery did not run")
	}
}

func newDiscoverySource(t *testing.T) (dataservices.DataStore, portainer.SourceID) {
	t.Helper()

	_, store := datastore.MustNewTestStore(t, false, true)

	var srcID portainer.SourceID
	require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		src := &portainer.Source{Name: "infra", Type: portainer.SourceTypeGit, Git: &gittypes.GitSource{URL: "https://github.com/org/infra"}}
		require.NoError(t, tx.Source().Create(adminUserContext, src))
		srcID = src.ID

		return tx.User().Create(&portainer.User{ID: 1, Role: portainer.AdministratorRole})
	}))

	return store, srcID
}

func putDiscovery(t *testing.T, h *Handler, srcID portainer.SourceID, payload SourceDiscoveryUpdatePayload) *httptest.ResponseRecorder {
	t.Helper()

	body, err := json.Marshal(payload)
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/gitops/sources/%d/discovery", srcID), bytes.NewReader(body))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, withSecurityContext(req, 1))

	return rr
}

func TestGitSourceUpdateDiscovery(t *testing.T) {
	t.Parallel()

	store, srcID := newDiscoverySource(t)
	h := newTestHandler(t, store)
	runner := &recordingRunner{done: make(chan struct{}, 4)}
	h.Discovery = runner

	rr := putDiscovery(t, h, srcID, SourceDiscoveryUpdatePayload{Enabled: true, ReferenceName: "main"})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	runner.wait(t)

	stored, err := store.Source().Read(adminUserContext, srcID)
	require.NoError(t, err)
	require.NotNil(t, stored.Discovery)
	assert.True(t, stored.Discovery.Enabled)
	assert.Equal(t, "refs/heads/main", stored.Discovery.ReferenceName)
	assert.NotEmpty(t, stored.Discovery.WebhookID)
	webhookID := stored.Discovery.WebhookID

	// A check recorded the branch; changing the branch starts from a new first check
	stored.Discovery.Commit = "c1"
	stored.Discovery.KnownPaths = []string{"apps/web"}
	require.NoError(t, store.Source().Update(adminUserContext, srcID, stored))

	rr = putDiscovery(t, h, srcID, SourceDiscoveryUpdatePayload{Enabled: true, ReferenceName: "refs/heads/release"})
	require.Equal(t, http.StatusOK, rr.Code)
	runner.wait(t)

	stored, err = store.Source().Read(adminUserContext, srcID)
	require.NoError(t, err)
	assert.Empty(t, stored.Discovery.Commit)
	assert.Empty(t, stored.Discovery.KnownPaths)
	assert.Equal(t, webhookID, stored.Discovery.WebhookID, "the webhook URL stays the same")

	rr = putDiscovery(t, h, srcID, SourceDiscoveryUpdatePayload{Enabled: true})
	assert.Equal(t, http.StatusBadRequest, rr.Code, "discovery needs a branch")

	rr = putDiscovery(t, h, srcID, SourceDiscoveryUpdatePayload{Enabled: true, ReferenceName: "main..x"})
	assert.Equal(t, http.StatusBadRequest, rr.Code)

	rr = putDiscovery(t, h, srcID, SourceDiscoveryUpdatePayload{Enabled: false})
	require.Equal(t, http.StatusOK, rr.Code)

	stored, err = store.Source().Read(adminUserContext, srcID)
	require.NoError(t, err)
	assert.False(t, stored.Discovery.Enabled)
	assert.Equal(t, "refs/heads/release", stored.Discovery.ReferenceName, "turning discovery off keeps its branch")
}

func TestDiscoveryWebhook(t *testing.T) {
	t.Parallel()

	store, srcID := newDiscoverySource(t)
	h := newTestHandler(t, store)
	runner := &recordingRunner{done: make(chan struct{}, 4)}
	h.Discovery = runner

	require.Equal(t, http.StatusOK, putDiscovery(t, h, srcID, SourceDiscoveryUpdatePayload{Enabled: true, ReferenceName: "main"}).Code)
	runner.wait(t)

	stored, err := store.Source().Read(adminUserContext, srcID)
	require.NoError(t, err)

	invoke := func(webhookID string) int {
		router := mux.NewRouter()
		router.Handle("/gitops/discovery/webhooks/{webhookID}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := h.DiscoveryWebhook(w, r); err != nil {
				w.WriteHeader(err.StatusCode)
			}
		}))

		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/gitops/discovery/webhooks/"+webhookID, nil))

		return rr.Code
	}

	assert.Equal(t, http.StatusAccepted, invoke(stored.Discovery.WebhookID))
	runner.wait(t)

	assert.Equal(t, http.StatusAccepted, invoke("unknown"), "an unknown webhook answers the same")
	select {
	case <-runner.done:
		t.Fatal("an unknown webhook started a check")
	case <-time.After(100 * time.Millisecond):
	}

	runner.mu.Lock()
	defer runner.mu.Unlock()
	assert.Equal(t, []portainer.StackDeploymentTrigger{portainer.StackDeploymentTriggerManual, portainer.StackDeploymentTriggerWebhook}, runner.calls)
}
