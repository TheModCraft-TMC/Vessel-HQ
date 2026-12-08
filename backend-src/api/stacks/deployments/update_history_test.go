package deployments

import (
	"context"
	"encoding/base64"
	"errors"
	"sync/atomic"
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

type countingDeployer struct {
	noopDeployer
	calls *atomic.Int32
}

func (c countingDeployer) DeployComposeStack(context.Context, *portainer.Stack, *portainer.Endpoint, []portainer.Registry, bool, bool, bool) error {
	c.calls.Add(1)
	return nil
}

// staticInspector reports the same running workloads every time.
type staticInspector []updatehistory.Workload

func (s staticInspector) Workloads(context.Context, *portainer.Endpoint, *portainer.Stack) ([]updatehistory.Workload, error) {
	return s, nil
}

func withHistory(t *testing.T, store dataservices.DataStore, inspector updatehistory.Inspector) context.Context {
	t.Helper()

	return updatehistory.WithRecorder(t.Context(), updatehistory.NewRecorder(store, inspector))
}

func stackHistory(t require.TestingT, store dataservices.DataStore, stackID portainer.StackID) []portainer.ImageUpdateHistoryEntry {
	entries, err := store.ImageUpdateHistory().ReadByStack(stackID)
	require.NoError(t, err)

	return entries
}

func TestGitOpsUpdateRecordsHistory(t *testing.T) {
	t.Parallel()

	store, stackID := setupRedeployStore(t, portainer.DockerComposeStack, 21)

	err := RedeployWhenChanged(withHistory(t, store, nil), stackID, noopDeployer{}, store, testhelpers.NewGitService(nil, "newHash"), nil)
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
	err := RedeployWhenChanged(withHistory(t, store, nil), stackID, deployer, store, testhelpers.NewGitService(nil, "newHash"), nil)
	require.NoError(t, err)

	entries := stackHistory(t, store, stackID)
	require.Len(t, entries, 1)
	require.Equal(t, portainer.ImageUpdateOutcomeFailed, entries[0].Outcome)
	require.NotContains(t, entries[0].Message, "pull access denied", "deployment errors are not copied into history")
}

func TestWebhookUpdateRecordsHistory(t *testing.T) {
	t.Parallel()

	store, stackID := setupRedeployStore(t, portainer.DockerComposeStack, 23)

	err := RedeployWhenChangedFromWebhook(withHistory(t, store, nil), stackID, noopDeployer{}, store, testhelpers.NewGitService(nil, "newHash"), nil)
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
	err := RedeployWhenChanged(withHistory(t, store, nil), stackID, noopDeployer{}, store, testhelpers.NewGitService(nil, ""), nil)
	require.NoError(t, err)
	require.Empty(t, stackHistory(t, store, stackID))
}

func TestForcedGitOpsRepullWithoutNewImageRecordsNothing(t *testing.T) {
	t.Parallel()

	store, stackID := setupRedeployStore(t, portainer.DockerComposeStack, 25)
	require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		stack, err := tx.Stack().Read(stackID)
		if err != nil {
			return err
		}
		stack.AutoUpdate = &portainer.AutoUpdateSettings{ForceUpdate: true, ForcePullImage: true}

		return tx.Stack().Update(stackID, stack)
	}))

	running := staticInspector{{Key: "1/web/nginx", Name: "nginx", Kind: updatehistory.KindComposeService, Image: "nginx:latest", Digest: "sha256:aaaa", Converged: true}}
	ctx := withHistory(t, store, running)
	deployer := countingDeployer{calls: &atomic.Int32{}}
	for range 2 {
		require.NoError(t, RedeployWhenChanged(ctx, stackID, deployer, store, testhelpers.NewGitService(nil, ""), nil))
	}
	require.Equal(t, int32(2), deployer.calls.Load(), "both polls redeployed")

	require.Empty(t, stackHistory(t, store, stackID))
	logs, err := store.ActivityLog().ReadAll()
	require.NoError(t, err)
	require.Empty(t, logs)
}

// pinCapturingDeployer records the pins of the stack each deployment gets.
type pinCapturingDeployer struct {
	noopDeployer
	pins *atomic.Pointer[map[string]portainer.StackImagePin]
}

func (d pinCapturingDeployer) DeployComposeStack(_ context.Context, stack *portainer.Stack, _ *portainer.Endpoint, _ []portainer.Registry, _, _, _ bool) error {
	pins := stack.ImagePins
	d.pins.Store(&pins)

	return nil
}

