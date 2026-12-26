package nativeextensions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	domain "github.com/portainer/portainer/api/nativeextensions"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
	librequest "github.com/portainer/portainer/pkg/libhttp/request"
	libresponse "github.com/portainer/portainer/pkg/libhttp/response"
)

// maxCatalogBytes bounds the hub's catalog.json.
const maxCatalogBytes = 1 << 20

const (
	catalogTimeout  = 15 * time.Second
	downloadTimeout = 2 * time.Minute
)

// hubCatalog is the catalog.json the extension hub publishes next to its packages.
type hubCatalog struct {
	SchemaVersion int        `json:"schemaVersion"`
	Entries       []hubEntry `json:"entries"`
}

type hubEntry struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version string `json:"version"`
	// Archive is the package path, relative to the catalog.
	Archive     string `json:"archive"`
	Description string `json:"description"`
	Category    string `json:"category"`
	SHA256      string `json:"sha256"`
	Source      string `json:"source"`
}

// ExtensionUpdate is a newer hub version of an installed extension.
type ExtensionUpdate struct {
	// ID is the registration ID.
	ID               int    `json:"id"`
	ExtensionID      string `json:"extensionId"`
	Name             string `json:"name"`
	InstalledVersion string `json:"installedVersion"`
	AvailableVersion string `json:"availableVersion"`
	Source           string `json:"source,omitempty"`
}

// ExtensionUpdates is the answer to an update check.
type ExtensionUpdates struct {
	// Enabled is false when the server runs with an empty --extension-hub-url.
	Enabled bool              `json:"enabled"`
	HubURL  string            `json:"hubURL,omitempty"`
	Updates []ExtensionUpdate `json:"updates"`
}

type updateRequest struct {
	// Version is the hub version the administrator chose; a hub that moved on
	// since the check is refused instead of installing a version nobody saw.
	Version string `json:"version"`
}

func (h *Handler) hubHTTPClient() *http.Client {
	if h.hubClient != nil {
		return h.hubClient
	}
	return http.DefaultClient
}

// hubBase is the hub URL as a directory, so relative archive paths resolve inside it.
func (h *Handler) hubBase() (*url.URL, error) {
	base, err := url.Parse(h.HubURL)
	if err != nil {
		return nil, err
	}
	if !strings.HasSuffix(base.Path, "/") {
		base.Path += "/"
	}
	return base, nil
}

func (h *Handler) fetchCatalog(ctx context.Context) (hubCatalog, error) {
	var catalog hubCatalog
	base, err := h.hubBase()
	if err != nil {
		return catalog, err
	}
	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	body, err := h.hubGet(ctx, base.ResolveReference(&url.URL{Path: "catalog.json"}), maxCatalogBytes)
	if err != nil {
		return catalog, err
	}
	if err := json.Unmarshal(body, &catalog); err != nil {
		return catalog, fmt.Errorf("invalid hub catalog: %w", err)
	}
	if catalog.SchemaVersion != 1 {
		return catalog, fmt.Errorf("unsupported hub catalog schema version %d", catalog.SchemaVersion)
	}
	return catalog, nil
}

func (h *Handler) hubGet(ctx context.Context, target *url.URL, limit int64) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, err
	}
	response, err := h.hubHTTPClient().Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered %s", target.Redacted(), response.Status)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", target.Redacted(), limit)
	}
	return body, nil
}

// archiveURL resolves an entry's archive inside the hub, so a catalog cannot
// point Vessel at another host or outside the hub's path.
func (h *Handler) archiveURL(entry hubEntry) (*url.URL, error) {
	base, err := h.hubBase()
	if err != nil {
		return nil, err
	}
	relative, err := url.Parse(entry.Archive)
	if err != nil || relative.IsAbs() || relative.Host != "" || strings.HasPrefix(entry.Archive, "/") {
		return nil, errors.New("hub archive must be a path relative to the catalog")
	}
	target := base.ResolveReference(relative)
	if target.Scheme != base.Scheme || target.Host != base.Host || !strings.HasPrefix(target.Path, base.Path) {
		return nil, errors.New("hub archive resolves outside the hub")
	}
	return target, nil
}

// newerVersion reports whether available is a newer semantic version than installed.
// Versions that do not parse are never offered.
func newerVersion(installed, available string) bool {
	current, err := semver.NewVersion(installed)
	if err != nil {
		return false
	}
	candidate, err := semver.NewVersion(available)
	if err != nil {
		return false
	}
	return candidate.GreaterThan(current)
}

func findEntry(catalog hubCatalog, id string) (hubEntry, bool) {
	for _, entry := range catalog.Entries {
		if entry.ID == id {
			return entry, true
		}
	}
	return hubEntry{}, false
}

