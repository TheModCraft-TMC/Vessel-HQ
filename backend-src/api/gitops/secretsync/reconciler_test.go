package secretsync

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/dataservices/source"
	"github.com/portainer/portainer/api/datastore"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeVault serves a KV v2 mount "kv" and a KV v1 mount "kv1"
type fakeVault struct {
	mu sync.Mutex
	// versions of KV v2 secrets by path below the mount; values of every secret
	versions map[string]int
	deleted  map[string]bool
	values   map[string]map[string]string
	// status answers every request for a path below the mount with this code
	status map[string]int
	// metadataStatus answers only metadata reads with this code
	metadataStatus int
	dataReads      int
	metadataReads  int
}

func newFakeVault(t *testing.T) (*fakeVault, string) {
	t.Helper()

	v := &fakeVault{versions: map[string]int{}, deleted: map[string]bool{}, values: map[string]map[string]string{}, status: map[string]int{}}
	server := httptest.NewServer(http.HandlerFunc(v.serve))
	t.Cleanup(server.Close)

	return v, server.URL
}

func (v *fakeVault) set(path string, version int, values map[string]string) {
	v.mu.Lock()
	defer v.mu.Unlock()

	v.versions[path] = version
	v.values[path] = values
}

func (v *fakeVault) setStatus(path string, code int) {
	v.mu.Lock()
	defer v.mu.Unlock()

	if code == 0 {
		delete(v.status, path)
		return
	}
	v.status[path] = code
}

func (v *fakeVault) reads() (data, metadata int) {
	v.mu.Lock()
	defer v.mu.Unlock()

	return v.dataReads, v.metadataReads
}

