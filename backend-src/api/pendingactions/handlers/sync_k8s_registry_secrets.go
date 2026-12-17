package handlers

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	kubecli "github.com/portainer/portainer/api/kubernetes/cli"
	"github.com/portainer/portainer/api/pendingactions/actions"

	k8serrors "k8s.io/apimachinery/pkg/api/errors"
)

// registrySecretCallTimeout bounds one secret write, so an unreachable cluster
// cannot hold the caller for the client's dial timeouts.
const registrySecretCallTimeout = 10 * time.Second

type (
	HandlerSyncK8sRegistrySecrets struct {
		dataStore   dataservices.DataStore
		kubeFactory *kubecli.ClientFactory
	}

	// The action only names the registry. Credentials and namespaces are read
	// from the registry when the action runs, so it never holds a secret and
	// later rotations or access changes are what gets written.
	syncK8sRegistrySecretsData struct {
		RegistryID portainer.RegistryID `json:"RegistryID"`
	}
)

type registrySyncKey struct {
	registryID portainer.RegistryID
	endpointID portainer.EndpointID
}

// registrySyncLocks serializes secret syncs of one registry on one environment
// across the update handler, the manual retry and the pending action runner.
var registrySyncLocks sync.Map

// LockRegistrySync holds the secret sync lock of the registry on the
// environment until the returned function is called. Anything that writes or
// removes the registry's pull secrets there takes it.
func LockRegistrySync(registryID portainer.RegistryID, endpointID portainer.EndpointID) func() {
	mu, _ := registrySyncLocks.LoadOrStore(registrySyncKey{registryID: registryID, endpointID: endpointID}, &sync.Mutex{})
	m := mu.(*sync.Mutex)
	m.Lock()

	return m.Unlock
}

// NewSyncK8sRegistrySecrets creates a SyncPortainerK8sRegistrySecrets pending action
func NewSyncK8sRegistrySecrets(endpointID portainer.EndpointID, registryID portainer.RegistryID) portainer.PendingAction {
	return portainer.PendingAction{
		EndpointID: endpointID,
		Action:     actions.SyncPortainerK8sRegistrySecrets,
		ActionData: &syncK8sRegistrySecretsData{RegistryID: registryID},
	}
}

// NewHandlerSyncK8sRegistrySecrets creates the handler that runs
// SyncPortainerK8sRegistrySecrets pending actions
func NewHandlerSyncK8sRegistrySecrets(dataStore dataservices.DataStore, kubeFactory *kubecli.ClientFactory) *HandlerSyncK8sRegistrySecrets {
	return &HandlerSyncK8sRegistrySecrets{dataStore: dataStore, kubeFactory: kubeFactory}
}

func (h *HandlerSyncK8sRegistrySecrets) Execute(pa portainer.PendingAction, endpoint *portainer.Endpoint) error {
	if endpoint == nil || pa.ActionData == nil {
		return nil
	}

	var data syncK8sRegistrySecretsData
	if err := pa.UnmarshallActionData(&data); err != nil {
		return err
	}

	return SyncRegistrySecrets(h.dataStore, h.kubeFactory, data.RegistryID, endpoint)
}

// SyncRegistrySecrets writes the pull secret of the registry, as currently
// saved, into each namespace the registry is assigned to on the environment.
// A registry that no longer exists or has no namespaces there is done. It
// goes on after a namespace the cluster refused, stops at the first one the
// cluster did not answer, and returns the joined errors.
func SyncRegistrySecrets(dataStore dataservices.DataStore, kubeFactory *kubecli.ClientFactory, registryID portainer.RegistryID, endpoint *portainer.Endpoint) error {
	unlock := LockRegistrySync(registryID, endpoint.ID)
	defer unlock()

	var registry *portainer.Registry
	err := dataStore.ViewTx(func(tx dataservices.DataStoreTx) error {
		var err error
		registry, err = tx.Registry().Read(registryID)

		return err
	})
	if dataStore.IsErrObjectNotFound(err) {
		return nil
	} else if err != nil {
		return fmt.Errorf("unable to read registry: %w", err)
	}

	namespaces := registry.RegistryAccesses[endpoint.ID].Namespaces
	if len(namespaces) == 0 {
		return nil
	}

	cli, err := kubeFactory.GetPrivilegedKubeClient(endpoint)
	if err != nil {
		return err
	}

	var errs []error
	for i, namespace := range namespaces {
		ctx, cancel := context.WithTimeout(context.Background(), registrySecretCallTimeout)
		err := cli.UpsertRegistrySecret(ctx, registry, namespace)
		cancel()

		if err == nil {
			continue
		}

		errs = append(errs, fmt.Errorf("namespace %s: %w", namespace, err))

		// Without an answer from the cluster the other namespaces would only
		// wait for the same timeout
		var apiErr k8serrors.APIStatus
		if !errors.As(err, &apiErr) {
			if rest := namespaces[i+1:]; len(rest) > 0 {
				errs = append(errs, fmt.Errorf("namespaces %s: not tried", strings.Join(rest, ", ")))
			}

			break
		}
	}

	return errors.Join(errs...)
}

// RegistryIDOfSyncK8sRegistrySecrets returns the registry a stored
// SyncPortainerK8sRegistrySecrets action is for.
func RegistryIDOfSyncK8sRegistrySecrets(pa portainer.PendingAction) (portainer.RegistryID, bool) {
	if pa.Action != actions.SyncPortainerK8sRegistrySecrets {
		return 0, false
	}

	var data syncK8sRegistrySecretsData
	if err := pa.UnmarshallActionData(&data); err != nil || data.RegistryID == 0 {
		return 0, false
	}

	return data.RegistryID, true
}

// ListSyncK8sRegistrySecrets returns the queued secret syncs of a registry.
func ListSyncK8sRegistrySecrets(tx dataservices.DataStoreTx, registryID portainer.RegistryID) ([]portainer.PendingAction, error) {
	return tx.PendingActions().ReadAll(func(pa portainer.PendingAction) bool {
		id, ok := RegistryIDOfSyncK8sRegistrySecrets(pa)
		return ok && id == registryID
	})
}

// QueueSyncK8sRegistrySecrets queues a secret sync of the registry on the
// environment. It replaces any queued sync for the same pair with a new
// action, so a runner that is finishing an older one cannot remove it.
func QueueSyncK8sRegistrySecrets(tx dataservices.DataStoreTx, endpointID portainer.EndpointID, registryID portainer.RegistryID) (portainer.PendingActionID, error) {
	queued, err := ListSyncK8sRegistrySecrets(tx, registryID)
	if err != nil {
		return 0, fmt.Errorf("unable to read pending actions: %w", err)
	}

	for _, pa := range queued {
		if pa.EndpointID != endpointID {
			continue
		}

		if err := tx.PendingActions().Delete(pa.ID); err != nil {
			return 0, fmt.Errorf("unable to replace pending action: %w", err)
		}
	}

	action := NewSyncK8sRegistrySecrets(endpointID, registryID)
	action.CreatedAt = time.Now().Unix()

	if err := tx.PendingActions().Create(&action); err != nil {
		return 0, fmt.Errorf("unable to create pending action: %w", err)
	}

	return action.ID, nil
}