func (h *Handler) updates(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	w.Header().Set("Cache-Control", "no-store")
	result := ExtensionUpdates{Updates: []ExtensionUpdate{}}
	if h.HubURL == "" {
		return libresponse.JSON(w, result)
	}
	result.Enabled = true
	result.HubURL = h.HubURL
	records, err := h.DataStore.NativeExtension().ReadAll()
	if err != nil {
		return httperror.InternalServerError("Unable to read extensions", err)
	}
	if len(records) == 0 {
		return libresponse.JSON(w, result)
	}
	catalog, err := h.fetchCatalog(r.Context())
	if err != nil {
		return &httperror.HandlerError{StatusCode: http.StatusBadGateway, Message: "Unable to read the extension hub catalog", Err: err}
	}
	for _, record := range records {
		entry, found := findEntry(catalog, record.Manifest.ID)
		if !found || !newerVersion(record.Manifest.Version, entry.Version) {
			continue
		}
		result.Updates = append(result.Updates, ExtensionUpdate{
			ID:               record.ID,
			ExtensionID:      record.Manifest.ID,
			Name:             record.Manifest.Name,
			InstalledVersion: record.Manifest.Version,
			AvailableVersion: entry.Version,
			Source:           entry.Source,
		})
	}
	return libresponse.JSON(w, result)
}

// update installs the hub's newer package of an installed extension. It goes
// through the same checks as an upload and, like one, starts a new revision
// that waits for approval: an update never carries grants over.
func (h *Handler) update(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	id, err := librequest.RetrieveNumericRouteVariableValue(r, "id")
	if err != nil || id <= 0 {
		return httperror.BadRequest("Invalid extension ID", errors.New("positive numeric ID required"))
	}
	var request updateRequest
	if err := decode(w, r, &request); err != nil || request.Version == "" {
		return httperror.BadRequest("Invalid update request", errors.Join(err, errors.New("version is required")))
	}
	if h.HubURL == "" {
		return httperror.NotFound("Extension updates are turned off", errors.New("no extension hub configured"))
	}
	if h.FileService == nil {
		return httperror.InternalServerError("Package storage unavailable", errors.New("file service unavailable"))
	}
	record, err := h.DataStore.NativeExtension().Read(id)
	if h.DataStore.IsErrObjectNotFound(err) {
		return httperror.NotFound("Extension not found", err)
	}
	if err != nil {
		return httperror.InternalServerError("Unable to read extension", err)
	}

	catalog, err := h.fetchCatalog(r.Context())
	if err != nil {
		return &httperror.HandlerError{StatusCode: http.StatusBadGateway, Message: "Unable to read the extension hub catalog", Err: err}
	}
	entry, found := findEntry(catalog, record.Manifest.ID)
	if !found {
		return httperror.NotFound("The extension hub does not offer this extension", errors.New("not in hub catalog"))
	}
	if entry.Version != request.Version {
		return httperror.Conflict(fmt.Sprintf("The extension hub now offers version %s; check for updates again", entry.Version), errors.New("hub version changed"))
	}
	if !newerVersion(record.Manifest.Version, entry.Version) {
		return httperror.Conflict("This extension is already up to date", errors.New("hub version is not newer"))
	}
	bundle, failure := h.downloadHubPackage(r.Context(), entry)
	if failure != nil {
		return failure
	}
	updated, err := h.persistRegistrationAt(r, bundle.Manifest, true, bundle.ArchiveDigest, "extension.update", record.Revision)
	return libresponse.TxResponse(w, publicRecord(updated), err)
}

// downloadHubPackage fetches entry's package from inside the hub, checks it
// against the catalog checksum and the upload checks, and stores it.
func (h *Handler) downloadHubPackage(ctx context.Context, entry hubEntry) (domain.Package, *httperror.HandlerError) {
	badGateway := func(message string, err error) *httperror.HandlerError {
		return &httperror.HandlerError{StatusCode: http.StatusBadGateway, Message: message, Err: err}
	}
	expected, err := hex.DecodeString(entry.SHA256)
	if err != nil || len(expected) != sha256.Size {
		return domain.Package{}, badGateway("The extension hub catalog has an invalid checksum", errors.New("invalid sha256"))
	}
	target, err := h.archiveURL(entry)
	if err != nil {
		return domain.Package{}, badGateway("The extension hub catalog has an invalid package path", err)
	}
	ctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()
	contents, err := h.hubGet(ctx, target, domain.MaxArchiveSize)
	if err != nil {
		return domain.Package{}, badGateway("Unable to download the extension package", err)
	}
	if sum := sha256.Sum256(contents); hex.EncodeToString(sum[:]) != strings.ToLower(entry.SHA256) {
		return domain.Package{}, badGateway("The downloaded package does not match the hub checksum", errors.New("sha256 mismatch"))
	}
	bundle, err := domain.InspectPackage(contents)
	if err != nil {
		return domain.Package{}, badGateway("The extension hub served an invalid .vesselhq package", err)
	}
	if bundle.Manifest.ID != entry.ID || bundle.Manifest.Version != entry.Version {
		return domain.Package{}, badGateway("The downloaded package is not the version the hub listed", errors.New("package identity mismatch"))
	}
	if err := storePackage(h.FileService.GetDatastorePath(), bundle.ArchiveDigest, contents); err != nil {
		return domain.Package{}, httperror.InternalServerError("Cannot persist extension package", err)
	}
	return bundle, nil
}