func (v *fakeVault) serve(w http.ResponseWriter, r *http.Request) {
	v.mu.Lock()
	defer v.mu.Unlock()

	p := strings.TrimPrefix(r.URL.Path, "/v1/")
	mount, rest, _ := strings.Cut(p, "/")
	kind := ""
	if mount == "kv" {
		kind, rest, _ = strings.Cut(rest, "/")
	}

	if code, ok := v.status[rest]; ok {
		w.WriteHeader(code)
		return
	}

	list := r.Method == "LIST" || r.URL.Query().Get("list") == "true"
	switch {
	case list:
		keys := []string{}
		for name := range v.values {
			if child, ok := strings.CutPrefix(name, rest+"/"); ok && !strings.Contains(child, "/") {
				keys = append(keys, child)
			}
		}
		if len(keys) == 0 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		writeJSON(w, map[string]any{"data": map[string]any{"keys": keys}})
	case mount == "kv" && kind == "metadata":
		v.metadataReads++
		if v.metadataStatus != 0 {
			w.WriteHeader(v.metadataStatus)
			return
		}
		version, ok := v.versions[rest]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		deletion := ""
		if v.deleted[rest] {
			deletion = "2026-12-26T10:00:00Z"
		}
		writeJSON(w, map[string]any{"data": map[string]any{
			"current_version": version,
			"versions":        map[string]any{strconv.Itoa(version): map[string]any{"deletion_time": deletion, "destroyed": false}},
		}})
	case mount == "kv" && kind == "data":
		v.dataReads++
		values, ok := v.values[rest]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		writeJSON(w, map[string]any{"data": map[string]any{"data": values, "metadata": map[string]any{"version": v.versions[rest]}}})
	case mount == "kv1":
		v.dataReads++
		values, ok := v.values[rest]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		writeJSON(w, map[string]any{"data": values})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func writeJSON(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

type fixture struct {
	t      *testing.T
	store  *datastore.Store
	vault  *fakeVault
	r      *Reconciler
	clock  time.Time
	source portainer.SourceID
	kv1    portainer.SourceID
}

const testInterval = 5 * time.Minute

func newFixture(t *testing.T) *fixture {
	t.Helper()

	_, store := datastore.MustNewTestStore(t, false, false)
	vault, address := newFakeVault(t)

	require.NoError(t, store.User().Create(&portainer.User{ID: 1, Username: "admin", Role: portainer.AdministratorRole}))
	require.NoError(t, store.User().Create(&portainer.User{ID: 2, Username: "alice", Role: portainer.StandardUserRole}))

	admin := source.InsecureNewAdminContext()
	kv2 := &portainer.Source{Name: "vault", Type: portainer.SourceTypeVault, UserAccesses: []portainer.UserID{2},
		Vault: &portainer.VaultConfig{Address: address, KVVersion: 2, Authentication: portainer.VaultAuthentication{Method: "token", Token: "test-token"}}}
	require.NoError(t, store.Source().Create(admin, kv2))
	kv1 := &portainer.Source{Name: "vault-v1", Type: portainer.SourceTypeVault, UserAccesses: []portainer.UserID{2},
		Vault: &portainer.VaultConfig{Address: address, KVVersion: 1, Authentication: portainer.VaultAuthentication{Method: "token", Token: "test-token"}}}
	require.NoError(t, store.Source().Create(admin, kv1))

	f := &fixture{t: t, store: store, vault: vault, clock: time.Unix(1_800_000_000, 0), source: kv2.ID, kv1: kv1.ID}
	f.r = NewReconciler(store, testInterval)
	f.r.now = func() time.Time { return f.clock }

	return f
}

func (f *fixture) addStack(id portainer.StackID, mappings ...portainer.StackSecretMapping) *portainer.Stack {
	f.t.Helper()

	stack := &portainer.Stack{ID: id, Name: "app" + strconv.Itoa(int(id)), Type: portainer.DockerComposeStack, CreatedBy: "alice", SecretMappings: mappings}
	require.NoError(f.t, f.store.Stack().Create(stack))

	return stack
}

func (f *fixture) record(id portainer.StackID) *portainer.StackSecretSync {
	f.t.Helper()

	record, err := f.store.StackSecretSync().Read(id)
	require.NoError(f.t, err)

	return record
}

func (f *fixture) path(id portainer.StackID, path string) portainer.StackSecretSyncPath {
	f.t.Helper()

	for _, entry := range f.record(id).Paths {
		if entry.Path == path {
			return entry
		}
	}
	f.t.Fatalf("no entry for %s", path)

	return portainer.StackSecretSyncPath{}
}

func (f *fixture) pass() time.Duration {
	return f.r.runOnce(context.Background())
}

func (f *fixture) advance(d time.Duration) {
	f.clock = f.clock.Add(d)
}

func mapping(sourceID portainer.SourceID, path, key string) portainer.StackSecretMapping {
	return portainer.StackSecretMapping{Name: strings.ToUpper(key), SourceID: sourceID, Path: path, Key: key}
}

func TestReconciler_FirstCheckThenRotation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	f.vault.set("app", 1, map[string]string{"password": "first-secret", "api": "k"})
	f.vault.set("shared/a", 3, map[string]string{"v": "a"})
	f.vault.set("shared/b", 7, map[string]string{"v": "b"})
	f.addStack(1, mapping(f.source, "kv/app", "password"), mapping(f.source, "/kv/app/", "api"), portainer.StackSecretMapping{SourceID: f.source, Path: "kv/shared"})

	next := f.pass()
	assert.Equal(t, testInterval, next)

	record := f.record(1)
	require.Len(t, record.Paths, 2, "mappings that share a path share an entry")
	app := f.path(1, "kv/app")
	assert.Equal(t, portainer.StackSecretSyncSynced, app.State)
	assert.Equal(t, portainer.StackSecretSyncBaselineFirstCheck, app.Baseline)
	assert.Equal(t, map[string]int{"kv/app": 1}, app.DeployedVersions)
	assert.Equal(t, map[string]int{"kv/shared/a": 3, "kv/shared/b": 7}, f.path(1, "kv/shared").ObservedVersions)
	assert.Equal(t, f.clock.Add(testInterval).Unix(), record.NextCheckAt)

	data, _ := f.vault.reads()
	assert.Zero(t, data, "KV v2 checks read metadata, never values")

	// Not due yet: nothing is read
	_, metadataBefore := f.vault.reads()
	f.advance(time.Minute)
	f.pass()
	_, metadataAfter := f.vault.reads()
	assert.Equal(t, metadataBefore, metadataAfter)

	// Rotation shows within one interval; the unchanged folder stays synced
	f.vault.set("app", 2, map[string]string{"password": "second-secret", "api": "k"})
	f.advance(testInterval)
	f.pass()

	app = f.path(1, "kv/app")
	assert.Equal(t, portainer.StackSecretSyncChanged, app.State)
	assert.Equal(t, map[string]int{"kv/app": 1}, app.DeployedVersions)
	assert.Equal(t, map[string]int{"kv/app": 2}, app.ObservedVersions)
	assert.Equal(t, portainer.StackSecretSyncSynced, f.path(1, "kv/shared").State)

	// A secret added to the folder is a change too
	f.vault.set("shared/c", 1, map[string]string{"v": "c"})
	f.advance(testInterval)
	f.pass()
	assert.Equal(t, portainer.StackSecretSyncChanged, f.path(1, "kv/shared").State)
}

func TestReconciler_DeploymentSetsBaseline(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	f.vault.set("app", 1, map[string]string{"password": "p1"})
	f.addStack(1, mapping(f.source, "kv/app", "password"))
	f.pass()

	f.vault.set("app", 2, map[string]string{"password": "p2"})
	f.advance(testInterval)
	f.pass()
	require.Equal(t, portainer.StackSecretSyncChanged, f.path(1, "kv/app").State)

	// The redeploy read version 2
	f.r.RecordDeployed(1, []portainer.StackSecretVersions{{SourceID: f.source, Path: "kv/app", Versions: map[string]int{"kv/app": 2}}})
	assert.Equal(t, portainer.StackSecretSyncChanged, f.path(1, "kv/app").State, "recording only queues: deployments never write to the database")
	f.r.flushDeploys()
	app := f.path(1, "kv/app")
	assert.Equal(t, portainer.StackSecretSyncSynced, app.State)
	assert.Equal(t, portainer.StackSecretSyncBaselineDeploy, app.Baseline)

	f.advance(testInterval)
	f.pass()
	assert.Equal(t, portainer.StackSecretSyncSynced, f.path(1, "kv/app").State)

	// A deployment of a stack that is gone records nothing
	f.r.RecordDeployed(99, []portainer.StackSecretVersions{{SourceID: f.source, Path: "kv/app", Versions: map[string]int{"kv/app": 2}}})
	f.r.flushDeploys()
	_, err := f.store.StackSecretSync().Read(99)
	assert.True(t, f.store.IsErrObjectNotFound(err))
}

func TestReconciler_OutageKeepsLastGoodStateAndBacksOff(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	f.vault.set("app", 1, map[string]string{"password": "p1"})
	f.addStack(1, mapping(f.source, "kv/app", "password"))
	f.pass()

	f.vault.setStatus("app", http.StatusServiceUnavailable)
	for failures, base := range []time.Duration{15 * time.Second, 30 * time.Second, 60 * time.Second} {
		f.advance(testInterval)
		f.pass()

		record := f.record(1)
		app := f.path(1, "kv/app")
		assert.Equal(t, portainer.StackSecretSyncError, app.State)
		assert.Contains(t, app.Error, "503")
		assert.Equal(t, map[string]int{"kv/app": 1}, app.ObservedVersions, "an outage keeps what the last good check saw")
		assert.Equal(t, map[string]int{"kv/app": 1}, app.DeployedVersions)
		assert.Equal(t, failures+1, record.Failures)

		wait := time.Unix(record.NextCheckAt, 0).Sub(f.clock)
		assert.GreaterOrEqual(t, wait, time.Duration(float64(base)*0.8)-time.Second)
		assert.LessOrEqual(t, wait, time.Duration(float64(base)*1.2))
	}

	f.vault.setStatus("app", 0)
	f.advance(testInterval)
	f.pass()
	assert.Equal(t, portainer.StackSecretSyncSynced, f.path(1, "kv/app").State)
	assert.Empty(t, f.path(1, "kv/app").Error)
	assert.Zero(t, f.record(1).Failures)
}

func TestReconciler_Revoked(t *testing.T) {
	t.Parallel()

	for name, setup := range map[string]func(v *fakeVault){
		"403":             func(v *fakeVault) { v.setStatus("app", http.StatusForbidden) },
		"404":             func(v *fakeVault) { v.setStatus("app", http.StatusNotFound) },
		"deleted version": func(v *fakeVault) { v.mu.Lock(); v.deleted["app"] = true; v.mu.Unlock() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)

			f.vault.set("app", 1, map[string]string{"password": "p1"})
			f.addStack(1, mapping(f.source, "kv/app", "password"))
			f.pass()

			setup(f.vault)
			f.advance(testInterval)
			f.pass()

			app := f.path(1, "kv/app")
			assert.Equal(t, portainer.StackSecretSyncRevoked, app.State)
			assert.NotEmpty(t, app.Error)
			assert.Equal(t, map[string]int{"kv/app": 1}, app.ObservedVersions)
			assert.Zero(t, f.record(1).Failures, "a lasting refusal is not retried faster")
		})
	}
}

