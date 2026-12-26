package stacks

import (
	"net/http"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
	"github.com/portainer/portainer/pkg/libhttp/response"
)

// @id StackSecretSyncStatus
// @summary Show the Vault sync status of a stack's secret mappings
// @description For each Vault source and path the stack's secret mappings read: whether the secret changed
// @description in Vault since the stack was deployed, the KV v2 versions on both sides, when it was last checked
// @description and synced, and the last error. Holds no secret values. Vessel checks every stack on an interval
// @description (--secret-sync-interval) and records the versions of every successful deployment; it does not
// @description redeploy or change anything. A path not checked yet is "pending".
// @description **Access policy**: restricted
// @tags stacks
// @security ApiKeyAuth
// @security jwt
// @produce json
// @param id path int true "Stack identifier"
// @success 200 {object} portainer.StackSecretSync "Success"
// @failure 400 "Invalid request"
// @failure 403 "Permission denied"
// @failure 404 "Stack not found"
// @failure 500 "Server error"
// @router /stacks/{id}/secret_sync [get]
func (handler *Handler) stackSecretSyncStatus(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	stack, httpErr := handler.readableStack(r)
	if httpErr != nil {
		return httpErr
	}

	if handler.SecretSync == nil {
		return httperror.NotFound("Vault secret sync is not running", nil)
	}

	var status *portainer.StackSecretSync
	if err := handler.DataStore.ViewTx(func(tx dataservices.DataStoreTx) error {
		var err error
		status, err = handler.SecretSync.Status(tx, stack)

		return err
	}); err != nil {
		return httperror.InternalServerError("Unable to read the Vault sync status", err)
	}

	w.Header().Set("Cache-Control", "no-store")

	return response.JSON(w, status)
}

// @id StackSecretSyncNow
// @summary Check a stack's secret mappings against Vault now
// @description Run the sync check of the stack at once and return its status, as GET /stacks/{id}/secret_sync.
// @description A stack checked in the last 10 seconds is not checked again. Only Vault metadata is read, or
// @description the values for KV v1 sources, which are never stored. Nothing is redeployed.
// @description **Access policy**: restricted
// @tags stacks
// @security ApiKeyAuth
// @security jwt
// @produce json
// @param id path int true "Stack identifier"
// @success 200 {object} portainer.StackSecretSync "Success"
// @failure 400 "Invalid request"
// @failure 403 "Permission denied"
// @failure 404 "Stack not found"
// @failure 500 "Server error"
// @router /stacks/{id}/secret_sync [post]
func (handler *Handler) stackSecretSyncNow(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	stack, httpErr := handler.readableStack(r)
	if httpErr != nil {
		return httpErr
	}

	if handler.SecretSync == nil {
		return httperror.NotFound("Vault secret sync is not running", nil)
	}

	status, err := handler.SecretSync.SyncNow(r.Context(), stack.ID)
	if err != nil {
		return httperror.InternalServerError("Unable to check the stack's Vault secrets", err)
	}

	w.Header().Set("Cache-Control", "no-store")

	return response.JSON(w, status)
}
