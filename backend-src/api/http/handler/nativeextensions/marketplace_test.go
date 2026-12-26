package nativeextensions

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gorilla/mux"
	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/datastore"
	"github.com/portainer/portainer/api/http/security"
	"github.com/portainer/portainer/api/internal/extensiontest"
	domain "github.com/portainer/portainer/api/nativeextensions"
	"github.com/stretchr/testify/require"
)

func versionedFixture(t *testing.T, version string) []byte {
	t.Helper()
	var data bytes.Buffer
	writer := zip.NewWriter(&data)
	manifest := strings.Replace(extensiontest.Manifest, `"version": "0.1.0"`, `"version": "`+version+`"`, 1)
	for _, fixture := range []struct{ name, source string }{{"manifest.json", manifest}, {"ui/index.tsx", extensiontest.Source}} {
		header := &zip.FileHeader{Name: fixture.name, Method: zip.Store}
		header.SetMode(0o644)
		file, err := writer.CreateHeader(header)
		require.NoError(t, err)
		_, err = file.Write([]byte(fixture.source))
		require.NoError(t, err)
	}
	require.NoError(t, writer.Close())
	return data.Bytes()
}

func checksum(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// fakeHub serves catalog.json and the packages under /hub/.
type fakeHub struct {
	*httptest.Server
	catalog  hubCatalog
	packages map[string][]byte
}

func newFakeHub(t *testing.T) *fakeHub {
	hub := &fakeHub{catalog: hubCatalog{SchemaVersion: 1}, packages: map[string][]byte{}}
	hub.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hub/catalog.json" {
			_ = json.NewEncoder(w).Encode(hub.catalog)
			return
		}
		data, ok := hub.packages[strings.TrimPrefix(r.URL.Path, "/hub/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(hub.Close)
	return hub
}

// offer lists version of the fixture extension, served from archive.
func (hub *fakeHub) offer(version, archive string, data []byte) {
	hub.packages[archive] = data
	hub.catalog.Entries = []hubEntry{{ID: "environment-summary", Name: "Environment summary", Version: version, Archive: archive, SHA256: checksum(data)}}
}

func updateTestHandler(t *testing.T, hubURL string) (*Handler, domain.Record) {
	t.Helper()
	_, store := datastore.MustNewTestStore(t, true, false)
	h := &Handler{DataStore: store, FileService: packageFileService{root: t.TempDir()}, HubURL: hubURL}
	bundle, err := domain.InspectPackage(versionedFixture(t, "0.1.0"))
	require.NoError(t, err)
	record := domain.Record{Manifest: bundle.Manifest, Revision: 3, Status: "approved", Grants: bundle.Manifest.Permissions, TrustedNativeUI: true, PackageAvailable: true, ArchiveDigest: bundle.ArchiveDigest}
	require.NoError(t, store.NativeExtension().Create(&record))
	return h, record
}

func adminRequest(method, target, body string) *http.Request {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	return r.WithContext(security.StoreRestrictedRequestContext(r, &security.RestrictedRequestContext{IsAdmin: true, User: &portainer.User{Username: "admin"}}))
}

func checkUpdates(t *testing.T, h *Handler) (ExtensionUpdates, *httptestError) {
	t.Helper()
	w := httptest.NewRecorder()
	if err := h.updates(w, adminRequest(http.MethodGet, "/native-extensions/updates", "")); err != nil {
		return ExtensionUpdates{}, &httptestError{err.StatusCode, err.Message}
	}
	var result ExtensionUpdates
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
	return result, nil
}

type httptestError struct {
	status  int
	message string
}

func runUpdate(t *testing.T, h *Handler, id int, version string) (domain.Record, *httptestError) {
	t.Helper()
	r := adminRequest(http.MethodPost, "/native-extensions/"+strconv.Itoa(id)+"/update", `{"version":"`+version+`"}`)
	r = mux.SetURLVars(r, map[string]string{"id": strconv.Itoa(id)})
	w := httptest.NewRecorder()
	if err := h.update(w, r); err != nil {
		return domain.Record{}, &httptestError{err.StatusCode, err.Message}
	}
	if w.Code != http.StatusOK {
		return domain.Record{}, &httptestError{w.Code, w.Body.String()}
	}
	var record domain.Record
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &record))
	return record, nil
}

