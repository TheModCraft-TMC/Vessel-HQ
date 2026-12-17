package deployments

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/internal/testhelpers"
	"github.com/portainer/portainer/api/stacks/checkoutlock"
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

// A GitOps poll that waits while a manual redeploy holds the checkout sees that
// deployment once it gets the checkout, and neither fetches nor deploys.
func TestAGitOpsPollWaitingForTheCheckoutSkipsADeployingStack(t *testing.T) {
	t.Parallel()

	store, stackID := setupRedeployStore(t, portainer.DockerComposeStack, 54)
	ctx := deployhistory.WithRecorder(t.Context(), deployhistory.NewRecorder(store))
	git := &countingGitService{GitService: testhelpers.NewGitService(nil, "newHash")}

	unlock := checkoutlock.Lock(stackID)
	done := make(chan error, 1)
	go func() {
		done <- RedeployWhenChanged(ctx, stackID, noopDeployer{}, store, git, nil)
	}()

	time.Sleep(200 * time.Millisecond)
	require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		stored, err := tx.Stack().Read(stackID)
		if err != nil {
			return err
		}
		stored.Status = portainer.StackStatusDeploying

		return tx.Stack().Update(stackID, stored)
	}))
	unlock()
	require.NoError(t, <-done)

	require.Zero(t, git.calls.Load(), "nothing was fetched")
	require.NoError(t, store.ViewTx(func(tx dataservices.DataStoreTx) error {
		after, err := tx.Stack().Read(stackID)
		require.NoError(t, err)
		require.Equal(t, portainer.StackStatusDeploying, after.Status)

		return nil
	}))

	entries, err := store.StackDeployment().ReadByStack(stackID)
	require.NoError(t, err)
	require.Empty(t, entries)
}

// countingGitService counts the fetches of the repository.
type countingGitService struct {
	portainer.GitService
	calls atomic.Int32
}

func (g *countingGitService) LatestCommitID(ctx context.Context, repositoryURL, referenceName, username, password string, tlsSkipVerify bool) (string, error) {
	g.calls.Add(1)

	return g.GitService.LatestCommitID(ctx, repositoryURL, referenceName, username, password, tlsSkipVerify)
}
