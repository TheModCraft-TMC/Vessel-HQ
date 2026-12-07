package containers

import (
	"context"
	"net/http"

	"github.com/moby/moby/client"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/docker/consts"
	"github.com/portainer/portainer/api/docker/images"
	"github.com/portainer/portainer/api/http/middlewares"
	"github.com/portainer/portainer/api/http/security"
	"github.com/portainer/portainer/api/internal/authorization"
	"github.com/portainer/portainer/api/logs"
	"github.com/portainer/portainer/api/stacks/updatehistory"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
	"github.com/portainer/portainer/pkg/libhttp/request"
	"github.com/portainer/portainer/pkg/libhttp/response"

	"github.com/rs/zerolog/log"
)

type RecreatePayload struct {
	// PullImage if true will pull the image
	PullImage bool `json:"PullImage"`
}

func (r RecreatePayload) Validate(request *http.Request) error {
	return nil
}

func (handler *Handler) recreate(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	containerID, err := request.RetrieveRouteVariableValue(r, "containerId")
	if err != nil {
		return httperror.BadRequest("Invalid containerId", err)
	}

	var payload RecreatePayload
	if err := request.DecodeAndValidateJSONPayload(r, &payload); err != nil {
		return httperror.BadRequest("Invalid request payload", err)
	}

	endpoint, err := middlewares.FetchEndpoint(r)
	if err != nil {
		return httperror.NotFound("Unable to find an environment on request context", err)
	}

	if err := handler.bouncer.AuthorizedEndpointOperation(r, endpoint); err != nil {
		return httperror.Forbidden("Permission denied to force update service", err)
	}

	agentTargetHeader := r.Header.Get(portainer.PortainerAgentTargetHeader)

	run := handler.beginRecreateHistory(r, endpoint, containerID, agentTargetHeader, payload.PullImage)
	defer run.Release(r.Context())
	newContainer, err := handler.containerService.Recreate(context.TODO(), endpoint, containerID, payload.PullImage, "", agentTargetHeader)
	run.Finish(r.Context(), err)
	if err != nil {
		return httperror.InternalServerError("Error recreating container", err)
	}

	handler.updateWebhook(containerID, newContainer.ID)
	handler.createResourceControl(containerID, newContainer.ID)

	go func() {
		images.EvictImageStatus(containerID)
		images.EvictImageStatus(newContainer.Config.Labels[consts.ComposeStackNameLabel])
		images.EvictImageStatus(newContainer.Config.Labels[consts.SwarmServiceIDLabel])
	}()

	return response.JSON(w, newContainer)
}

func (handler *Handler) createResourceControl(oldContainerId string, newContainerId string) {
	resourceControls, err := handler.dataStore.ResourceControl().ReadAll()
	if err != nil {
		log.Error().Err(err).Msg("Exporting Resource Controls")

		return
	}

	resourceControl := authorization.GetResourceControlByResourceIDAndType(oldContainerId, portainer.ContainerResourceControl, resourceControls)
	if resourceControl == nil {
		return
	}

	resourceControl.ResourceID = newContainerId
	if err := handler.dataStore.ResourceControl().Create(resourceControl); err != nil {
		log.Error().Err(err).Str("containerId", newContainerId).Msg("Failed to create new resource control for container")
	}
}

func (handler *Handler) updateWebhook(oldContainerId string, newContainerId string) {
	webhook, err := handler.dataStore.Webhook().WebhookByResourceID(oldContainerId)
	if err != nil {
		log.Error().Err(err).Str("containerId", oldContainerId).Msg("cannot find webhook by containerId")

		return
	}

	webhook.ResourceID = newContainerId
	if err := handler.dataStore.Webhook().Update(webhook.ID, webhook); err != nil {
		log.Error().Err(err).Int("webhookId", int(webhook.ID)).Msg("cannot update webhook")
	}
}

// beginRecreateHistory records the recreate as an update of the Compose stack the
// container belongs to, if Vessel manages it.
func (handler *Handler) beginRecreateHistory(r *http.Request, endpoint *portainer.Endpoint, containerID, nodeName string, pull bool) *updatehistory.Run {
	if handler.updateHistory == nil {
		return nil
	}

	cli, err := handler.dockerClientFactory.CreateClientWithContext(r.Context(), endpoint, nodeName, nil)
	if err != nil {
		return nil
	}
	defer logs.CloseAndLogErr(cli)

	inspect, err := cli.ContainerInspect(r.Context(), containerID, client.ContainerInspectOptions{})
	if err != nil || inspect.Container.Config == nil {
		return nil
	}

	actor := updatehistory.System
	if securityContext, err := security.RetrieveRestrictedRequestContext(r); err == nil {
		actor = updatehistory.UserActor(securityContext.User)
	}

	labels := inspect.Container.Config.Labels

	return handler.updateHistory.BeginWorkload(r.Context(), endpoint, portainer.DockerComposeStack, labels[consts.ComposeStackNameLabel], labels["com.docker.compose.service"],
		updatehistory.Options{Trigger: portainer.ImageUpdateTriggerManual, Actor: actor, Repull: pull})
}
