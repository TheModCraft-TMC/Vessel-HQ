package sources

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/dataservices/source"
	"github.com/portainer/portainer/api/http/security"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
	"github.com/portainer/portainer/pkg/libhttp/request"
	"github.com/portainer/portainer/pkg/libhttp/response"

	"github.com/rs/zerolog/log"
)

// DiscoveryCheckTimeout bounds one discovery check started by the API or a webhook
const DiscoveryCheckTimeout = 30 * time.Minute

// DiscoveryRunner checks a source for folders that were added with a portainer.yml
type DiscoveryRunner interface {
	Run(ctx context.Context, sourceID portainer.SourceID, trigger portainer.StackDeploymentTrigger) error
}

// SourceDiscoveryUpdatePayload turns repository discovery of a Git source on or off
type SourceDiscoveryUpdatePayload struct {
	Enabled bool `json:"enabled"`
	// ReferenceName is the branch to inspect, such as refs/heads/main or main
	ReferenceName string `json:"referenceName" example:"refs/heads/main"`
}

// Validate implements the portainer.Validatable interface
func (payload *SourceDiscoveryUpdatePayload) Validate(_ *http.Request) error {
	payload.ReferenceName = strings.TrimSpace(payload.ReferenceName)
	if payload.Enabled && payload.ReferenceName == "" {
		return errors.New("discovery needs a branch")
	}

	if payload.ReferenceName != "" && !strings.HasPrefix(payload.ReferenceName, "refs/") {
		payload.ReferenceName = "refs/heads/" + payload.ReferenceName
	}

	if strings.ContainsAny(payload.ReferenceName, " \t\n~^:?*[\\") || strings.Contains(payload.ReferenceName, "..") {
		return errors.New("invalid branch name")
	}

	return nil
}

// @id GitOpsSourcesUpdateDiscovery
// @summary Turn repository discovery of a Git source on or off
// @description When discovery is on, each poll of the source and each call of its discovery webhook
// @description checks the branch. The first check records the folders that hold a portainer.yml; later
// @description checks deploy each folder that was added, to the environment its portainer.yml names or to
// @description the default target. Turning discovery on or changing the branch starts from a new first check.
// @description **Access policy**: administrator
// @tags gitops
// @security ApiKeyAuth
// @security jwt
// @accept json
// @produce json
// @param id path int true "Source identifier"
// @param body body SourceDiscoveryUpdatePayload true "Discovery settings"
// @success 200 {object} portainer.GitOpsDiscovery
// @failure 400 "Invalid request payload"
// @failure 403 "Access denied"
// @failure 404 "Source not found"
// @failure 500 "Server error"
// @router /gitops/sources/{id}/discovery [put]
func (h *Handler) gitSourceUpdateDiscovery(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	id, err := request.RetrieveNumericRouteVariableValue(r, "id")
	if err != nil {
		return httperror.BadRequest("Invalid source identifier route variable", err)
	}

	var payload SourceDiscoveryUpdatePayload
	if err := request.DecodeAndValidateJSONPayload(r, &payload); err != nil {
		return httperror.BadRequest("Invalid request payload", err)
	}

	securityContext, err := security.RetrieveRestrictedRequestContext(r)
	if err != nil {
		return httperror.InternalServerError("Unable to retrieve info from request context", err)
	}

	var discovery *portainer.GitOpsDiscovery

	if err := h.dataStore.UpdateTx(func(tx dataservices.DataStoreTx) error {
		userContext := source.NewUserContext(securityContext.User, securityContext.UserMemberships)

		src, err := tx.Source().Read(userContext, portainer.SourceID(id))
		if err != nil {
			return err
		}

		if src.Type != portainer.SourceTypeGit {
			return ErrNotGitSource
		}

		discovery = ApplyDiscoveryChanges(src, payload)

		return tx.Source().Update(userContext, src.ID, src)
	}); h.dataStore.IsErrObjectNotFound(err) {
		return httperror.NotFound("Unable to find a source with the specified identifier", err)
	} else if errors.Is(err, ErrNotGitSource) {
		return httperror.BadRequest("Source is not a Git source", err)
	} else if err != nil {
		return httperror.InternalServerError("Unable to update discovery", err)
	}

	if err := h.sourceScheduler.Reconcile(portainer.SourceID(id)); err != nil {
		log.Warn().Err(err).Int("source_id", id).Msg("source scheduler reconcile failed after a discovery update")
	}

	if discovery.Enabled {
		h.startDiscovery(portainer.SourceID(id), portainer.StackDeploymentTriggerManual)
	}

	return response.JSON(w, discovery)
}

