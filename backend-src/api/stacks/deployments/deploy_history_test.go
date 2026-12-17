package deployments

import (
	"errors"
	"testing"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/internal/testhelpers"
	"github.com/portainer/portainer/api/stacks/deployhistory"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGitOpsRedeployRecordsADeployment(t *testing.T) {
	t.Parallel()

	store, stackID := setupRedeployStore(t, portainer.DockerComposeStack, 51)
	ctx := deployhistory.WithRecorder(t.Context(), deployhistory.NewRecorder(store))

	require.NoError(t, RedeployWhenChanged(ctx, stackID, noopDeployer{}, store, testhelpers.NewGitService(nil, "newHash"), nil))

	entries, err := store.StackDeployment().ReadByStack(stackID)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, portainer.StackDeploymentActionRedeploy, entries[0].Action)
	require.Equal(t, portainer.StackDeploymentTriggerGitOps, entries[0].Trigger)
	require.Equal(t, portainer.StackDeploymentOutcomeSuccess, entries[0].Outcome)
	require.Equal(t, deployhistory.SystemActor, entries[0].Actor)
	require.Equal(t, "newHash", entries[0].Commit)
}

func TestGitOpsRedeployRecordsAFailedDeployment(t *testing.T) {
	t.Parallel()

	store, stackID := setupRedeployStore(t, portainer.DockerComposeStack, 52)
	ctx := deployhistory.WithRecorder(t.Context(), deployhistory.NewRecorder(store))

	deployer := failingComposeDeployer{deployErr: errors.New("pull access denied")}
	require.NoError(t, RedeployWhenChanged(ctx, stackID, deployer, store, testhelpers.NewGitService(nil, "newHash"), nil))

	entries, err := store.StackDeployment().ReadByStack(stackID)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, portainer.StackDeploymentOutcomeFailed, entries[0].Outcome)
	require.NotContains(t, entries[0].Message, "pull access denied")
}

func TestWebhookRedeployRecordsADeployment(t *testing.T) {
	t.Parallel()

	store, stackID := setupRedeployStore(t, portainer.DockerComposeStack, 53)
	ctx := deployhistory.WithRecorder(t.Context(), deployhistory.NewRecorder(store))

	require.NoError(t, RedeployWhenChangedFromWebhook(ctx, stackID, noopDeployer{}, store, testhelpers.NewGitService(nil, "newHash"), nil))

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		entries, err := store.StackDeployment().ReadByStack(stackID)
		if assert.NoError(c, err) && assert.Len(c, entries, 1) {
			assert.Equal(c, portainer.StackDeploymentTriggerWebhook, entries[0].Trigger)
			assert.Equal(c, portainer.StackDeploymentOutcomeSuccess, entries[0].Outcome)
		}
	}, 5*time.Second, 10*time.Millisecond)
}
