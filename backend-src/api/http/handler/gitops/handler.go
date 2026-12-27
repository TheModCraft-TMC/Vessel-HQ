package gitops

import (
	"net/http"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/gitops/scheduling"
	"github.com/portainer/portainer/api/http/security"
	"github.com/portainer/portainer/api/kubernetes/cli"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"

	"github.com/gorilla/mux"

	"github.com/portainer/portainer/api/http/handler/gitops/runs"
	"github.com/portainer/portainer/api/http/handler/gitops/sources"
	"github.com/portainer/portainer/api/http/handler/gitops/workflows"
)

// Handler is the HTTP handler used to handle git repo operation
type Handler struct {
	*mux.Router
	dataStore   dataservices.DataStore
	gitService  portainer.GitService
	fileService portainer.FileService
	// Sources is the GitOps sources API; set its Discovery to turn repository discovery on
	Sources *sources.Handler
}

func NewHandler(bouncer security.BouncerService, dataStore dataservices.DataStore, gitService portainer.GitService, fileService portainer.FileService, k8sFactory *cli.ClientFactory, sourceScheduler *scheduling.SourceScheduler) *Handler {
	h := &Handler{
		Router:      mux.NewRouter(),
		dataStore:   dataStore,
		gitService:  gitService,
		fileService: fileService,
	}

	sourcesHandler := sources.NewHandler(bouncer, dataStore, gitService, k8sFactory, sourceScheduler)
	h.Sources = sourcesHandler

	// A push webhook calls this without credentials; it only starts a discovery check
	h.Handle("/gitops/discovery/webhooks/{webhookID}", bouncer.PublicAccess(httperror.LoggerHandler(sourcesHandler.DiscoveryWebhook))).Methods(http.MethodPost)

	authenticatedRouter := h.NewRoute().Subrouter()
	authenticatedRouter.Use(bouncer.AuthenticatedAccess)

	authenticatedRouter.Handle("/gitops/repo/refs", security.ReadOnlyOperation(httperror.LoggerHandler(h.gitOperationRepoRefs))).Methods(http.MethodPost)
	authenticatedRouter.Handle("/gitops/repo/files/search", security.ReadOnlyOperation(httperror.LoggerHandler(h.gitOperationRepoFileSearch))).Methods(http.MethodPost)

	authenticatedRouter.Handle("/gitops/repo/file/preview", security.ReadOnlyOperation(httperror.LoggerHandler(h.gitOperationRepoFilePreview))).Methods(http.MethodPost)

	runsHandler := runs.NewHandler(dataStore)
	authenticatedRouter.PathPrefix("/gitops/runs").Handler(runsHandler)

	workflowsHandler := workflows.NewHandler(dataStore, gitService, k8sFactory)
	authenticatedRouter.PathPrefix("/gitops/workflows").Handler(workflowsHandler)

	authenticatedRouter.PathPrefix("/gitops/sources").Handler(sourcesHandler)

	return h
}