func TestUpdatesListsNewerHubVersions(t *testing.T) {
	hub := newFakeHub(t)
	h, record := updateTestHandler(t, hub.URL+"/hub")

	hub.offer("0.1.0", "packages/a.vesselhq", versionedFixture(t, "0.1.0"))
	result, failure := checkUpdates(t, h)
	require.Nil(t, failure)
	require.True(t, result.Enabled)
	require.Empty(t, result.Updates, "the same version is no update")

	hub.offer("0.2.0", "packages/b.vesselhq", versionedFixture(t, "0.2.0"))
	result, failure = checkUpdates(t, h)
	require.Nil(t, failure)
	require.Equal(t, []ExtensionUpdate{{ID: record.ID, ExtensionID: "environment-summary", Name: "Environment summary", InstalledVersion: "0.1.0", AvailableVersion: "0.2.0"}}, result.Updates)

	h.HubURL = ""
	result, failure = checkUpdates(t, h)
	require.Nil(t, failure)
	require.False(t, result.Enabled)
	require.Empty(t, result.Updates)
}

func TestUpdatesReportsUnreachableHub(t *testing.T) {
	hub := newFakeHub(t)
	h, _ := updateTestHandler(t, hub.URL+"/elsewhere/")
	_, failure := checkUpdates(t, h)
	require.NotNil(t, failure)
	require.Equal(t, http.StatusBadGateway, failure.status)
}

func TestUpdateInstallsHubPackageAsNewPendingRevision(t *testing.T) {
	hub := newFakeHub(t)
	h, record := updateTestHandler(t, hub.URL+"/hub/")
	archive := versionedFixture(t, "0.2.0")
	hub.offer("0.2.0", "packages/b.vesselhq", archive)

	updated, failure := runUpdate(t, h, record.ID, "0.2.0")
	require.Nil(t, failure)
	require.Equal(t, record.ID, updated.ID)
	require.Equal(t, "0.2.0", updated.Manifest.Version)
	require.Equal(t, record.Revision+1, updated.Revision)
	require.Equal(t, "pending_approval", updated.Status, "an update never carries approval over")
	require.Empty(t, updated.Grants)
	require.False(t, updated.TrustedNativeUI)
	require.Equal(t, "sha256:"+checksum(archive), updated.ArchiveDigest)

	_, failure = runUpdate(t, h, record.ID, "0.2.0")
	require.NotNil(t, failure)
	require.Equal(t, http.StatusConflict, failure.status, "already up to date")
}

func TestUpdateRefusesUntrustedHubAnswers(t *testing.T) {
	good := versionedFixture(t, "0.2.0")
	for name, tc := range map[string]struct {
		version string
		prepare func(*fakeHub)
		status  int
	}{
		"hub moved on": {"0.2.0", func(hub *fakeHub) { hub.offer("0.3.0", "packages/c.vesselhq", versionedFixture(t, "0.3.0")) }, http.StatusConflict},
		"downgrade":    {"0.0.9", func(hub *fakeHub) { hub.offer("0.0.9", "packages/old.vesselhq", versionedFixture(t, "0.0.9")) }, http.StatusConflict},
		"checksum mismatch": {"0.2.0", func(hub *fakeHub) {
			hub.offer("0.2.0", "packages/b.vesselhq", good)
			hub.catalog.Entries[0].SHA256 = checksum([]byte("something else"))
		}, http.StatusBadGateway},
		"package is another version": {"0.2.0", func(hub *fakeHub) {
			hub.offer("0.2.0", "packages/b.vesselhq", versionedFixture(t, "0.3.0"))
		}, http.StatusBadGateway},
		"archive on another host": {"0.2.0", func(hub *fakeHub) {
			hub.offer("0.2.0", "https://attacker.example/b.vesselhq", good)
		}, http.StatusBadGateway},
		"archive outside the hub": {"0.2.0", func(hub *fakeHub) {
			hub.offer("0.2.0", "../b.vesselhq", good)
		}, http.StatusBadGateway},
		"not in catalog": {"0.2.0", func(hub *fakeHub) {
			hub.offer("0.2.0", "packages/b.vesselhq", good)
			hub.catalog.Entries[0].ID = "other"
		}, http.StatusNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			hub := newFakeHub(t)
			h, record := updateTestHandler(t, hub.URL+"/hub/")
			tc.prepare(hub)
			_, failure := runUpdate(t, h, record.ID, tc.version)
			require.NotNil(t, failure)
			require.Equal(t, tc.status, failure.status, failure.message)
			stored, err := h.DataStore.NativeExtension().Read(record.ID)
			require.NoError(t, err)
			require.Equal(t, record.Revision, stored.Revision, "a refused update leaves the registration alone")
			require.Equal(t, "approved", stored.Status)
		})
	}
}

