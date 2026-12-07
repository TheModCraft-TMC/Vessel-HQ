package deployments

import (
	"context"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/internal/testhelpers"
	"github.com/portainer/portainer/api/stacks/updatehistory"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type failingComposeDeployer struct {
	noopDeployer
	deployErr error
}

func (f failingComposeDeployer) DeployComposeStack(context.Context, *portainer.Stack, *portainer.Endpoint, []portainer.Registry, bool, bool, bool) error {
	return f.deployErr
}

func stackHistory(t require.TestingT, store dataservices.DataStore, stackID portainer.StackID) []portainer.ImageUpdateHistoryEntry {
	entries, err := store.ImageUpdateHistory().ReadByStack(stackID)
	require.NoError(t, err)

	return entries
}

func TestGitOpsUpdateRecordsHistory(t *testing.T) {
	t.Parallel()

	store, stackID := setupRedeployStore(t, portainer.DockerComposeStack, 21)

	err := RedeployWhenChanged(t.Context(), stackID, noopDeployer{}, store, testhelpers.NewGitService(nil, "newHash"), nil)
	require.NoError(t, err)

	entries := stackHistory(t, store, stackID)
	require.Len(t, entries, 1)
	require.Equal(t, portainer.ImageUpdateTriggerGitOps, entries[0].Trigger)
	require.Equal(t, portainer.ImageUpdateOutcomeSuccess, entries[0].Outcome)
	require.Equal(t, updatehistory.SystemActor, entries[0].Actor)
	require.Zero(t, entries[0].ActorUserID)
	require.NotZero(t, entries[0].FinishedAt)

	logs, err := store.ActivityLog().ReadAll()
	require.NoError(t, err)
	require.Len(t, logs, 1)
	require.Equal(t, "image.update.success", logs[0].Action)
	require.Equal(t, updatehistory.ActivityContext, logs[0].Context)
	payload, err := base64.StdEncoding.DecodeString(logs[0].Payload)
	require.NoError(t, err)
	require.Contains(t, string(payload), `"trigger":"gitops"`)
}

func TestGitOpsFailedDeployIsRecordedAsFailed(t *testing.T) {
	t.Parallel()

	store, stackID := setupRedeployStore(t, portainer.DockerComposeStack, 22)

	deployer := failingComposeDeployer{deployErr: errors.New("pull access denied")}
	err := RedeployWhenChanged(t.Context(), stackID, deployer, store, testhelpers.NewGitService(nil, "newHash"), nil)
	require.NoError(t, err)

	entries := stackHistory(t, store, stackID)
	require.Len(t, entries, 1)
	require.Equal(t, portainer.ImageUpdateOutcomeFailed, entries[0].Outcome)
	require.NotContains(t, entries[0].Message, "pull access denied", "deployment errors are not copied into history")
}

func TestWebhookUpdateRecordsHistory(t *testing.T) {
	t.Parallel()

	store, stackID := setupRedeployStore(t, portainer.DockerComposeStack, 23)

	err := RedeployWhenChangedFromWebhook(t.Context(), stackID, noopDeployer{}, store, testhelpers.NewGitService(nil, "newHash"), nil)
	require.NoError(t, err)

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		entries := stackHistory(c, store, stackID)
		if assert.Len(c, entries, 1) {
			assert.Equal(c, portainer.ImageUpdateTriggerWebhook, entries[0].Trigger)
			assert.Equal(c, portainer.ImageUpdateOutcomeSuccess, entries[0].Outcome)
		}
	}, 5*time.Second, 10*time.Millisecond)
}

func TestGitOpsWithoutChangesRecordsNothing(t *testing.T) {
	t.Parallel()

	store, stackID := setupRedeployStore(t, portainer.DockerComposeStack, 24)

	// The same commit as the artifact: nothing to deploy
	err := RedeployWhenChanged(t.Context(), stackID, noopDeployer{}, store, testhelpers.NewGitService(nil, ""), nil)
	require.NoError(t, err)
	require.Empty(t, stackHistory(t, store, stackID))
}
