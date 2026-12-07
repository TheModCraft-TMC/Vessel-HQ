package images

import (
	"net/http"

	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/docker/client"
	"github.com/portainer/portainer/api/http/middlewares"
	"github.com/portainer/portainer/api/http/security"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"

	"github.com/gorilla/mux"
)

type Handler struct {
	*mux.Router
	dockerClientFactory *client.ClientFactory
	store               dataservices.DataStore
}

// NewHandler creates a handler to process non-proxied requests to docker APIs directly.
func NewHandler(routePrefix string, bouncer security.BouncerService, dockerClientFactory *client.ClientFactory, store dataservices.DataStore) *Handler {
	h := &Handler{
		Router:              mux.NewRouter(),
		dockerClientFactory: dockerClientFactory,
		store:               store,
	}

	router := h.PathPrefix(routePrefix).Subrouter()
	router.Use(bouncer.AuthenticatedAccess, middlewares.CheckEndpointAuthorization(bouncer))

	router.Handle("", httperror.LoggerHandler(h.imagesList)).Methods(http.MethodGet)
	router.Handle("/usage", httperror.LoggerHandler(h.imagesUsage)).Methods(http.MethodGet)
	router.Handle("/status", bouncer.AdminAccess(httperror.LoggerHandler(h.imageUpdateStatus))).Methods(http.MethodGet)
	return h
}
