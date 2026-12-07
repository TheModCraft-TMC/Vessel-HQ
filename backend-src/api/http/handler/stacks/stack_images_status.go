package stacks

import (
	"net/http"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/docker/images"
	"github.com/portainer/portainer/api/http/security"
	"github.com/portainer/portainer/api/internal/endpointutils"
	"github.com/portainer/portainer/api/nativeextensions/delivery"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
	"github.com/portainer/portainer/pkg/libhttp/request"
	"github.com/portainer/portainer/pkg/libhttp/response"
)

func (handler *Handler) stackImagesStatus(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	id, err := request.RetrieveNumericRouteVariableValue(r, "id")
	if err != nil {
		return httperror.BadRequest("Invalid stack identifier", err)
	}
	stack, err := handler.DataStore.Stack().Read(portainer.StackID(id))
	if handler.DataStore.IsErrObjectNotFound(err) {
		return httperror.NotFound("Stack not found", err)
	}
	if err != nil {
		return httperror.InternalServerError("Unable to load stack", err)
	}
	endpoint, err := handler.DataStore.Endpoint().Endpoint(stack.EndpointID)
	if handler.DataStore.IsErrObjectNotFound(err) {
		return httperror.NotFound("Environment not found", err)
	}
	if err != nil {
		return httperror.InternalServerError("Unable to load environment", err)
	}
	if err := handler.requestBouncer.AuthorizedEndpointOperation(r, endpoint); err != nil {
		return httperror.Forbidden("Permission denied to access environment", err)
	}
	if endpointutils.EndpointPlatformType(endpoint) != portainer.DockerPlatformType ||
		(stack.Type != portainer.DockerComposeStack && stack.Type != portainer.DockerSwarmStack) {
		return httperror.BadRequest("Image status requires a managed Docker stack", nil)
	}
	securityContext, err := security.RetrieveRestrictedRequestContext(r)
	if err != nil {
		return httperror.InternalServerError("Unable to read request context", err)
	}
	if _, handlerErr := handler.authorizeDockerStackRead(securityContext, stack); handlerErr != nil {
		return handlerErr
	}

	workloads, err := delivery.ReadWorkloadImages(r.Context(), handler.DataStore, handler.DockerClientFactory, handler.UpdateHistory, endpoint, stack)
	if err != nil {
		return httperror.InternalServerError("Unable to check stack image status", err)
	}
	statuses := make([]images.Status, 0, len(workloads))
	for _, workload := range workloads {
		statuses = append(statuses, images.Status(workload.Status))
	}
	status := images.Skipped
	if len(statuses) > 0 {
		status = images.AggregateImageStatus(statuses)
	}
	return response.JSON(w, struct {
		Status  images.Status
		Message string
	}{Status: status})
}
