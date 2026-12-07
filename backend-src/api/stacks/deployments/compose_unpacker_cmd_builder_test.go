package deployments

import (
	"slices"
	"strings"
	"testing"

	portainer "github.com/portainer/portainer/api"
	gittypes "github.com/portainer/portainer/api/git/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildDeployCmdKeepFiles(t *testing.T) {
	t.Parallel()

	cmd := buildDeployCmd(testRemoteStack(), testKeepFilesOptions(), nil)

	assert.Equal(t, []string{
		"deploy",
		"--flat",
		"-k",
		"--",
		"https://github.com/example/stack",
		"refs/heads/main",
		"my-stack",
		"/mnt/stacks",
		"docker-compose.yml",
	}, cmd)
}

func TestBuildDeployCmdDoesNotKeepFilesByDefault(t *testing.T) {
	t.Parallel()

	opts := testKeepFilesOptions()
	opts.keepFiles = false
	cmd := buildDeployCmd(testRemoteStack(), opts, nil)

	assert.NotContains(t, cmd, "-k")
}

func TestBuildDeployCmdDoesNotUseFlatByDefault(t *testing.T) {
	t.Parallel()

	opts := testKeepFilesOptions()
	opts.flat = false
	cmd := buildDeployCmd(testRemoteStack(), opts, nil)

	assert.NotContains(t, cmd, "--flat")
}

func TestBuildDeployCmdSourceDir(t *testing.T) {
	t.Parallel()

	opts := testKeepFilesOptions()
	opts.sourceDir = "tmc-proxy"
	stack := testRemoteStack()
	stack.EntryPoint = "tmc-proxy/docker-compose.yml"

	cmd := buildDeployCmd(stack, opts, nil)

	assert.Equal(t, []string{
		"deploy",
		"--flat",
		"-k",
		"--source-dir",
		"tmc-proxy",
		"--",
		"https://github.com/example/stack",
		"refs/heads/main",
		"my-stack",
		"/mnt/stacks",
		"tmc-proxy/docker-compose.yml",
	}, cmd)
}

func TestBuildDeployCmdDeploymentFileOptions(t *testing.T) {
	t.Parallel()

	opts := testKeepFilesOptions()
	opts.sourceDir = "tmc-proxy"
	opts.deploymentDir = ".deployed"
	opts.cleanupDeploymentFiles = true
	stack := testRemoteStack()
	stack.EntryPoint = "tmc-proxy/docker-compose.yml"

	cmd := buildDeployCmd(stack, opts, nil)

	assert.Equal(t, []string{
		"deploy",
		"--flat",
		"-k",
		"--source-dir",
		"tmc-proxy",
		"--deployment-dir",
		".deployed",
		"--cleanup-deployment-files",
		"--",
		"https://github.com/example/stack",
		"refs/heads/main",
		"my-stack",
		"/mnt/stacks",
		"tmc-proxy/docker-compose.yml",
	}, cmd)
}

func TestBuildUndeployCmdKeepFiles(t *testing.T) {
	t.Parallel()

	cmd := buildUndeployCmd(testRemoteStack(), testKeepFilesOptions(), nil)

	assert.Equal(t, []string{
		"undeploy",
		"--flat",
		"-k",
		"--",
		"https://github.com/example/stack",
		"my-stack",
		"/mnt/stacks",
		"docker-compose.yml",
	}, cmd)
}

func TestBuildComposeStartCmdSourceDir(t *testing.T) {
	t.Parallel()

	opts := testKeepFilesOptions()
	opts.sourceDir = "tmc-proxy"
	stack := testRemoteStack()
	stack.EntryPoint = "tmc-proxy/docker-compose.yml"

	cmd := buildComposeStartCmd(stack, opts, nil)

	assert.Equal(t, []string{
		"deploy",
		"--flat",
		"-k",
		"--source-dir",
		"tmc-proxy",
		"--",
		"https://github.com/example/stack",
		"refs/heads/main",
		"my-stack",
		"/mnt/stacks",
		"tmc-proxy/docker-compose.yml",
	}, cmd)
}

func TestBuildComposeStartCmdDeploymentFileOptions(t *testing.T) {
	t.Parallel()

	opts := testKeepFilesOptions()
	opts.deploymentDir = ".deployed"
	opts.cleanupDeploymentFiles = true

	cmd := buildComposeStartCmd(testRemoteStack(), opts, nil)

	assert.Contains(t, cmd, "--deployment-dir")
	assert.Contains(t, cmd, ".deployed")
	assert.Contains(t, cmd, "--cleanup-deployment-files")
}

func TestBuildSwarmDeployCmdKeepFiles(t *testing.T) {
	t.Parallel()

	cmd := buildSwarmDeployCmd(testRemoteStack(), testKeepFilesOptions(), nil)

	assert.Equal(t, []string{
		"swarm-deploy",
		"--flat",
		"-k",
		"--",
		"https://github.com/example/stack",
		"refs/heads/main",
		"my-stack",
		"/mnt/stacks",
		"docker-compose.yml",
	}, cmd)
}

