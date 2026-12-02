package deployments

import (
	"errors"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/internal/testhelpers"

	"github.com/stretchr/testify/require"
)

// A poll of a stack that also has a webhook finishes its git work before returning, so it can use
// the poll's shared clones. Only real webhook calls finish in the background, which
// Test_redeployWhenChanged_InactiveStack covers.
func Test_redeployWhenChanged_PollOfWebhookStackIsSynchronous(t *testing.T) {
	t.Parallel()

	store, stackID := setupRedeployStore(t, portainer.DockerComposeStack, 11)

	err := store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		stack, err := tx.Stack().Read(stackID)
		if err != nil {
			return err
		}

		stack.Status = portainer.StackStatusActive
		stack.AutoUpdate = &portainer.AutoUpdateSettings{Webhook: "webhook-id"}

		return tx.Stack().Update(stackID, stack)
	})
	require.NoError(t, err)

	cloneErr := errors.New("failed to clone")
	gitService := testhelpers.NewGitService(cloneErr, "newHash")

	err = RedeployWhenChanged(t.Context(), stackID, noopDeployer{}, store, gitService, nil)
	require.ErrorIs(t, err, cloneErr, "the poll must return the result of its git work")
}
