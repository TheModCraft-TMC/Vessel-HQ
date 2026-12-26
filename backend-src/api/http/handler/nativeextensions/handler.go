package nativeextensions

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/gorilla/mux"
	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/docker/images"
	"github.com/portainer/portainer/api/http/security"
	domain "github.com/portainer/portainer/api/nativeextensions"
	"github.com/portainer/portainer/api/nativeextensions/delivery"
	"github.com/portainer/portainer/api/nativeextensions/imagenotify"
	extensionrpc "github.com/portainer/portainer/api/nativeextensions/rpc"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
	librequest "github.com/portainer/portainer/pkg/libhttp/request"
	libresponse "github.com/portainer/portainer/pkg/libhttp/response"
	"io"
	"net/http"
	"sync"
	"time"
)

type Handler struct {
	*mux.Router
	DataStore     dataservices.DataStore
	FileService   portainer.FileService
	Broker        *extensionrpc.InternalBroker
	AuthorizeUser extensionrpc.UserAuthorize
	DeliveryRead  func(context.Context, int, int, bool) (delivery.Snapshot, error)
	Redeploy      func(http.ResponseWriter, *http.Request, int, int, string, bool) *httperror.HandlerError
	// ComposeStacks creates and rewrites extension-owned Compose stacks.
	ComposeStacks ComposeStacks
	// LabelsRead returns a stack's workload labels inside approved prefixes.
	LabelsRead func(context.Context, int, int, []string) (delivery.LabelSnapshot, error)
	// AuthorizeEnvironment checks environment-level writes for the current user.
	AuthorizeEnvironment func(context.Context, int, int) error
	composeWrites        composeWriteBudget
	deploymentMutex      sync.Mutex
	runtimeRequests      runtimeBudget
	PublishSafetyTrip    func()
	// HubURL is the extension hub that offers updates; empty turns update checks off.
	HubURL        string
	hubClient     *http.Client
	notifier      *imagenotify.Notifier
	registryPacer *images.RegistryPacer
}

func NewHandler(b security.BouncerService) *Handler {
	h := &Handler{Router: mux.NewRouter(), registryPacer: images.NewRegistryPacer(registryLookupInterval)}
	h.Handle("/native-extensions/slots", b.RestrictedAccess(httperror.LoggerHandler(h.slots))).Methods("GET")
	h.Handle("/native-extensions/{id}/traffic-stream", b.RestrictedAccess(security.ReadOnlyOperation(httperror.LoggerHandler(h.trafficStream)))).Methods("POST")
	h.Handle("/native-extensions/{id}/invoke", b.RestrictedAccess(httperror.LoggerHandler(h.invoke))).Methods("POST")
	h.Handle("/native-extensions/{id}/storage", b.AdminAccess(httperror.LoggerHandler(h.readStorage))).Methods("GET")
	h.Handle("/native-extensions/{id}/storage", b.AdminAccess(httperror.LoggerHandler(h.writeStorage))).Methods("PUT")
	h.Handle("/native-extensions/{id}/settings", b.AdminAccess(httperror.LoggerHandler(h.settings))).Methods("GET", "PUT", "DELETE")
	h.Handle("/native-extensions/{id}/package", b.AdminAccess(httperror.LoggerHandler(h.download))).Methods("GET")

	h.Handle("/native-extensions", b.AdminAccess(httperror.LoggerHandler(h.list))).Methods("GET")
	h.Handle("/native-extensions", b.AdminAccess(httperror.LoggerHandler(h.register))).Methods("POST")
	h.Handle("/native-extensions/upload", b.AdminAccess(httperror.LoggerHandler(h.upload))).Methods("POST")
	h.Handle("/native-extensions/hub", b.AdminAccess(httperror.LoggerHandler(h.hubCatalog))).Methods("GET")
	h.Handle("/native-extensions/hub/install", b.AdminAccess(httperror.LoggerHandler(h.install))).Methods("POST")
	h.Handle("/native-extensions/updates", b.AdminAccess(httperror.LoggerHandler(h.updates))).Methods("GET")
	h.Handle("/native-extensions/{id}/update", b.AdminAccess(httperror.LoggerHandler(h.update))).Methods("POST")
	h.Handle("/native-extensions/{id}/approval", b.AdminAccess(httperror.LoggerHandler(h.approve))).Methods("PUT")
	h.Handle("/native-extensions/{id}/disable", b.AdminAccess(httperror.LoggerHandler(h.disable))).Methods("POST")
	h.Handle("/native-extensions/{id}/safety-trip", b.AdminAccess(httperror.LoggerHandler(h.safetyTrip))).Methods("POST")
	h.Handle("/native-extensions/{id}", b.AdminAccess(httperror.LoggerHandler(h.remove))).Methods("DELETE")
	return h
}

