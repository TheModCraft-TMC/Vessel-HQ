package stacks

import (
	"net/http"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/http/security"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
	"github.com/portainer/portainer/pkg/libhttp/request"
	"github.com/portainer/portainer/pkg/libhttp/response"
)

// @id StackImageUpdateHistory
// @summary List the image update history of a stack
// @description List the recorded image updates of a Compose or Swarm stack, newest first: the digest each
// @description service ran before and after, what started the update, who started it and the outcome.
// @description Changes Vessel detected but did not start have the trigger and outcome "observed".
// @description At most 20 entries are kept per service.
// @description **Access policy**: restricted
// @tags stacks
// @security ApiKeyAuth
// @security jwt
// @produce json
// @param id path int true "Stack identifier"
// @param workload query string false "Only list the entries of this Compose or Swarm service"
// @success 200 {array} portainer.ImageUpdateHistoryEntry "Success"
// @failure 400 "Invalid request"
// @failure 403 "Permission denied"
// @failure 404 "Stack not found"
// @failure 500 "Server error"
// @router /stacks/{id}/image_update_history [get]
func (handler *Handler) stackImageUpdateHistory(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	stackID, err := request.RetrieveNumericRouteVariableValue(r, "id")
	if err != nil {
		return httperror.BadRequest("Invalid stack identifier route variable", err)
	}

	workload, _ := request.RetrieveQueryParameter(r, "workload", true)

	var stack *portainer.Stack
	var endpoint *portainer.Endpoint
	if err := handler.DataStore.ViewTx(func(tx dataservices.DataStoreTx) error {
		var err error
		stack, err = tx.Stack().Read(portainer.StackID(stackID))
		if tx.IsErrObjectNotFound(err) {
			return httperror.NotFound("Unable to find a stack with the specified identifier inside the database", err)
		} else if err != nil {
			return httperror.InternalServerError("Unable to find a stack with the specified identifier inside the database", err)
		}

		endpoint, err = tx.Endpoint().Endpoint(stack.EndpointID)
		if tx.IsErrObjectNotFound(err) {
			return httperror.NotFound("Unable to find an environment with the specified identifier inside the database", err)
		} else if err != nil {
			return httperror.InternalServerError("Unable to find an environment with the specified identifier inside the database", err)
		}

		return nil
	}); err != nil {
		return response.TxErrorResponse(err)
	}

	if err := handler.requestBouncer.AuthorizedEndpointOperation(r, endpoint); err != nil {
		return httperror.Forbidden("Permission denied to access environment", err)
	}

	if stack.Type != portainer.DockerComposeStack && stack.Type != portainer.DockerSwarmStack {
		return httperror.BadRequest("Image update history requires a Compose or Swarm stack", nil)
	}

	securityContext, err := security.RetrieveRestrictedRequestContext(r)
	if err != nil {
		return httperror.InternalServerError("Unable to retrieve info from request context", err)
	}

	if _, handlerErr := handler.authorizeDockerStackRead(securityContext, stack); handlerErr != nil {
		return handlerErr
	}

	var entries []portainer.ImageUpdateHistoryEntry
	if err := handler.DataStore.ViewTx(func(tx dataservices.DataStoreTx) error {
		entries, err = tx.ImageUpdateHistory().ReadByStack(stack.ID)
		return err
	}); err != nil {
		return httperror.InternalServerError("Unable to read the image update history", err)
	}

	result := make([]portainer.ImageUpdateHistoryEntry, 0, len(entries))
	for _, entry := range entries {
		// A migrated stack keeps its identifier: show only its current environment's history
		if entry.EnvironmentID != stack.EndpointID {
			continue
		}

		if workload == "" || entry.Workload == workload {
			result = append(result, entry)
		}
	}

	return response.JSON(w, result)
}
