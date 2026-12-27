package sources

import (
	"net/http"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/gitops/scheduling"
	"github.com/portainer/portainer/api/http/security"
	"github.com/portainer/portainer/api/kubernetes/cli"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"

	"github.com/gorilla/mux"
)

// Handler is the HTTP handler for the GitOps sources API.
type Handler struct {
	*mux.Router
	dataStore       dataservices.DataStore
	gitService      portainer.GitService
	k8sFactory      *cli.ClientFactory
	sourceScheduler *scheduling.SourceScheduler
	// Discovery runs repository discovery; nil turns the API's checks off
	Discovery DiscoveryRunner
}

func NewHandler(bouncer security.BouncerService, dataStore dataservices.DataStore, gitService portainer.GitService, k8sFactory *cli.ClientFactory, sourceScheduler *scheduling.SourceScheduler) *Handler {
	h := &Handler{
		Router:          mux.NewRouter(),
		dataStore:       dataStore,
		gitService:      gitService,
		k8sFactory:      k8sFactory,
		sourceScheduler: sourceScheduler,
	}

	// Match the literal vault/test path before the authenticated {id}/test
	// route so the admin-only operation cannot be shadowed by a source ID.
	adminRouter := h.PathPrefix("/gitops/sources").Subrouter()
	adminRouter.Use(bouncer.AdminAccess)
	adminRouter.Handle("/vault", httperror.LoggerHandler(h.vaultSourceCreate)).Methods(http.MethodPost)
	adminRouter.Handle("/vault/test", security.ReadOnlyOperation(httperror.LoggerHandler(h.vaultSourceTest))).Methods(http.MethodPost)
	adminRouter.Handle("/{id}/access", httperror.LoggerHandler(h.gitSourceUpdateAccess)).Methods(http.MethodPut)
	adminRouter.Handle("/{id}/targets", httperror.LoggerHandler(h.gitSourceUpdateTargets)).Methods(http.MethodPut)
	adminRouter.Handle("/{id}/discovery", httperror.LoggerHandler(h.gitSourceUpdateDiscovery)).Methods(http.MethodPut)
	adminRouter.Handle("/{id}/discovery/check", httperror.LoggerHandler(h.gitSourceCheckDiscovery)).Methods(http.MethodPost)

	authenticatedRouter := h.PathPrefix("/gitops/sources").Subrouter()
	authenticatedRouter.Use(bouncer.AuthenticatedAccess)
	authenticatedRouter.Handle("", httperror.LoggerHandler(h.list)).Methods(http.MethodGet)
	authenticatedRouter.Handle("/summary", httperror.LoggerHandler(h.summary)).Methods(http.MethodGet)
	authenticatedRouter.Handle("/{id}", httperror.LoggerHandler(h.getSource)).Methods(http.MethodGet)
	authenticatedRouter.Handle("/{id}/workflows", httperror.LoggerHandler(h.listSourceWorkflows)).Methods(http.MethodGet)
	authenticatedRouter.Handle("/git", httperror.LoggerHandler(h.gitSourceCreate)).Methods(http.MethodPost)
	authenticatedRouter.Handle("/test", security.ReadOnlyOperation(httperror.LoggerHandler(h.gitSourceTest))).Methods(http.MethodPost)
	authenticatedRouter.Handle("/{id}", httperror.LoggerHandler(h.gitSourceUpdate)).Methods(http.MethodPut)
	authenticatedRouter.Handle("/{id}", httperror.LoggerHandler(h.sourceDelete)).Methods(http.MethodDelete)
	authenticatedRouter.Handle("/{id}/test", security.ReadOnlyOperation(httperror.LoggerHandler(h.sourceTestConnection))).Methods(http.MethodPost)

	return h
}