// maxRequestBytes leaves room for a full Compose file after JSON escaping,
// plus its variables.
const maxRequestBytes = 256 * 1024

func decode(w http.ResponseWriter, r *http.Request, v any) error {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBytes))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	var rest any
	if d.Decode(&rest) != io.EOF {
		return errors.New("expected one JSON object")
	}
	return nil
}

// Registration metadata must not bypass the dedicated storage.read grant.
func publicRecord(record domain.Record) domain.Record {
	record.Note = nil
	record.Settings = nil
	record.ImageNotifications = nil
	return record
}
func (h *Handler) list(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	v, e := h.DataStore.NativeExtension().ReadAll()
	for i := range v {
		v[i] = publicRecord(v[i])
	}
	w.Header().Set("Cache-Control", "no-store")
	return libresponse.TxResponse(w, v, e)
}
func (h *Handler) register(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	var m domain.Manifest
	if e := decode(w, r, &m); e != nil {
		return httperror.BadRequest("Invalid manifest", e)
	}
	if e := m.Validate(); e != nil {
		return httperror.BadRequest("Invalid manifest", e)
	}
	v, e := h.persistRegistration(r, m, false, "", "extension.register")
	return libresponse.TxResponse(w, publicRecord(v), e)
}
func (h *Handler) persistRegistration(r *http.Request, m domain.Manifest, available bool, archiveDigest, action string) (domain.Record, error) {
	return h.persistRegistrationAt(r, m, available, archiveDigest, action, 0)
}

// expectNotRegistered makes persistRegistrationAt refuse an extension ID that is
// already registered.
const expectNotRegistered = -1