// ApplyDiscoveryChanges applies the discovery settings to src and returns them. Turning
// discovery on or changing its branch forgets the last check, so that the next check records
// the folders of the branch instead of deploying them. The folder records are kept.
func ApplyDiscoveryChanges(src *portainer.Source, payload SourceDiscoveryUpdatePayload) *portainer.GitOpsDiscovery {
	if src.Discovery == nil {
		src.Discovery = &portainer.GitOpsDiscovery{}
	}

	discovery := src.Discovery
	restart := payload.Enabled && (!discovery.Enabled || discovery.ReferenceName != payload.ReferenceName)

	discovery.Enabled = payload.Enabled
	if payload.ReferenceName != "" {
		discovery.ReferenceName = payload.ReferenceName
	}

	if restart {
		discovery.Commit = ""
		discovery.KnownPaths = nil
		discovery.Error = ""
	}

	if discovery.WebhookID == "" {
		discovery.WebhookID = rand.Text()
	}

	return discovery
}

// @id GitOpsSourcesCheckDiscovery
// @summary Check a Git source for new folders now
// @description Starts a discovery check in the background.
// @description **Access policy**: administrator
// @tags gitops
// @security ApiKeyAuth
// @security jwt
// @param id path int true "Source identifier"
// @success 202 "The check started"
// @failure 400 "Discovery is off"
// @failure 403 "Access denied"
// @failure 404 "Source not found"
// @router /gitops/sources/{id}/discovery/check [post]
func (h *Handler) gitSourceCheckDiscovery(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	id, err := request.RetrieveNumericRouteVariableValue(r, "id")
	if err != nil {
		return httperror.BadRequest("Invalid source identifier route variable", err)
	}

	src, err := h.dataStore.Source().Read(source.InsecureNewAdminContext(), portainer.SourceID(id))
	if h.dataStore.IsErrObjectNotFound(err) {
		return httperror.NotFound("Unable to find a source with the specified identifier", err)
	} else if err != nil {
		return httperror.InternalServerError("Unable to read the source", err)
	}

	if src.Discovery == nil || !src.Discovery.Enabled {
		return httperror.BadRequest("Discovery is off for this source", errors.New("discovery is off"))
	}

	h.startDiscovery(src.ID, portainer.StackDeploymentTriggerManual)

	w.WriteHeader(http.StatusAccepted)

	return nil
}

// DiscoveryWebhook starts a discovery check of the source whose webhook was called. It
// answers the same whether or not the webhook exists, and starts nothing else.
//
// @id GitOpsDiscoveryWebhook
// @summary Start a discovery check from a push webhook
// @description Point a Git push webhook at this URL. It only starts a check of the source's branch.
// @description **Access policy**: public
// @tags gitops
// @param webhookID path string true "Discovery webhook identifier"
// @success 202 "The check started, if the webhook exists"
// @router /gitops/discovery/webhooks/{webhookID} [post]
func (h *Handler) DiscoveryWebhook(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	webhookID, err := request.RetrieveRouteVariableValue(r, "webhookID")
	if err != nil || webhookID == "" {
		return httperror.BadRequest("Invalid webhook identifier", err)
	}

	sources, err := h.dataStore.Source().ReadAll(source.InsecureNewAdminContext())
	if err != nil {
		return httperror.InternalServerError("Unable to read sources", err)
	}

	for _, src := range sources {
		if src.Discovery == nil || !src.Discovery.Enabled || src.Discovery.WebhookID == "" {
			continue
		}

		if subtle.ConstantTimeCompare([]byte(src.Discovery.WebhookID), []byte(webhookID)) == 1 {
			h.startDiscovery(src.ID, portainer.StackDeploymentTriggerWebhook)

			break
		}
	}

	w.WriteHeader(http.StatusAccepted)

	return nil
}

func (h *Handler) startDiscovery(sourceID portainer.SourceID, trigger portainer.StackDeploymentTrigger) {
	if h.Discovery == nil {
		return
	}

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), DiscoveryCheckTimeout)
		defer cancel()

		if err := h.Discovery.Run(ctx, sourceID, trigger); err != nil {
			log.Warn().Err(err).Int("source_id", int(sourceID)).Msg("repository discovery failed")
		}
	}()
}

// discoveryForUser returns the discovery state that the user may see: the webhook is only for
// administrators
func discoveryForUser(src *portainer.Source, isAdmin bool) *portainer.GitOpsDiscovery {
	if src == nil || src.Discovery == nil {
		return nil
	}

	discovery := *src.Discovery
	if !isAdmin {
		discovery.WebhookID = ""
	}
	discovery.Error = redactSourcePassword(discovery.Error, src)

	return &discovery
}

func redactSourcePassword(message string, src *portainer.Source) string {
	if src.Git == nil || src.Git.Authentication == nil || src.Git.Authentication.Password == "" {
		return message
	}

	return strings.ReplaceAll(message, src.Git.Authentication.Password, "********")
}