// HubExtension is a catalog entry of the extension hub, with what is installed of it.
type HubExtension struct {
	ExtensionID string `json:"extensionId"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description,omitempty"`
	Category    string `json:"category,omitempty"`
	Source      string `json:"source,omitempty"`
	// InstalledID is the registration ID, 0 when the extension is not installed.
	InstalledID      int    `json:"installedId,omitempty"`
	InstalledVersion string `json:"installedVersion,omitempty"`
	UpdateAvailable  bool   `json:"updateAvailable"`
}

// HubCatalog is the answer to a hub catalog read.
type HubCatalog struct {
	// Enabled is false when the server runs with an empty --extension-hub-url.
	Enabled    bool           `json:"enabled"`
	HubURL     string         `json:"hubURL,omitempty"`
	Extensions []HubExtension `json:"extensions"`
}

type installRequest struct {
	ExtensionID string `json:"extensionId"`
	// Version is the hub version the administrator chose, as for an update.
	Version string `json:"version"`
}

func (h *Handler) hubCatalog(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	w.Header().Set("Cache-Control", "no-store")
	result := HubCatalog{Extensions: []HubExtension{}}
	if h.HubURL == "" {
		return libresponse.JSON(w, result)
	}
	result.Enabled = true
	result.HubURL = h.HubURL
	records, err := h.DataStore.NativeExtension().ReadAll()
	if err != nil {
		return httperror.InternalServerError("Unable to read extensions", err)
	}
	catalog, err := h.fetchCatalog(r.Context())
	if err != nil {
		return &httperror.HandlerError{StatusCode: http.StatusBadGateway, Message: "Unable to read the extension hub catalog", Err: err}
	}
	for _, entry := range catalog.Entries {
		item := HubExtension{ExtensionID: entry.ID, Name: entry.Name, Version: entry.Version, Description: entry.Description, Category: entry.Category, Source: entry.Source}
		for _, record := range records {
			if record.Manifest.ID == entry.ID {
				item.InstalledID = record.ID
				item.InstalledVersion = record.Manifest.Version
				item.UpdateAvailable = newerVersion(record.Manifest.Version, entry.Version)
				break
			}
		}
		result.Extensions = append(result.Extensions, item)
	}
	return libresponse.JSON(w, result)
}

// install registers an extension from the hub that is not installed yet. Like an
// upload, it waits for an administrator to approve its permissions.
func (h *Handler) install(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	var request installRequest
	if err := decode(w, r, &request); err != nil || request.ExtensionID == "" || request.Version == "" {
		return httperror.BadRequest("Invalid install request", errors.Join(err, errors.New("extensionId and version are required")))
	}
	if h.HubURL == "" {
		return httperror.NotFound("The extension hub is turned off", errors.New("no extension hub configured"))
	}
	if h.FileService == nil {
		return httperror.InternalServerError("Package storage unavailable", errors.New("file service unavailable"))
	}
	records, err := h.DataStore.NativeExtension().ReadAll()
	if err != nil {
		return httperror.InternalServerError("Unable to read extensions", err)
	}
	for _, record := range records {
		if record.Manifest.ID == request.ExtensionID {
			return httperror.Conflict("This extension is already installed", errors.New("already installed"))
		}
	}
	catalog, err := h.fetchCatalog(r.Context())
	if err != nil {
		return &httperror.HandlerError{StatusCode: http.StatusBadGateway, Message: "Unable to read the extension hub catalog", Err: err}
	}
	entry, found := findEntry(catalog, request.ExtensionID)
	if !found {
		return httperror.NotFound("The extension hub does not offer this extension", errors.New("not in hub catalog"))
	}
	if entry.Version != request.Version {
		return httperror.Conflict(fmt.Sprintf("The extension hub now offers version %s; reload the catalog", entry.Version), errors.New("hub version changed"))
	}
	bundle, failure := h.downloadHubPackage(r.Context(), entry)
	if failure != nil {
		return failure
	}
	installed, err := h.persistRegistrationAt(r, bundle.Manifest, true, bundle.ArchiveDigest, "extension.install", expectNotRegistered)
	return libresponse.TxResponse(w, publicRecord(installed), err)
}
