package stacks

import (
	"net/http"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/http/security"
	"github.com/portainer/portainer/api/nativeextensions/delivery"
	"github.com/portainer/portainer/api/stacks/deployhistory"
	"github.com/portainer/portainer/api/stacks/deployments"
	"github.com/portainer/portainer/api/stacks/updatehistory"
)

// recordedDeployment wraps a deployment so that it records a deployment history
// entry and, for Compose and Swarm stacks, image update history when it runs.
// repull marks deployments asked to pull images.
func (handler *Handler) recordedDeployment(r *http.Request, stack *portainer.Stack, endpoint *portainer.Endpoint, config deployments.StackDeploymentConfiger, repull bool, action portainer.StackDeploymentAction) deployments.StackDeploymentConfiger {
	if config == nil {
		return config
	}

	trigger, actor := handler.requestActor(r)

	if handler.UpdateHistory != nil {
		config = handler.UpdateHistory.Deployment(config, endpoint, stack, updatehistory.Options{Trigger: trigger, Actor: actor, Repull: repull})
	}

	// Outside the image update wrapper, so the entry covers everything it does
	return handler.historyDeployment(config, stack, deployAttempt(action, trigger, actor))
}

// historyDeployment wraps a deployment so that it records a deployment history entry.
func (handler *Handler) historyDeployment(config deployments.StackDeploymentConfiger, stack *portainer.Stack, attempt deployhistory.Attempt) deployments.StackDeploymentConfiger {
	if handler.DeployHistory == nil || config == nil {
		return config
	}

	return handler.DeployHistory.Deployment(config, stack, attempt)
}

// requestAttempt describes a deployment the request starts.
func (handler *Handler) requestAttempt(r *http.Request, action portainer.StackDeploymentAction) deployhistory.Attempt {
	trigger, actor := handler.requestActor(r)

	return deployAttempt(action, trigger, actor)
}

func deployAttempt(action portainer.StackDeploymentAction, trigger portainer.ImageUpdateTrigger, actor updatehistory.Actor) deployhistory.Attempt {
	return deployhistory.Attempt{
		Action:  action,
		Trigger: deployhistory.TriggerFromImageUpdate(trigger),
		Actor:   deployhistory.Actor{UserID: actor.UserID, Name: actor.Name},
	}
}

// requestActor returns the trigger and the user of a request, with the user's name.
func (handler *Handler) requestActor(r *http.Request) (portainer.ImageUpdateTrigger, updatehistory.Actor) {
	trigger, actor := updateTrigger(r)
	if actor.UserID != 0 && actor.Name == "" && handler.DataStore != nil {
		_ = handler.DataStore.ViewTx(func(tx dataservices.DataStoreTx) error {
			user, err := tx.User().Read(actor.UserID)
			if err == nil {
				actor.Name = user.Username
			}

			return err
		})
	}

	return trigger, actor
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