func TestReconciler_DeniedWhenTheUserLosesAccess(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	f.vault.set("app", 1, map[string]string{"password": "p1"})
	f.addStack(1, mapping(f.source, "kv/app", "password"))
	f.pass()
	require.Equal(t, portainer.StackSecretSyncSynced, f.path(1, "kv/app").State)

	src, err := f.store.Source().Read(source.InsecureNewAdminContext(), f.source)
	require.NoError(t, err)
	src.UserAccesses = nil
	require.NoError(t, f.store.Source().Update(source.InsecureNewAdminContext(), src.ID, src))

	_, metadataBefore := f.vault.reads()
	f.r.NotifySourceChanged(f.source)
	f.advance(time.Second)
	f.pass()

	app := f.path(1, "kv/app")
	assert.Equal(t, portainer.StackSecretSyncDenied, app.State)
	assert.Contains(t, app.Error, "alice")
	_, metadataAfter := f.vault.reads()
	assert.Equal(t, metadataBefore, metadataAfter, "nothing is read from Vault for a denied path")

	// A deleted user is denied too
	f.addStack(2, mapping(f.source, "kv/app", "password"))
	stack, err := f.store.Stack().Read(2)
	require.NoError(t, err)
	stack.UpdatedBy = "bob"
	require.NoError(t, f.store.Stack().Update(2, stack))
	f.pass()
	assert.Equal(t, portainer.StackSecretSyncDenied, f.path(2, "kv/app").State)
	assert.Contains(t, f.path(2, "kv/app").Error, "no longer exists")
}

