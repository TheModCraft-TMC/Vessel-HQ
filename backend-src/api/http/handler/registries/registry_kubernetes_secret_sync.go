package registries

import (
	"cmp"
	"net/http"
	"slices"
	"sync"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/internal/endpointutils"
	"github.com/portainer/portainer/api/pendingactions/handlers"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
	"github.com/portainer/portainer/pkg/libhttp/request"
	"github.com/portainer/portainer/pkg/libhttp/response"

	"github.com/rs/zerolog/log"
)

// kubernetesSecretSync is a Kubernetes environment whose pull secrets for a
// registry do not have the saved credentials yet
type kubernetesSecretSync struct {
	EndpointID   portainer.EndpointID `json:"EndpointId" example:"2"`
	EndpointName string               `json:"EndpointName" example:"production"`
	// Namespaces the registry is assigned to on this environment
	Namespaces []string `json:"Namespaces"`
	// False for Edge environments, which are only retried on request
	RetriesAutomatically bool `json:"RetriesAutomatically" example:"true"`
	// Why the last attempt in this request failed. Not set when listing.
	Error string `json:"Error,omitempty" example:"dial tcp: connect: no route to host"`
}

// registryResponse is a registry with, for administrators, the Kubernetes
// environments that still need its pull secrets updated
type registryResponse struct {
	*portainer.Registry
	PendingKubernetesSecretSync []kubernetesSecretSync `json:"PendingKubernetesSecretSync,omitempty"`
}

type kubernetesSecretSyncJob struct {
	endpoint *portainer.Endpoint
	actionID portainer.PendingActionID
}

// @id RegistryKubernetesSecretSync
// @summary Retry the Kubernetes pull secret sync of a registry
// @description Write the saved registry credentials into the pull secrets of every Kubernetes environment still waiting for them.
// @description Returns the environments that still failed.
// @description **Access policy**: administrator
// @tags registries
// @security ApiKeyAuth
// @security jwt
// @produce json
// @param id path int true "Registry identifier"
// @success 200 {array} kubernetesSecretSync "Environments that still need their pull secrets updated"
// @failure 400 "Invalid request"
// @failure 404 "Registry not found"
// @failure 500 "Server error"
// @router /registries/{id}/kubernetes-secret-sync [post]
func (handler *Handler) registryKubernetesSecretSync(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	registryID, err := request.RetrieveNumericRouteVariableValue(r, "id")
	if err != nil {
		return httperror.BadRequest("Invalid registry identifier route variable", err)
	}

	var (
		registry *portainer.Registry
		jobs     []kubernetesSecretSyncJob
		orphans  []portainer.PendingActionID
	)

	if err := handler.DataStore.ViewTx(func(tx dataservices.DataStoreTx) error {
		jobs, orphans = nil, nil

		if registry, err = tx.Registry().Read(portainer.RegistryID(registryID)); err != nil {
			return err
		}

		queued, err := handlers.ListSyncK8sRegistrySecrets(tx, registry.ID)
		if err != nil {
			return err
		}

		for _, action := range queued {
			endpoint, err := tx.Endpoint().Endpoint(action.EndpointID)
			if tx.IsErrObjectNotFound(err) {
				orphans = append(orphans, action.ID)

				continue
			} else if err != nil {
				return err
			}

			jobs = append(jobs, kubernetesSecretSyncJob{endpoint: endpoint, actionID: action.ID})
		}

		return nil
	}); handler.DataStore.IsErrObjectNotFound(err) {
		return httperror.NotFound("Unable to find a registry with the specified identifier inside the database", err)
	} else if err != nil {
		return httperror.InternalServerError("Unable to retrieve the pending Kubernetes secret syncs", err)
	}

	// Environments deleted since have nothing left to sync
	for _, id := range orphans {
		handler.removePendingAction(id)
	}

	return response.JSON(w, handler.runKubernetesSecretSyncs(registry, jobs))
}