func TestUpdateIsOffWithoutHub(t *testing.T) {
	h, record := updateTestHandler(t, "")
	_, failure := runUpdate(t, h, record.ID, "0.2.0")
	require.NotNil(t, failure)
	require.Equal(t, http.StatusNotFound, failure.status)
}

func TestPersistRegistrationAtRefusesStaleRevision(t *testing.T) {
	h, record := updateTestHandler(t, "")
	r := adminRequest(http.MethodPost, "/", "")
	_, err := h.persistRegistrationAt(r, record.Manifest, true, record.ArchiveDigest, "extension.update", record.Revision-1)
	require.ErrorContains(t, err, "The extension changed during the update")
	stored, err := h.DataStore.NativeExtension().Read(record.ID)
	require.NoError(t, err)
	require.Equal(t, record.Revision, stored.Revision)
}

func TestNewerVersion(t *testing.T) {
	for _, tc := range []struct {
		installed, available string
		newer                bool
	}{
		{"0.1.0", "0.2.0", true},
		{"0.1.0", "0.10.0", true},
		{"1.0.0-beta.1", "1.0.0", true},
		{"1.0.0", "1.0.0-beta.2", false},
		{"0.2.0", "0.2.0", false},
		{"0.2.0", "0.1.9", false},
		{"custom", "0.2.0", false},
		{"0.1.0", "latest", false},
	} {
		require.Equal(t, tc.newer, newerVersion(tc.installed, tc.available), "%s -> %s", tc.installed, tc.available)
	}
}

func runInstall(t *testing.T, h *Handler, extensionID, version string) (domain.Record, *httptestError) {
	t.Helper()
	w := httptest.NewRecorder()
	r := adminRequest(http.MethodPost, "/native-extensions/hub/install", `{"extensionId":"`+extensionID+`","version":"`+version+`"}`)
	if err := h.install(w, r); err != nil {
		return domain.Record{}, &httptestError{err.StatusCode, err.Message}
	}
	if w.Code != http.StatusOK {
		return domain.Record{}, &httptestError{w.Code, w.Body.String()}
	}
	var record domain.Record
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &record))
	return record, nil
}

func emptyHubHandler(t *testing.T, hubURL string) *Handler {
	t.Helper()
	_, store := datastore.MustNewTestStore(t, true, false)
	return &Handler{DataStore: store, FileService: packageFileService{root: t.TempDir()}, HubURL: hubURL}
}

func TestInstallRegistersHubPackageAsPending(t *testing.T) {
	hub := newFakeHub(t)
	h := emptyHubHandler(t, hub.URL+"/hub/")
	archive := versionedFixture(t, "0.2.0")
	hub.offer("0.2.0", "packages/b.vesselhq", archive)

	installed, failure := runInstall(t, h, "environment-summary", "0.2.0")
	require.Nil(t, failure)
	require.NotZero(t, installed.ID)
	require.Equal(t, 1, installed.Revision)
	require.Equal(t, "0.2.0", installed.Manifest.Version)
	require.Equal(t, "pending_approval", installed.Status)
	require.Empty(t, installed.Grants)
	require.True(t, installed.PackageAvailable)
	require.Equal(t, "sha256:"+checksum(archive), installed.ArchiveDigest)

	_, failure = runInstall(t, h, "environment-summary", "0.2.0")
	require.NotNil(t, failure)
	require.Equal(t, http.StatusConflict, failure.status, "installing twice is refused; Update replaces")
}

