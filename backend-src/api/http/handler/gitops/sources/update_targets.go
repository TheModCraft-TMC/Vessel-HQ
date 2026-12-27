package sources

import (
	"errors"
	"net/http"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/dataservices/source"
	gittypes "github.com/portainer/portainer/api/git/types"
	"github.com/portainer/portainer/api/gitops/targets"
	"github.com/portainer/portainer/api/http/security"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
	"github.com/portainer/portainer/pkg/libhttp/request"
	"github.com/portainer/portainer/pkg/libhttp/response"
)

// SourceTargetsUpdatePayload replaces the deployment targets of a Git source
type SourceTargetsUpdatePayload struct {
	// Targets that a portainer.yml of the source may name in deploy.environment
	Targets []portainer.GitOpsTarget `json:"targets"`
	// DefaultTarget is the name or an alias of the target that repository discovery uses when a
	// portainer.yml names none; empty for no default
	DefaultTarget string `json:"defaultTarget" example:"node4"`
}

// Validate implements the portainer.Validatable interface
func (payload *SourceTargetsUpdatePayload) Validate(_ *http.Request) error {
	if len(payload.Targets) > targets.MaxTargets {
		return targets.ErrInvalidTargets
	}

	return nil
}

// @id GitOpsSourcesUpdateTargets
// @summary Update the deployment targets of a Git source
// @description Replaces the named environments that a portainer.yml of this source may name in
// @description deploy.environment, and the default target. Names and aliases are stored in lowercase.
// @description **Access policy**: administrator
// @tags gitops
// @security ApiKeyAuth
// @security jwt
// @accept json
// @produce json
// @param id path int true "Source identifier"
// @param body body SourceTargetsUpdatePayload true "Deployment targets"
// @success 200 {object} portainer.Source
// @failure 400 "Invalid request payload or targets"
// @failure 403 "Access denied"
// @failure 404 "Source not found"
// @failure 500 "Server error"
// @router /gitops/sources/{id}/targets [put]
func (h *Handler) gitSourceUpdateTargets(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	id, err := request.RetrieveNumericRouteVariableValue(r, "id")
	if err != nil {
		return httperror.BadRequest("Invalid source identifier route variable", err)
	}

	var payload SourceTargetsUpdatePayload
	if err := request.DecodeAndValidateJSONPayload(r, &payload); err != nil {
		return httperror.BadRequest("Invalid request payload", err)
	}

	securityContext, err := security.RetrieveRestrictedRequestContext(r)
	if err != nil {
		return httperror.InternalServerError("Unable to retrieve info from request context", err)
	}

	var src *portainer.Source

	if err := h.dataStore.UpdateTx(func(tx dataservices.DataStoreTx) error {
		userContext := source.NewUserContext(securityContext.User, securityContext.UserMemberships)

		var err error
		if src, err = tx.Source().Read(userContext, portainer.SourceID(id)); err != nil {
			return err
		}

		if src.Type != portainer.SourceTypeGit {
			return ErrNotGitSource
		}

		normalized, defaultTarget, err := targets.Normalize(payload.Targets, payload.DefaultTarget, func(environmentID portainer.EndpointID) (bool, error) {
			_, err := tx.Endpoint().Endpoint(environmentID)
			if tx.IsErrObjectNotFound(err) {
				return false, nil
			}

			return err == nil, err
		})
		if err != nil {
			return err
		}

		src.Targets = normalized
		src.DefaultTarget = defaultTarget

		return tx.Source().Update(userContext, src.ID, src)
	}); h.dataStore.IsErrObjectNotFound(err) {
		return httperror.NotFound("Unable to find a source with the specified identifier", err)
	} else if errors.Is(err, targets.ErrInvalidTargets) {
		return httperror.BadRequest("Invalid deployment targets", err)
	} else if errors.Is(err, ErrNotGitSource) {
		return httperror.BadRequest("Source is not a Git source", err)
	} else if err != nil {
		return httperror.InternalServerError("Unable to update the deployment targets", err)
	}

	src.Git = gittypes.SanitizeGitSource(src.Git)

	return response.JSON(w, src)
}