func TestBuildSwarmDeployCmdSourceDir(t *testing.T) {
	t.Parallel()

	opts := testKeepFilesOptions()
	opts.sourceDir = "tmc-proxy"
	stack := testRemoteStack()
	stack.EntryPoint = "tmc-proxy/docker-compose.yml"

	cmd := buildSwarmDeployCmd(stack, opts, nil)

	assert.Equal(t, []string{
		"swarm-deploy",
		"--flat",
		"-k",
		"--source-dir",
		"tmc-proxy",
		"--",
		"https://github.com/example/stack",
		"refs/heads/main",
		"my-stack",
		"/mnt/stacks",
		"tmc-proxy/docker-compose.yml",
	}, cmd)
}

func TestBuildSwarmDeployCmdPreservesRelativePathsWithRepullAndForceRedeploy(t *testing.T) {
	t.Parallel()

	opts := testKeepFilesOptions()
	opts.sourceDir = "tmc-proxy"
	opts.deploymentDir = ".deployed"
	opts.pullImage = true
	opts.forceRecreate = true
	opts.prune = true
	stack := testRemoteStack()
	stack.EntryPoint = "tmc-proxy/docker-compose.yml"

	cmd := buildSwarmDeployCmd(stack, opts, nil)
	assert.Contains(t, cmd, "--source-dir")
	assert.Contains(t, cmd, "tmc-proxy")
	assert.Contains(t, cmd, "--deployment-dir")
	assert.Contains(t, cmd, ".deployed")
	assert.Contains(t, cmd, "-f")
	assert.Contains(t, cmd, "--force-recreate")
	assert.Contains(t, cmd, "-r")
}

func TestBuildSwarmDeployCmdDeploymentFileOptions(t *testing.T) {
	t.Parallel()

	opts := testKeepFilesOptions()
	opts.deploymentDir = ".deployed"
	opts.cleanupDeploymentFiles = true

	cmd := buildSwarmDeployCmd(testRemoteStack(), opts, nil)

	assert.Contains(t, cmd, "--deployment-dir")
	assert.Contains(t, cmd, ".deployed")
	assert.Contains(t, cmd, "--cleanup-deployment-files")
}

func TestBuildSwarmUndeployCmdKeepFiles(t *testing.T) {
	t.Parallel()

	cmd := buildSwarmUndeployCmd(testRemoteStack(), testKeepFilesOptions(), nil)

	assert.Equal(t, []string{
		"swarm-undeploy",
		"--flat",
		"-k",
		"my-stack",
		"/mnt/stacks",
	}, cmd)
}

func TestBuildSwarmStartCmdSourceDir(t *testing.T) {
	t.Parallel()

	opts := testKeepFilesOptions()
	opts.sourceDir = "tmc-proxy"
	stack := testRemoteStack()
	stack.EntryPoint = "tmc-proxy/docker-compose.yml"

	cmd := buildSwarmStartCmd(stack, opts, nil)

	assert.Equal(t, []string{
		"swarm-deploy",
		"-f",
		"-r",
		"--flat",
		"-k",
		"--source-dir",
		"tmc-proxy",
		"--",
		"https://github.com/example/stack",
		"refs/heads/main",
		"my-stack",
		"/mnt/stacks",
		"tmc-proxy/docker-compose.yml",
	}, cmd)
}

func TestBuildSwarmStartCmdDeploymentFileOptions(t *testing.T) {
	t.Parallel()

	opts := testKeepFilesOptions()
	opts.deploymentDir = ".deployed"
	opts.cleanupDeploymentFiles = true

	cmd := buildSwarmStartCmd(testRemoteStack(), opts, nil)

	assert.Contains(t, cmd, "--deployment-dir")
	assert.Contains(t, cmd, ".deployed")
	assert.Contains(t, cmd, "--cleanup-deployment-files")
}

func testRemoteStack() *portainer.Stack {
	return &portainer.Stack{
		Name:       "my-stack",
		EntryPoint: "docker-compose.yml",
	}
}

func testKeepFilesOptions() unpackerCmdBuilderOptions {
	return unpackerCmdBuilderOptions{
		keepFiles:          true,
		flat:               true,
		composeDestination: "/mnt/stacks",
		gitConfig: &gittypes.RepoConfig{
			URL:           "https://github.com/example/stack",
			ReferenceName: "refs/heads/main",
		},
	}
}

// Compose file names come from the repository: one shaped like an option must stay positional
func TestBuildCmdsKeepOptionShapedComposeFilesAfterSeparator(t *testing.T) {
	t.Parallel()

	stack := testRemoteStack()
	stack.EntryPoint = "--git-commit=0000000000000000000000000000000000000000"
	stack.AdditionalFiles = []string{"--env=INJECTED=1", "-v"}

	for _, operation := range []StackRemoteOperation{OperationDeploy, OperationComposeStart, OperationSwarmDeploy, OperationSwarmStart, OperationUndeploy, OperationComposeStop} {
		cmd := funcmap[operation](stack, testKeepFilesOptions(), nil)

		separator := slices.Index(cmd, "--")
		require.GreaterOrEqual(t, separator, 0, operation)
		assert.Equal(t, "https://github.com/example/stack", cmd[separator+1], operation)
		assert.Equal(t, []string{stack.EntryPoint, "--env=INJECTED=1", "-v"}, cmd[len(cmd)-3:], operation)
		assert.Equal(t, 1, strings.Count(strings.Join(cmd, "\x00"), "--git-commit=0000000000000000000000000000000000000000"), operation)
	}
}