func TestReconciler_KVv1UsesFingerprintsAndStoresNoValues(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	f.vault.set("legacy", 0, map[string]string{"password": "kv1-first-value"})
	f.addStack(1, mapping(f.kv1, "kv1/legacy", "password"))
	f.pass()

	legacy := f.path(1, "kv1/legacy")
	assert.Equal(t, portainer.StackSecretSyncSynced, legacy.State)
	assert.Equal(t, portainer.StackSecretSyncBaselineFirstCheck, legacy.Baseline)
	assert.Nil(t, legacy.DeployedVersions)

	f.advance(testInterval)
	f.pass()
	assert.Equal(t, portainer.StackSecretSyncSynced, f.path(1, "kv1/legacy").State)

	f.vault.set("legacy", 0, map[string]string{"password": "kv1-second-value"})
	f.advance(testInterval)
	f.pass()
	assert.Equal(t, portainer.StackSecretSyncChanged, f.path(1, "kv1/legacy").State)

	stored, err := json.Marshal(f.record(1))
	require.NoError(t, err)
	assert.NotContains(t, string(stored), "kv1-first-value")
	assert.NotContains(t, string(stored), "kv1-second-value")
}

func TestReconciler_MetadataDeniedFallsBackToValues(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	f.vault.metadataStatus = http.StatusForbidden
	f.vault.set("app", 1, map[string]string{"password": "p1"})
	f.addStack(1, mapping(f.source, "kv/app", "password"))
	f.pass()
	assert.Equal(t, portainer.StackSecretSyncSynced, f.path(1, "kv/app").State)

	f.vault.set("app", 2, map[string]string{"password": "p2"})
	f.advance(testInterval)
	f.pass()
	assert.Equal(t, portainer.StackSecretSyncChanged, f.path(1, "kv/app").State)
}

func TestReconciler_RemovesRecordsOfStacksWithoutMappings(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	f.vault.set("app", 1, map[string]string{"password": "p1"})
	stack := f.addStack(1, mapping(f.source, "kv/app", "password"))
	f.pass()
	f.record(1)

	stack.SecretMappings = nil
	require.NoError(t, f.store.Stack().Update(1, stack))
	f.pass()

	_, err := f.store.StackSecretSync().Read(1)
	assert.True(t, f.store.IsErrObjectNotFound(err))
}

