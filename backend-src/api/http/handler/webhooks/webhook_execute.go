package webhooks

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/moby/moby/client"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/docker/consts"
	"github.com/portainer/portainer/api/internal/registryutils"
	"github.com/portainer/portainer/api/logs"
	"github.com/portainer/portainer/api/stacks/stackutils"
	"github.com/portainer/portainer/api/stacks/updatehistory"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
	"github.com/portainer/portainer/pkg/libhttp/request"
	"github.com/portainer/portainer/pkg/libhttp/response"
	"github.com/rs/zerolog/log"
)

// @summary Execute a webhook
// @description Acts on a passed in token UUID to restart the docker service
// @description **Access policy**: public
// @tags webhooks
// @param id path string true "Webhook token"
// @success 202 "Webhook executed"
// @failure 400
// @failure 409 "The service is pinned to a digest by a stack rollback"
// @failure 500
// @router /webhooks/{id} [post]
func (handler *Handler) webhookExecute(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	webhookToken, err := request.RetrieveRouteVariableValue(r, "token")
	if err != nil {
		return httperror.InternalServerError("Invalid service id parameter", err)
	}

	webhook, err := handler.DataStore.Webhook().WebhookByToken(webhookToken)
	if handler.DataStore.IsErrObjectNotFound(err) {
		return httperror.NotFound("Unable to find a webhook with this token", err)
	} else if err != nil {
		return httperror.InternalServerError("Unable to retrieve webhook from the database", err)
	}

	resourceID := webhook.ResourceID
	endpointID := webhook.EndpointID
	registryID := webhook.RegistryID
	webhookType := webhook.WebhookType

	endpoint, err := handler.DataStore.Endpoint().Endpoint(endpointID)
	if handler.DataStore.IsErrObjectNotFound(err) {
		return httperror.NotFound("Unable to find an environment with the specified identifier inside the database", err)
	} else if err != nil {
		return httperror.InternalServerError("Unable to find an environment with the specified identifier inside the database", err)
	}

	imageTag, _ := request.RetrieveQueryParameter(r, "tag", true)

	switch webhookType {
	case portainer.ServiceWebhook:
		return handler.executeServiceWebhook(r.Context(), w, endpoint, resourceID, registryID, imageTag)
	default:
		return httperror.InternalServerError("Unsupported webhook type", errors.New("Webhooks for this resource are not currently supported"))
	}
}

func (handler *Handler) executeServiceWebhook(
	ctx context.Context,
	w http.ResponseWriter,
	endpoint *portainer.Endpoint,
	resourceID string,
	registryID portainer.RegistryID,
	imageTag string,
) *httperror.HandlerError {
	dockerClient, err := handler.DockerClientFactory.CreateClientWithContext(ctx, endpoint, "", nil)
	if err != nil {
		return httperror.InternalServerError("Error creating docker client", err)
	}
	defer logs.CloseAndLogErr(dockerClient)

	serviceResult, err := dockerClient.ServiceInspect(ctx, resourceID, client.ServiceInspectOptions{InsertDefaults: true})
	service := serviceResult.Service
	if err != nil {
		return httperror.InternalServerError("Error looking up service", err)
	}

	// The webhook resolves the tag again: it would move a pinned service off its digest
	var pin portainer.StackImagePin
	var pinned bool
	if err := handler.DataStore.ViewTx(func(tx dataservices.DataStoreTx) error {
		var err error
		pin, pinned, err = stackutils.SwarmServicePinTx(tx, endpoint.ID, service.Spec.Labels[consts.SwarmStackNameLabel], service.Spec.Name)
		return err
	}); err != nil {
		return httperror.InternalServerError("Unable to read the stack's image pins", err)
	} else if pinned {
		msg := stackutils.PinnedServiceMessage(service.Spec.Name, pin)
		return httperror.Conflict(msg, errors.New(msg))
	}

	service.Spec.TaskTemplate.ForceUpdate++

	imageName, _, _ := strings.Cut(service.Spec.TaskTemplate.ContainerSpec.Image, "@sha")
	service.Spec.TaskTemplate.ContainerSpec.Image = imageName

	if imageTag != "" {
		tagIndex := strings.LastIndex(imageName, ":")
		if tagIndex == -1 {
			tagIndex = len(imageName)
		}

		service.Spec.TaskTemplate.ContainerSpec.Image = imageName[:tagIndex] + ":" + imageTag
	}

	serviceUpdateOptions := client.ServiceUpdateOptions{
		QueryRegistry: true,
	}

	if registryID != 0 {
		registry, err := handler.DataStore.Registry().Read(registryID)
		if err != nil {
			return httperror.InternalServerError("Error getting registry", err)
		}

		if registry.Authentication {
			if err := registryutils.EnsureRegTokenValid(handler.DataStore, registry); err != nil {
				log.Warn().Err(err).Msgf("registry auth token renewal failed for registry %d", registry.ID)
			}

			serviceUpdateOptions.EncodedRegistryAuth, err = registryutils.GetRegistryAuthHeader(registry)
			if err != nil {
				return httperror.InternalServerError("Error getting registry auth header", err)
			}
		}
	}

	// Record it as an update of the stack the service belongs to, if Vessel manages it,
	// including a pull of the new tag that fails
	run := handler.UpdateHistory.BeginWorkload(ctx, endpoint, portainer.DockerSwarmStack, service.Spec.Labels[consts.SwarmStackNameLabel], service.Spec.Name,
		updatehistory.Options{Trigger: portainer.ImageUpdateTriggerWebhook, Actor: updatehistory.System, Repull: true})
	defer run.Release(ctx)

	if imageTag != "" {
		rc, err := dockerClient.ImagePull(ctx, service.Spec.TaskTemplate.ContainerSpec.Image, client.ImagePullOptions{RegistryAuth: serviceUpdateOptions.EncodedRegistryAuth})
		if err != nil {
			run.Finish(ctx, err)
			return httperror.NotFound("Error pulling image with the specified tag", err)
		}
		defer logs.CloseAndLogErr(rc)
	}

	serviceUpdateOptions.Version = service.Version
	serviceUpdateOptions.Spec = service.Spec
	_, err = dockerClient.ServiceUpdate(ctx, resourceID, serviceUpdateOptions)
	run.Finish(ctx, err)
	if err != nil {
		return httperror.InternalServerError("Error updating service", err)
	}

	return response.Empty(w)
}
