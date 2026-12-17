package handlers

import (
	"encoding/json"
	"errors"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/datastore"
	"github.com/portainer/portainer/api/internal/registryutils"
	kubecli "github.com/portainer/portainer/api/kubernetes/cli"
	"github.com/portainer/portainer/api/pendingactions/actions"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestHandlerSyncK8sRegistrySecrets_Execute(t *testing.T) {
	t.Parallel()

	const endpointID portainer.EndpointID = 1

	setup := func(t *testing.T) (*datastore.Store, *kfake.Clientset, *portainer.Registry, *portainer.Endpoint) {
		t.Helper()

		_, store := datastore.MustNewTestStore(t, true, false)

		endpoint := &portainer.Endpoint{ID: endpointID, Name: "cluster", Type: portainer.AgentOnKubernetesEnvironment}
		require.NoError(t, store.Endpoint().Create(endpoint))

		registry := &portainer.Registry{
			Type:           portainer.CustomRegistry,
			URL:            "registry.example.com",
			Authentication: true,
			Username:       "user",
			Password:       "new-token",
			RegistryAccesses: portainer.RegistryAccesses{
				endpointID: {Namespaces: []string{"apps", "gone", "proxied"}},
			},
		}
		require.NoError(t, store.Registry().Create(registry))

		// "apps" holds a secret with the old credential, "gone" was deleted
		// outside Vessel HQ, and in "proxied" something in front of the
		// cluster answers 404 although the namespace exists
		clientset := kfake.NewSimpleClientset(
			&v1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "apps"}},
			&v1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "proxied"}},
			&v1.Secret{ObjectMeta: metav1.ObjectMeta{
				Name:      registryutils.RegistrySecretName(registry.ID),
				Namespace: "apps",
			}},
		)
		clientset.PrependReactor("create", "secrets", func(a k8stesting.Action) (bool, runtime.Object, error) {
			switch a.GetNamespace() {
			case "gone":
				return true, nil, k8serrors.NewNotFound(v1.Resource("namespaces"), "gone")
			case "proxied":
				return true, nil, k8serrors.NewNotFound(v1.Resource("secrets"), "")
			}

			return false, nil, nil
		})

		return store, clientset, registry, endpoint
	}

	t.Run("updates the existing secret in place and skips only a namespace that is really gone", func(t *testing.T) {
		store, clientset, registry, endpoint := setup(t)
		factory := kubecli.NewTestClientFactory(endpointID, kubecli.NewTestKubeClient(clientset))
		h := NewHandlerSyncK8sRegistrySecrets(store, factory)

		action := storedAction(t, NewSyncK8sRegistrySecrets(endpointID, registry.ID))
		err := h.Execute(action, endpoint)
		require.Error(t, err, "a 404 for an existing namespace keeps the action")
		assert.Contains(t, err.Error(), "namespace proxied")
		assert.NotContains(t, err.Error(), "namespace gone")

		secret, err := clientset.CoreV1().Secrets("apps").Get(t.Context(), registryutils.RegistrySecretName(registry.ID), metav1.GetOptions{})
		require.NoError(t, err)
		assert.Contains(t, string(secret.Data[".dockerconfigjson"]), "new-token")

		for _, a := range clientset.Actions() {
			assert.NotEqual(t, "delete", a.GetVerb(), "the secret must be updated, not deleted and recreated")
		}
	})

	t.Run("a 404 for every path does not count as a deleted namespace", func(t *testing.T) {
		store, clientset, registry, endpoint := setup(t)
		clientset.PrependReactor("list", "namespaces", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, k8serrors.NewNotFound(v1.Resource("namespaces"), "")
		})

		factory := kubecli.NewTestClientFactory(endpointID, kubecli.NewTestKubeClient(clientset))
		h := NewHandlerSyncK8sRegistrySecrets(store, factory)

		err := h.Execute(storedAction(t, NewSyncK8sRegistrySecrets(endpointID, registry.ID)), endpoint)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "namespace gone")
	})

	t.Run("a namespace check the cluster does not answer stops the sync", func(t *testing.T) {
		store, clientset, registry, endpoint := setup(t)
		clientset.PrependReactor("list", "namespaces", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("context deadline exceeded")
		})

		factory := kubecli.NewTestClientFactory(endpointID, kubecli.NewTestKubeClient(clientset))
		h := NewHandlerSyncK8sRegistrySecrets(store, factory)

		err := h.Execute(storedAction(t, NewSyncK8sRegistrySecrets(endpointID, registry.ID)), endpoint)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "namespace gone: failed checking namespace")
		assert.Contains(t, err.Error(), "namespaces proxied: not tried")
	})

	t.Run("a deleted registry is done", func(t *testing.T) {
		store, clientset, registry, endpoint := setup(t)
		require.NoError(t, store.Registry().Delete(registry.ID))

		factory := kubecli.NewTestClientFactory(endpointID, kubecli.NewTestKubeClient(clientset))
		h := NewHandlerSyncK8sRegistrySecrets(store, factory)

		require.NoError(t, h.Execute(storedAction(t, NewSyncK8sRegistrySecrets(endpointID, registry.ID)), endpoint))
		assert.Empty(t, clientset.Actions())
	})

	t.Run("queueing replaces an older action for the same environment", func(t *testing.T) {
		store, _, registry, _ := setup(t)

		first, err := QueueSyncK8sRegistrySecrets(store, endpointID, registry.ID)
		require.NoError(t, err)
		second, err := QueueSyncK8sRegistrySecrets(store, endpointID, registry.ID)
		require.NoError(t, err)
		other, err := QueueSyncK8sRegistrySecrets(store, endpointID+1, registry.ID)
		require.NoError(t, err)

		queued, err := ListSyncK8sRegistrySecrets(store, registry.ID)
		require.NoError(t, err)

		ids := []portainer.PendingActionID{}
		for _, pa := range queued {
			assert.Equal(t, actions.SyncPortainerK8sRegistrySecrets, pa.Action)
			ids = append(ids, pa.ID)
		}
		assert.ElementsMatch(t, []portainer.PendingActionID{second, other}, ids)
		assert.NotEqual(t, first, second)
	})
}

// storedAction returns the action as the pending action runner reads it back
func storedAction(t *testing.T, action portainer.PendingAction) portainer.PendingAction {
	t.Helper()

	raw, err := action.MarshalJSON()
	require.NoError(t, err)

	var stored portainer.PendingAction
	require.NoError(t, json.Unmarshal(raw, &stored))

	return stored
}
