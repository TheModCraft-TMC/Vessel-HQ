package deployments

import (
	"errors"
	"strings"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	gittypes "github.com/portainer/portainer/api/git/types"
	"github.com/portainer/portainer/api/internal/testhelpers"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testValidatedCommit = "0123456789abcdef0123456789abcdef01234567"

func TestBuildUnpackerCmdPassesValidatedCommit(t *testing.T) {
	t.Parallel()

	for _, operation := range []StackRemoteOperation{OperationDeploy, OperationComposeStart, OperationSwarmDeploy, OperationSwarmStart} {
		opts := testKeepFilesOptions()
		opts.gitCommit = testValidatedCommit

		cmd, _, err := (&stackDeployer{}).buildUnpackerCmdForStack(testRemoteStack(), operation, opts)
		require.NoError(t, err)
		assert.Contains(t, cmd, "--git-commit="+testValidatedCommit, operation)
		// The reference stays a reference: a commit id there fails with "reference not found"
		assert.Contains(t, cmd, "refs/heads/main", operation)
	}
}

func TestBuildUnpackerCmdTeardownHasNoInputOrCommit(t *testing.T) {
	t.Parallel()

	stack := testRemoteStack()
	stack.Env = []portainer.Pair{{Name: "DB_PASSWORD", Value: testSecretValue}}
	opts := testKeepFilesOptions()

	for _, operation := range []StackRemoteOperation{OperationUndeploy, OperationComposeStop, OperationSwarmUndeploy, OperationSwarmStop} {
		cmd, input, err := (&stackDeployer{}).buildUnpackerCmdForStack(stack, operation, opts)
		require.NoError(t, err)
		assert.Nil(t, input, operation)
		assert.NotContains(t, strings.Join(cmd, " "), testSecretValue, operation)
		assert.NotContains(t, strings.Join(cmd, " "), "--git-commit", operation)
	}
}

func TestValidatedGitCommit(t *testing.T) {
	t.Parallel()

	const artifactCommit = "89abcdef0123456789abcdef0123456789abcdef"

	t.Run("prefers the commit the running deployment cloned", func(t *testing.T) {
		t.Parallel()

		// Scheduled redeploys record the new commit here before validating, while the
		// artifact keeps the previous commit until the deployment succeeds
		stack := &portainer.Stack{CurrentDeploymentInfo: &portainer.StackDeploymentInfo{ConfigHash: strings.ToUpper(testValidatedCommit)}}
		commit, err := validatedGitCommit(stack, &gittypes.RepoConfig{ConfigHash: artifactCommit})
		require.NoError(t, err)
		assert.Equal(t, testValidatedCommit, commit)
	})

	t.Run("falls back to the commit of the first clone", func(t *testing.T) {
		t.Parallel()

		commit, err := validatedGitCommit(&portainer.Stack{}, &gittypes.RepoConfig{ConfigHash: artifactCommit})
		require.NoError(t, err)
		assert.Equal(t, artifactCommit, commit)
	})

	t.Run("fails when the commit is unknown", func(t *testing.T) {
		t.Parallel()

		for _, gitConfig := range []*gittypes.RepoConfig{nil, {}, {ConfigHash: "refs/heads/main"}, {ConfigHash: "--upload-pack=x"}} {
			_, err := validatedGitCommit(&portainer.Stack{CurrentDeploymentInfo: &portainer.StackDeploymentInfo{}}, gitConfig)
			require.Error(t, err)
		}
	})
}

// A scheduled redeploy clones the new commit, then the deployment fails: the stack's deployment
// info and artifact keep the old commit, but the files on disk are the new ones. A later start
// validates those files, so it must pin the new commit.
func TestFailedRedeployThenStartPinsTheCheckoutOnDisk(t *testing.T) {
	t.Parallel()

	const (
		oldCommit = "1111111111111111111111111111111111111111"
		newCommit = "2222222222222222222222222222222222222222"
	)

	store, stackID := setupRedeployStore(t, portainer.KubernetesStack, 31)
	require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		stack, err := tx.Stack().Read(stackID)
		if err != nil {
			return err
		}
		stack.GitCheckoutCommit = oldCommit
		stack.CurrentDeploymentInfo = &portainer.StackDeploymentInfo{ConfigHash: oldCommit}

		return tx.Stack().Update(stackID, stack)
	}))

	err := RedeployWhenChanged(t.Context(), stackID, failingDeployer{deployErr: errors.New("deploy failed")}, store, testhelpers.NewGitService(nil, newCommit), nil)
	require.NoError(t, err)

	var stored *portainer.Stack
	require.NoError(t, store.ViewTx(func(tx dataservices.DataStoreTx) error {
		var err error
		stored, err = tx.Stack().Read(stackID)

		return err
	}))
	require.Equal(t, portainer.StackStatusError, stored.Status)
	require.Equal(t, oldCommit, stored.CurrentDeploymentInfo.ConfigHash, "the failed deployment is not recorded")
	assert.Equal(t, newCommit, stored.GitCheckoutCommit, "the checkout on disk is recorded")

	commit, err := validatedGitCommit(stored, &gittypes.RepoConfig{ConfigHash: oldCommit})
	require.NoError(t, err)
	assert.Equal(t, newCommit, commit)
}

func TestValidatedGitCommitPrefersTheCheckoutCommit(t *testing.T) {
	t.Parallel()

	const checkout = "3333333333333333333333333333333333333333"

	stack := &portainer.Stack{
		GitCheckoutCommit:     checkout,
		CurrentDeploymentInfo: &portainer.StackDeploymentInfo{ConfigHash: testValidatedCommit},
	}
	commit, err := validatedGitCommit(stack, &gittypes.RepoConfig{ConfigHash: testValidatedCommit})
	require.NoError(t, err)
	assert.Equal(t, checkout, commit)
}
