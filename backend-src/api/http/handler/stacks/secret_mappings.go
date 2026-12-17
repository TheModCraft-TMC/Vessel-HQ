package stacks

import (
	"net/http"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices/source"
	"github.com/portainer/portainer/api/gitops/sources"
	"github.com/portainer/portainer/api/http/security"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
)

// checkSecretMappingsAccess refuses secret mappings whose Vault source the requesting user may
// not read. Mappings in stored, the ones already saved on the stack, are not checked again.
func (handler *Handler) checkSecretMappingsAccess(r *http.Request, mappings, stored []portainer.StackSecretMapping) *httperror.HandlerError {
	if len(mappings) == 0 {
		return nil
	}

	securityContext, err := security.RetrieveRestrictedRequestContext(r)
	if err != nil {
		return httperror.InternalServerError("Unable to retrieve info from request context", err)
	}

	userContext := source.NewUserContext(securityContext.User, securityContext.UserMemberships)

	return sources.ValidateSecretMappingsAccess(handler.DataStore, userContext, mappings, stored)
}
