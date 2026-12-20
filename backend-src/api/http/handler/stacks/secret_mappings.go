package stacks

import (
	"net/http"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/dataservices/source"
	"github.com/portainer/portainer/api/gitops/sources"
	"github.com/portainer/portainer/api/http/security"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
)

// secretSourceStore is the part of the data store, or of a transaction, the check reads
type secretSourceStore interface {
	Source() dataservices.SourceService
	IsErrObjectNotFound(err error) bool
}

// checkSecretMappingsAccess refuses the request unless the user may read the Vault source of
// every mapping. Whoever changes what a stack deploys, or where, can read the values it maps, so
// this runs on create, Git settings updates, file updates, Git redeploys and migrations.
func checkSecretMappingsAccess(store secretSourceStore, r *http.Request, mappings []portainer.StackSecretMapping) *httperror.HandlerError {
	if len(mappings) == 0 {
		return nil
	}

	securityContext, err := security.RetrieveRestrictedRequestContext(r)
	if err != nil {
		return httperror.InternalServerError("Unable to retrieve info from request context", err)
	}

	userContext := source.NewUserContext(securityContext.User, securityContext.UserMemberships)

	return sources.ValidateSecretMappingsAccess(store, userContext, mappings)
}
