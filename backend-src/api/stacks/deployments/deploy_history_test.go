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

// A forced GitOps poll that waited for the checkout must not write back the
// commit it read before: the history would pair it with newer files.
func TestAGitOpsPollThatWaitedKeepsTheCurrentCheckoutCommit(t *testing.T) {
	t.Parallel()

	store, stackID := setupRedeployStore(t, portainer.DockerComposeStack, 55)
	ctx := deployhistory.WithRecorder(t.Context(), deployhistory.NewRecorder(store))
	require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		stack, err := tx.Stack().Read(stackID)
		if err != nil {
			return err
		}
		stack.AutoUpdate = &portainer.AutoUpdateSettings{ForceUpdate: true}
		stack.GitCheckoutCommit = "commitA"
		if err := tx.Stack().Update(stackID, stack); err != nil {
			return err
		}

		wf, err := tx.Workflow().Read(stack.WorkflowID)
		if err != nil {
			return err
		}
		wf.Artifacts[0].Files[0].Hash = "newHash" // nothing new to fetch

		return tx.Workflow().Update(wf.ID, wf)
	}))

	unlock := checkoutlock.Lock(stackID)
	done := make(chan error, 1)
	go func() {
		done <- RedeployWhenChanged(ctx, stackID, noopDeployer{}, store, testhelpers.NewGitService(nil, "newHash"), nil)
	}()

	// A manual redeploy replaces the checkout and finishes meanwhile
	time.Sleep(200 * time.Millisecond)
	require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		stack, err := tx.Stack().Read(stackID)
		if err != nil {
			return err
		}
		stack.GitCheckoutCommit = "commitB"

		return tx.Stack().Update(stackID, stack)
	}))
	unlock()
	require.NoError(t, <-done)

	require.NoError(t, store.ViewTx(func(tx dataservices.DataStoreTx) error {
		stack, err := tx.Stack().Read(stackID)
		require.NoError(t, err)
		require.Equal(t, "commitB", stack.GitCheckoutCommit)

		return nil
	}))
	entries, err := store.StackDeployment().ReadByStack(stackID)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, "commitB", entries[0].Commit)
}

// A poll for a stack that is already deploying returns at once, even while the
// checkout is held.
func TestAGitOpsPollForADeployingStackDoesNotWaitForTheCheckout(t *testing.T) {
	t.Parallel()

	store, stackID := setupRedeployStore(t, portainer.DockerComposeStack, 56)
	require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		stack, err := tx.Stack().Read(stackID)
		if err != nil {
			return err
		}
		stack.Status = portainer.StackStatusDeploying

		return tx.Stack().Update(stackID, stack)
	}))

	unlock := checkoutlock.Lock(stackID)
	defer unlock()

	git := &countingGitService{GitService: testhelpers.NewGitService(nil, "newHash")}
	start := time.Now()
	require.NoError(t, RedeployWhenChanged(t.Context(), stackID, noopDeployer{}, store, git, nil))
	require.Less(t, time.Since(start), 5*time.Second)
	require.Zero(t, git.calls.Load())
}
