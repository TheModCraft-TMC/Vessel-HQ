package stackutils_test

import (
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/datastore"
	"github.com/portainer/portainer/api/stacks/stackutils"

	"github.com/stretchr/testify/require"
)

func TestImageOverrides(t *testing.T) {
	t.Parallel()

	require.Nil(t, stackutils.ImageOverrides(nil))
	require.Nil(t, stackutils.ImageOverrides(&portainer.Stack{}))
	require.Equal(t, map[string]string{"web": "nginx@sha256:a"}, stackutils.ImageOverrides(&portainer.Stack{ImagePins: map[string]portainer.StackImagePin{
		"web":   {Image: "nginx@sha256:a"},
		"empty": {},
	}}))
}

func TestSelectedServices(t *testing.T) {
	t.Parallel()

	require.Nil(t, stackutils.SelectedServices(t.Context()))
	require.Nil(t, stackutils.SelectedServices(stackutils.WithSelectedServices(t.Context(), nil)))
	require.Equal(t, []string{"web"}, stackutils.SelectedServices(stackutils.WithSelectedServices(t.Context(), []string{"web"})))
}

// A deployment that read the stack before a rollback pinned it must not write the
// stack back without the pins, nor bring back pins cleared meanwhile.
func TestKeepStoredImagePinsTx(t *testing.T) {
	t.Parallel()

	_, store := datastore.MustNewTestStore(t, false, false)
	pins := map[string]portainer.StackImagePin{"web": {Image: "nginx@sha256:a"}}
	require.NoError(t, store.Stack().Create(&portainer.Stack{ID: 1, Name: "demo", ImagePins: pins}))

	stale := &portainer.Stack{ID: 1, Name: "demo", Status: portainer.StackStatusActive}
	require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		if err := stackutils.KeepStoredImagePinsTx(tx, stale); err != nil {
			return err
		}

		return tx.Stack().Update(stale.ID, stale)
	}))

	stored, err := store.Stack().Read(1)
	require.NoError(t, err)
	require.Equal(t, pins, stored.ImagePins)
	require.Equal(t, portainer.StackStatusActive, stored.Status)
}