// runKubernetesSecretSyncs syncs the registry pull secrets on each environment
// in parallel. A success removes the environment's queued action; a failure
// keeps it for the pending action runner and is returned.
func (handler *Handler) runKubernetesSecretSyncs(registry *portainer.Registry, jobs []kubernetesSecretSyncJob) []kubernetesSecretSync {
	var (
		mu      sync.Mutex
		wg      sync.WaitGroup
		pending = make([]kubernetesSecretSync, 0)
	)

	for _, job := range jobs {
		wg.Go(func() {
			err := handlers.SyncRegistrySecrets(handler.DataStore, handler.K8sClientFactory, registry.ID, job.endpoint)
			if err == nil {
				handler.removePendingAction(job.actionID)

				return
			}

			log.Warn().
				Err(err).
				Int("registry_id", int(registry.ID)).
				Int("endpoint_id", int(job.endpoint.ID)).
				Msg("unable to update the Kubernetes registry secrets, they will be retried")

			mu.Lock()
			pending = append(pending, newKubernetesSecretSync(registry, job.endpoint, err.Error()))
			mu.Unlock()
		})
	}

	wg.Wait()
	sortKubernetesSecretSyncs(pending)

	return pending
}

// pendingKubernetesSecretSyncs lists the environments with a queued secret sync
// for the registry
func (handler *Handler) pendingKubernetesSecretSyncs(tx dataservices.DataStoreTx, registry *portainer.Registry) ([]kubernetesSecretSync, error) {
	queued, err := handlers.ListSyncK8sRegistrySecrets(tx, registry.ID)
	if err != nil {
		return nil, err
	}

	pending := make([]kubernetesSecretSync, 0, len(queued))
	for _, action := range queued {
		if len(registry.RegistryAccesses[action.EndpointID].Namespaces) == 0 {
			continue
		}

		endpoint, err := tx.Endpoint().Endpoint(action.EndpointID)
		if tx.IsErrObjectNotFound(err) {
			continue
		} else if err != nil {
			return nil, err
		}

		pending = append(pending, newKubernetesSecretSync(registry, endpoint, ""))
	}

	sortKubernetesSecretSyncs(pending)

	return pending, nil
}

// kubernetesSecretTargets returns the Kubernetes environments the registry has
// namespaces on. Environments missing from the database are skipped.
func kubernetesSecretTargets(tx dataservices.DataStoreTx, registry *portainer.Registry) ([]*portainer.Endpoint, error) {
	targets := make([]*portainer.Endpoint, 0)

	for endpointID, access := range registry.RegistryAccesses {
		if len(access.Namespaces) == 0 {
			continue
		}

		endpoint, err := tx.Endpoint().Endpoint(endpointID)
		if tx.IsErrObjectNotFound(err) {
			log.Warn().Int("endpoint_id", int(endpointID)).Msg("registry access refers to a missing environment, skipping it")

			continue
		} else if err != nil {
			return nil, err
		}

		if endpointutils.IsKubernetesEndpoint(endpoint) {
			targets = append(targets, endpoint)
		}
	}

	return targets, nil
}

func (handler *Handler) removePendingAction(id portainer.PendingActionID) {
	if err := handler.DataStore.PendingActions().Delete(id); err != nil && !handler.DataStore.IsErrObjectNotFound(err) {
		log.Warn().Err(err).Int("pending_action_id", int(id)).Msg("unable to remove pending action")
	}
}

// removeKubernetesSecretSyncs drops the queued secret syncs of a deleted registry
func (handler *Handler) removeKubernetesSecretSyncs(registryID portainer.RegistryID) {
	queued, err := handlers.ListSyncK8sRegistrySecrets(handler.DataStore, registryID)
	if err != nil {
		log.Warn().Err(err).Int("registry_id", int(registryID)).Msg("unable to read the pending Kubernetes secret syncs")

		return
	}

	for _, action := range queued {
		handler.removePendingAction(action.ID)
	}
}

func newKubernetesSecretSync(registry *portainer.Registry, endpoint *portainer.Endpoint, errMessage string) kubernetesSecretSync {
	return kubernetesSecretSync{
		EndpointID:           endpoint.ID,
		EndpointName:         endpoint.Name,
		Namespaces:           slices.Clone(registry.RegistryAccesses[endpoint.ID].Namespaces),
		RetriesAutomatically: !endpointutils.IsEdgeEndpoint(endpoint),
		Error:                errMessage,
	}
}

func sortKubernetesSecretSyncs(syncs []kubernetesSecretSync) {
	slices.SortFunc(syncs, func(a, b kubernetesSecretSync) int {
		return cmp.Or(cmp.Compare(a.EndpointName, b.EndpointName), cmp.Compare(a.EndpointID, b.EndpointID))
	})
}