func TestInstallRefusesUntrustedHubAnswers(t *testing.T) {
	good := versionedFixture(t, "0.2.0")
	for name, tc := range map[string]struct {
		id, version string
		prepare     func(*fakeHub)
		status      int
	}{
		"hub moved on":   {"environment-summary", "0.1.0", func(hub *fakeHub) { hub.offer("0.2.0", "packages/b.vesselhq", good) }, http.StatusConflict},
		"not in catalog": {"other", "0.2.0", func(hub *fakeHub) { hub.offer("0.2.0", "packages/b.vesselhq", good) }, http.StatusNotFound},
		"checksum mismatch": {"environment-summary", "0.2.0", func(hub *fakeHub) {
			hub.offer("0.2.0", "packages/b.vesselhq", good)
			hub.catalog.Entries[0].SHA256 = checksum(nil)
		}, http.StatusBadGateway},
		"archive elsewhere": {"environment-summary", "0.2.0", func(hub *fakeHub) { hub.offer("0.2.0", "//attacker.example/b.vesselhq", good) }, http.StatusBadGateway},
		"package mislabeled": {"environment-summary", "0.2.0", func(hub *fakeHub) {
			hub.offer("0.2.0", "packages/b.vesselhq", versionedFixture(t, "0.3.0"))
		}, http.StatusBadGateway},
	} {
		t.Run(name, func(t *testing.T) {
			hub := newFakeHub(t)
			h := emptyHubHandler(t, hub.URL+"/hub/")
			tc.prepare(hub)
			_, failure := runInstall(t, h, tc.id, tc.version)
			require.NotNil(t, failure)
			require.Equal(t, tc.status, failure.status, failure.message)
			records, err := h.DataStore.NativeExtension().ReadAll()
			require.NoError(t, err)
			require.Empty(t, records, "a refused install registers nothing")
		})
	}
}

func TestInstallIsOffWithoutHub(t *testing.T) {
	h := emptyHubHandler(t, "")
	_, failure := runInstall(t, h, "environment-summary", "0.2.0")
	require.NotNil(t, failure)
	require.Equal(t, http.StatusNotFound, failure.status)
}

func TestPersistRegistrationAtRefusesExistingInstall(t *testing.T) {
	h, record := updateTestHandler(t, "")
	_, err := h.persistRegistrationAt(adminRequest(http.MethodPost, "/", ""), record.Manifest, true, record.ArchiveDigest, "extension.install", expectNotRegistered)
	require.ErrorContains(t, err, "already installed")
}

func TestHubCatalogMarksInstalledExtensions(t *testing.T) {
	hub := newFakeHub(t)
	h, record := updateTestHandler(t, hub.URL+"/hub")
	hub.offer("0.2.0", "packages/b.vesselhq", versionedFixture(t, "0.2.0"))
	hub.catalog.Entries[0].Category = "Environment"
	hub.catalog.Entries = append(hub.catalog.Entries, hubEntry{ID: "persistent-notes", Name: "Persistent notes", Version: "1.0.0", Description: "Notes", Archive: "packages/n.vesselhq", SHA256: checksum(nil)})

	w := httptest.NewRecorder()
	require.Nil(t, h.hubCatalog(w, adminRequest(http.MethodGet, "/native-extensions/hub", "")))
	var result HubCatalog
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
	require.True(t, result.Enabled)
	require.Equal(t, []HubExtension{
		{ExtensionID: "environment-summary", Name: "Environment summary", Version: "0.2.0", Category: "Environment", InstalledID: record.ID, InstalledVersion: "0.1.0", UpdateAvailable: true},
		{ExtensionID: "persistent-notes", Name: "Persistent notes", Version: "1.0.0", Description: "Notes"},
	}, result.Extensions)

	h.HubURL = ""
	w = httptest.NewRecorder()
	require.Nil(t, h.hubCatalog(w, adminRequest(http.MethodGet, "/native-extensions/hub", "")))
	require.JSONEq(t, `{"enabled":false,"extensions":[]}`, w.Body.String())
}