// pinningGitService sets pins while GitOps fetches the repository, the way a
// rollback started meanwhile would.
type pinningGitService struct {
	portainer.GitService
	pin func()
}

func (g pinningGitService) LatestCommitID(ctx context.Context, repositoryURL, referenceName, username, password string, tlsSkipVerify bool) (string, error) {
	g.pin()

	return g.GitService.LatestCommitID(ctx, repositoryURL, referenceName, username, password, tlsSkipVerify)
}

// A Git sync of a pinned stack deploys the pinned images and keeps the pins,
// including pins set while the repository was fetched.
func TestGitOpsKeepsImagePins(t *testing.T) {
	t.Parallel()

	store, stackID := setupRedeployStore(t, portainer.DockerComposeStack, 26)
	pins := map[string]portainer.StackImagePin{"web": {Image: "nginx:1.27@sha256:aaaa", Digest: "sha256:aaaa"}}

	git := pinningGitService{GitService: testhelpers.NewGitService(nil, "newHash"), pin: func() {
		require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
			stack, err := tx.Stack().Read(stackID)
			if err != nil {
				return err
			}
			stack.ImagePins = pins

			return tx.Stack().Update(stackID, stack)
		}))
	}}

	deployer := pinCapturingDeployer{pins: &atomic.Pointer[map[string]portainer.StackImagePin]{}}
	require.NoError(t, RedeployWhenChanged(t.Context(), stackID, deployer, store, git, nil))

	deployed := deployer.pins.Load()
	require.NotNil(t, deployed, "the stack was deployed")
	require.Equal(t, pins, *deployed)

	var stack *portainer.Stack
	require.NoError(t, store.ViewTx(func(tx dataservices.DataStoreTx) error {
		var err error
		stack, err = tx.Stack().Read(stackID)
		return err
	}))
	require.Equal(t, pins, stack.ImagePins)
	require.Equal(t, portainer.StackStatusActive, stack.Status)
}

// A Git sync that finds another deployment started while it fetched the
// repository, such as a rollback, does not deploy over it or copy its pins.
func TestGitOpsSkipsWhileAnotherDeploymentRuns(t *testing.T) {
	t.Parallel()

	store, stackID := setupRedeployStore(t, portainer.DockerComposeStack, 27)
	git := pinningGitService{GitService: testhelpers.NewGitService(nil, "newHash"), pin: func() {
		require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
			stack, err := tx.Stack().Read(stackID)
			if err != nil {
				return err
			}
			stack.Status = portainer.StackStatusDeploying
			stack.ImagePins = map[string]portainer.StackImagePin{"web": {Image: "nginx@sha256:aaaa"}}

			return tx.Stack().Update(stackID, stack)
		}))
	}}

	deployer := pinCapturingDeployer{pins: &atomic.Pointer[map[string]portainer.StackImagePin]{}}
	require.NoError(t, RedeployWhenChanged(t.Context(), stackID, deployer, store, git, nil))
	require.Nil(t, deployer.pins.Load(), "nothing was deployed")

	var stack *portainer.Stack
	require.NoError(t, store.ViewTx(func(tx dataservices.DataStoreTx) error {
		var err error
		stack, err = tx.Stack().Read(stackID)
		return err
	}))
	require.Equal(t, portainer.StackStatusDeploying, stack.Status, "the other deployment's status is left alone")
}

// A Git sync of a stack another deployment is deploying does not even fetch: the
// files that deployment reads must not change under it.
func TestGitOpsDoesNotFetchWhileAnotherDeploymentRuns(t *testing.T) {
	t.Parallel()

	store, stackID := setupRedeployStore(t, portainer.DockerComposeStack, 28)
	require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		stack, err := tx.Stack().Read(stackID)
		if err != nil {
			return err
		}
		stack.Status = portainer.StackStatusDeploying

		return tx.Stack().Update(stackID, stack)
	}))

	fetched := false
	git := pinningGitService{GitService: testhelpers.NewGitService(nil, "newHash"), pin: func() { fetched = true }}
	deployer := pinCapturingDeployer{pins: &atomic.Pointer[map[string]portainer.StackImagePin]{}}

	// The poll runs synchronously; webhooks share the same second stage
	require.NoError(t, RedeployWhenChanged(t.Context(), stackID, deployer, store, git, nil))
	require.False(t, fetched, "the repository was not fetched")
	require.Nil(t, deployer.pins.Load(), "nothing was deployed")
}