func TestReconciler_MappingAddedIsCheckedAtTheNextPass(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	f.vault.set("app", 1, map[string]string{"password": "p1"})
	f.vault.set("other", 4, map[string]string{"token": "t"})
	stack := f.addStack(1, mapping(f.source, "kv/app", "password"))
	f.pass()

	stack.SecretMappings = append(stack.SecretMappings, mapping(f.source, "kv/other", "token"))
	require.NoError(t, f.store.Stack().Update(1, stack))
	f.advance(time.Second)
	f.pass()

	assert.Equal(t, map[string]int{"kv/other": 4}, f.path(1, "kv/other").ObservedVersions)
}

func TestReconciler_StatusAndSyncNow(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	f.vault.set("app", 1, map[string]string{"password": "p1"})
	stack := f.addStack(1, mapping(f.source, "kv/app", "password"))

	status, err := f.r.SyncNow(context.Background(), 1)
	require.NoError(t, err)
	require.Len(t, status.Paths, 1)
	assert.Equal(t, portainer.StackSecretSyncSynced, status.Paths[0].State)

	// Within the cooldown, Vault is not read again
	_, before := f.vault.reads()
	f.advance(5 * time.Second)
	_, err = f.r.SyncNow(context.Background(), 1)
	require.NoError(t, err)
	_, after := f.vault.reads()
	assert.Equal(t, before, after)

	// A mapping not checked yet shows as pending
	stack.SecretMappings = append(stack.SecretMappings, mapping(f.source, "kv/new", "x"))
	require.NoError(t, f.store.Stack().Update(1, stack))
	tx := f.store
	var got *portainer.StackSecretSync
	require.NoError(t, tx.ViewTx(func(tx dataservices.DataStoreTx) error {
		var err error
		got, err = f.r.Status(tx, stack)
		return err
	}))
	require.Len(t, got.Paths, 2)
	assert.Equal(t, portainer.StackSecretSyncPending, got.Paths[1].State)
}

func TestReconciler_DeploymentDuringACheckWins(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	f.vault.set("app", 1, map[string]string{"password": "p1"})
	f.addStack(1, mapping(f.source, "kv/app", "password"))
	f.pass()

	// The check reads version 1; meanwhile the secret is rotated and a deployment uses version 2
	read := f.r.readVersions
	f.r.readVersions = func(ctx context.Context, config *portainer.VaultConfig, path string) (map[string]int, error) {
		versions, err := read(ctx, config, path)
		f.r.RecordDeployed(1, []portainer.StackSecretVersions{{SourceID: f.source, Path: "kv/app", Versions: map[string]int{"kv/app": 2}}})
		return versions, err
	}
	f.advance(testInterval)
	f.pass()
	f.r.flushDeploys()

	app := f.path(1, "kv/app")
	assert.Equal(t, portainer.StackSecretSyncSynced, app.State)
	assert.Equal(t, portainer.StackSecretSyncBaselineDeploy, app.Baseline)
	assert.Equal(t, map[string]int{"kv/app": 2}, app.DeployedVersions)
}

func TestReconciler_RecordDeployedDoesNotWaitForACheck(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	f.vault.set("app", 1, map[string]string{"password": "p1"})
	f.addStack(1, mapping(f.source, "kv/app", "password"))

	inCheck := make(chan struct{})
	release := make(chan struct{})
	read := f.r.readVersions
	f.r.readVersions = func(ctx context.Context, config *portainer.VaultConfig, path string) (map[string]int, error) {
		close(inCheck)
		<-release
		return read(ctx, config, path)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		f.pass()
	}()
	<-inCheck

	recorded := make(chan struct{})
	go func() {
		f.r.RecordDeployed(1, []portainer.StackSecretVersions{{SourceID: f.source, Path: "kv/app", Versions: map[string]int{"kv/app": 1}}})
		close(recorded)
	}()

	select {
	case <-recorded:
	case <-time.After(5 * time.Second):
		t.Fatal("RecordDeployed waited for a running check")
	}

	close(release)
	<-done
}
