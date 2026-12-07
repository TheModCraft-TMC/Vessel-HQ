package stacks

import (
	"net/http"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/http/security"
	"github.com/portainer/portainer/api/nativeextensions/delivery"
	"github.com/portainer/portainer/api/stacks/deployments"
	"github.com/portainer/portainer/api/stacks/updatehistory"
)

// recordedDeployment wraps a Compose or Swarm deployment so that it records image
// update history when it runs. repull marks deployments asked to pull images.
func (handler *Handler) recordedDeployment(r *http.Request, stack *portainer.Stack, endpoint *portainer.Endpoint, config deployments.StackDeploymentConfiger, repull bool) deployments.StackDeploymentConfiger {
	if handler.UpdateHistory == nil || config == nil {
		return config
	}

	trigger, actor := updateTrigger(r)
	if actor.UserID != 0 && actor.Name == "" {
		_ = handler.DataStore.ViewTx(func(tx dataservices.DataStoreTx) error {
			user, err := tx.User().Read(actor.UserID)
			if err == nil {
				actor.Name = user.Username
			}

			return err
		})
	}

	return handler.UpdateHistory.Deployment(config, endpoint, stack, updatehistory.Options{Trigger: trigger, Actor: actor, Repull: repull})
}

// updateTrigger tells user, extension and scheduled extension deployments apart.
func updateTrigger(r *http.Request) (portainer.ImageUpdateTrigger, updatehistory.Actor) {
	actor := updatehistory.System
	if securityContext, err := security.RetrieveRestrictedRequestContext(r); err == nil {
		actor = updatehistory.Actor{UserID: securityContext.UserID}
		if securityContext.User != nil {
			actor.Name = securityContext.User.Username
		}
	}

	binding, ok := delivery.AuthorizationFrom(r.Context())
	switch {
	case ok && binding.AutomationVersion > 0:
		return portainer.ImageUpdateTriggerSchedule, actor
	case ok:
		return portainer.ImageUpdateTriggerExtension, actor
	}

	return portainer.ImageUpdateTriggerManual, actor
}
