package deployments

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/datastore"
	"github.com/portainer/portainer/pkg/fips"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type recordingSecretSync struct {
	mu    sync.Mutex
	calls map[portainer.StackID][]portainer.StackSecretVersions
}

func (r *recordingSecretSync) RecordDeployed(stackID portainer.StackID, versions []portainer.StackSecretVersions) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.calls == nil {
		r.calls = map[portainer.StackID][]portainer.StackSecretVersions{}
	}
	r.calls[stackID] = append(r.calls[stackID], versions...)
}

func newVersionedVaultSource(t *testing.T, store *datastore.Store, kvVersion int) *portainer.Source {
	t.Helper()

	fips.InitFIPS(false)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data := map[string]any{"TOKEN": "secret-token"}
		if kvVersion == 2 {
			data = map[string]any{"data": data, "metadata": map[string]any{"version": 5}}
		}
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"data": data}))
	}))
	t.Cleanup(server.Close)

	src := &portainer.Source{Type: portainer.SourceTypeVault, Vault: &portainer.VaultConfig{
		Address:        server.URL,
		KVVersion:      kvVersion,
		Authentication: portainer.VaultAuthentication{Method: "token", Token: "token-value"},
	}}
	require.NoError(t, store.Source().Create(adminUserContext, src))

	return src
}

func TestComposeDeploy_RecordsDeployedSecretVersionsOnSuccessOnly(t *testing.T) {
	t.Parallel()

	_, store := datastore.MustNewTestStore(t, false, true)
	src := newVersionedVaultSource(t, store, 2)

	stack := &portainer.Stack{
		ID:             7,
		Name:           "app",
		SecretMappings: []portainer.StackSecretMapping{{Name: "TOKEN", SourceID: src.ID, Path: "/secret/app/", Key: "TOKEN"}},
	}
	config, composeManager := newComposeDeploymentConfig(t, store,
		"services:\n  web:\n    image: alpine\n    environment:\n      TOKEN: ${TOKEN}\n", stack)
	recorder := &recordingSecretSync{}
	config.StackDeployer.(*stackDeployer).SetSecretSyncRecorder(recorder)

	composeManager.upErr = func(*portainer.Stack) error { return errors.New("up failed") }
	require.Error(t, config.Deploy(t.Context()))
	assert.Empty(t, recorder.calls, "a failed deployment records nothing")

	composeManager.upErr = nil
	require.NoError(t, config.Deploy(t.Context()))
	assert.Equal(t, []portainer.StackSecretVersions{{SourceID: src.ID, Path: "secret/app", Versions: map[string]int{"secret/app": 5}}}, recorder.calls[7])
	assert.Nil(t, stack.ResolvedSecretVersions, "the stored stack never carries versions")
}

func TestComposeDeploy_RecordsFingerprintForKVv1(t *testing.T) {
	t.Parallel()

	_, store := datastore.MustNewTestStore(t, false, true)
	src := newVersionedVaultSource(t, store, 1)

	stack := &portainer.Stack{
		ID:             8,
		Name:           "app",
		SecretMappings: []portainer.StackSecretMapping{{Name: "TOKEN", SourceID: src.ID, Path: "secret/app", Key: "TOKEN"}},
	}
	config, _ := newComposeDeploymentConfig(t, store,
		"services:\n  web:\n    image: alpine\n    environment:\n      TOKEN: ${TOKEN}\n", stack)
	recorder := &recordingSecretSync{}
	config.StackDeployer.(*stackDeployer).SetSecretSyncRecorder(recorder)

	require.NoError(t, config.Deploy(t.Context()))
	require.Len(t, recorder.calls[8], 1)
	recorded := recorder.calls[8][0]
	assert.Nil(t, recorded.Versions)
	assert.NotEmpty(t, recorded.Fingerprint)
	assert.NotContains(t, recorded.Fingerprint, "secret-token")
}