// persistRegistrationAt refuses to replace the registration unless it is still at
// expectedRevision; 0 accepts any registration, or none, and expectNotRegistered
// accepts none.
func (h *Handler) persistRegistrationAt(r *http.Request, m domain.Manifest, available bool, archiveDigest, action string, expectedRevision int) (domain.Record, error) {
	var v domain.Record
	e := h.DataStore.UpdateTx(func(tx dataservices.DataStoreTx) error {
		all, e := tx.NativeExtension().ReadAll()
		if e != nil {
			return e
		}
		v = domain.Record{Manifest: m, Revision: 1, Status: "pending_approval", Grants: []domain.Permission{}, UpdatedAt: time.Now().Unix(), PackageAvailable: available, ArchiveDigest: archiveDigest}
		found := false
		for _, old := range all {
			if old.Manifest.ID == m.ID {
				found = true
				if expectedRevision == expectNotRegistered {
					return httperror.Conflict("This extension is already installed", errors.New("already registered"))
				}
				if expectedRevision != 0 && old.Revision != expectedRevision {
					return httperror.Conflict("The extension changed during the update; check for updates again", errors.New("stale revision"))
				}
				v.ID = old.ID
				v.Revision = old.Revision + 1
				v.Note = old.Note
				v.Settings = old.Settings
				v.ImageAutomations = old.ImageSchedules()
				v.ImageNotifications = old.ImageNotifications
				v.DisableImageSchedules()
				break
			}
		}
		if expectedRevision > 0 && !found {
			return httperror.NotFound("Extension not found", errors.New("registration removed"))
		}
		if v.ID == 0 {
			e = tx.NativeExtension().Create(&v)
		} else {
			e = tx.NativeExtension().Update(v.ID, &v)
		}
		if e != nil {
			return e
		}
		return audit(tx, r, action, v)
	})
	return v, e
}
func (h *Handler) mutate(w http.ResponseWriter, r *http.Request, action string, f func(*domain.Record) error) *httperror.HandlerError {
	id, e := librequest.RetrieveNumericRouteVariableValue(r, "id")
	if e != nil || id <= 0 {
		return httperror.BadRequest("Invalid extension ID", errors.New("positive numeric ID required"))
	}
	var v *domain.Record
	e = h.DataStore.UpdateTx(func(tx dataservices.DataStoreTx) error {
		var e error
		v, e = tx.NativeExtension().Read(id)
		if tx.IsErrObjectNotFound(e) {
			return httperror.NotFound("Extension not found", e)
		}
		if e != nil {
			return e
		}
		if e = f(v); e != nil {
			if errors.Is(e, errRuntimeAlreadyDisabled) {
				return nil
			}
			return e
		}
		v.UpdatedAt = max(time.Now().Unix(), v.UpdatedAt+1)
		if action == "extension.remove" {
			e = tx.NativeExtension().Delete(id)
		} else {
			e = tx.NativeExtension().Update(id, v)
		}
		if e != nil {
			return e
		}
		return audit(tx, r, action, *v)
	})
	if action == "extension.remove" {
		return libresponse.TxEmptyResponse(w, e)
	}
	if v == nil {
		return libresponse.TxResponse(w, nil, e)
	}
	return libresponse.TxResponse(w, publicRecord(*v), e)
}
func (h *Handler) approve(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	var a domain.Approval
	if e := decode(w, r, &a); e != nil {
		return httperror.BadRequest("Invalid approval", e)
	}
	return h.mutate(w, r, "extension.approve", func(v *domain.Record) error {
		if a.Revision != v.Revision {
			return httperror.Conflict("Manifest changed; review current revision", errors.New("stale approval"))
		}
		if e := a.ValidateFor(*v); e != nil {
			return httperror.BadRequest("Invalid permission grant", e)
		}
		v.Grants = a.Grants
		if v.Grants == nil {
			v.Grants = []domain.Permission{}
		}
		v.TrustedNativeUI = a.TrustedNativeUI
		v.ServiceReadEnabled = a.ServiceReadEnabled
		v.Status = "approved"
		v.SafetyReason = ""
		h.runtimeRequests.resetExtension(v.ID)
		return nil
	})
}
func (h *Handler) disable(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	return h.mutate(w, r, "extension.disable", func(v *domain.Record) error {
		disableRecord(v)
		return nil
	})
}
func (h *Handler) remove(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	return h.mutate(w, r, "extension.remove", func(*domain.Record) error { return nil })
}
func audit(tx dataservices.DataStoreTx, r *http.Request, action string, v domain.Record) error {
	u, e := security.RetrieveRestrictedRequestContext(r)
	if e != nil {
		return e
	}
	if !u.IsAdmin || u.User == nil {
		return httperror.Forbidden("Administrator required", errors.New("admin context required"))
	}
	payload, e := json.Marshal(map[string]any{"id": v.ID, "extensionId": v.Manifest.ID, "revision": v.Revision, "packageDigest": v.Manifest.PackageDigest, "status": v.Status, "grants": v.Grants, "trustedNativeUI": v.TrustedNativeUI, "serviceReadEnabled": v.ServiceReadEnabled, "archiveDigest": v.ArchiveDigest, "packageAvailable": v.PackageAvailable, "settingsVersion": settingsVersion(v), "imageAutomations": v.ImageSchedules()})
	if e != nil {
		return e
	}
	return tx.ActivityLog().Create(&portainer.ActivityLog{Timestamp: time.Now().Unix(), Username: u.User.Username, Action: action, Context: "native-extensions", Payload: base64.StdEncoding.EncodeToString(payload)})
}

// Only the version is auditable; configuration values and secret names stay out.
func settingsVersion(v domain.Record) int {
	if v.Settings == nil {
		return 0
	}
	return v.Settings.Version
}
