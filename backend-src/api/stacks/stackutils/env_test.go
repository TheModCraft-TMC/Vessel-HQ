package stackutils

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/filesystem"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildEnvMap_Priority(t *testing.T) {
	t.Setenv("HOST_PORT", "1111")

	tmpDir := t.TempDir()
	err := os.WriteFile(filesystem.JoinPaths(tmpDir, ".env"), []byte("HOST_PORT=2222\n"), 0o600)
	require.NoError(t, err)

	stack := &portainer.Stack{
		ProjectPath: tmpDir,
		EntryPoint:  "docker-compose.yml",
		Env:         []portainer.Pair{{Name: "HOST_PORT", Value: "3333"}},
	}

	env, err := BuildEnvMap(stack)
	require.NoError(t, err)
	require.Equal(t, "3333", env["HOST_PORT"])
}

func TestBuildEnvMap_EmptyStackEnv(t *testing.T) {
	t.Setenv("PORTAINER_TEST_HOST_PORT", "1111")
	t.Setenv("HOST_PORT", "2222")

	stack := &portainer.Stack{
		ProjectPath: t.TempDir(),
		EntryPoint:  "docker-compose.yml",
	}

	env, err := BuildEnvMap(stack)
	require.NoError(t, err)
	require.Equal(t, "1111", env["PORTAINER_TEST_HOST_PORT"])
	require.NotContains(t, env, "HOST_PORT", "the deployer interpolates without other process variables")
}

func TestBuildEnvMap_VariableExpansionFromProcessEnv(t *testing.T) {
	t.Setenv("PORTAINER_TEST_HOST_PORT", "3000")
	t.Setenv("HOST_PORT", "4000")

	stack := &portainer.Stack{
		ProjectPath: t.TempDir(),
		EntryPoint:  "docker-compose.yml",
		Env: []portainer.Pair{
			{Name: "GREETING", Value: "port-is-${PORTAINER_TEST_HOST_PORT}"},
			{Name: "OTHER", Value: "port-is-${HOST_PORT}"},
		},
	}

	env, err := BuildEnvMap(stack)
	require.NoError(t, err)
	require.Equal(t, "port-is-3000", env["GREETING"])
	require.Equal(t, "port-is-", env["OTHER"])
}

// The deployer loads PORTAINER_* and COMPOSE_* process variables before the stack env file
// and does not let the env file override them, so validation must see the process values
func TestBuildEnvMap_ProcessVariablesWinOverStackVariables(t *testing.T) {
	t.Setenv("PORTAINER_TEST_PRIVILEGED", "true")
	t.Setenv("COMPOSE_TEST_NETWORK_MODE", "host")

	tmpDir := t.TempDir()
	require.NoError(t, os.WriteFile(filesystem.JoinPaths(tmpDir, ".env"), []byte("PORTAINER_TEST_PRIVILEGED=false\n"), 0o600))

	stack := &portainer.Stack{
		ProjectPath: tmpDir,
		EntryPoint:  "docker-compose.yml",
		Env: []portainer.Pair{
			{Name: "PORTAINER_TEST_PRIVILEGED", Value: "false"},
			{Name: "COMPOSE_TEST_NETWORK_MODE", Value: "bridge"},
		},
	}

	env, err := BuildEnvMap(stack)
	require.NoError(t, err)
	require.Equal(t, "true", env["PORTAINER_TEST_PRIVILEGED"])
	require.Equal(t, "host", env["COMPOSE_TEST_NETWORK_MODE"])

	// The compose unpacker gets the stack variables and none of this process's variables
	stack.WorkflowID = 1
	stack.SupportRelativePath = true
	stack.FilesystemPath = "/mnt/stacks"

	env, err = BuildEnvMap(stack)
	require.NoError(t, err)
	require.Equal(t, "false", env["PORTAINER_TEST_PRIVILEGED"])
	require.Equal(t, "bridge", env["COMPOSE_TEST_NETWORK_MODE"])
}

func TestBuildEnvMap_QuotedValue(t *testing.T) {
	stack := &portainer.Stack{
		ProjectPath: t.TempDir(),
		EntryPoint:  "docker-compose.yml",
		Env:         []portainer.Pair{{Name: "API_PORT", Value: `"8005"`}},
	}

	env, err := BuildEnvMap(stack)
	require.NoError(t, err)
	require.Equal(t, "8005", env["API_PORT"])
}

func TestBuildEnvMap_InvalidStackEnv_ReturnsError(t *testing.T) {
	stack := &portainer.Stack{
		ProjectPath: t.TempDir(),
		EntryPoint:  "docker-compose.yml",
		Env:         []portainer.Pair{{Name: "API_PORT", Value: `"unterminated`}},
	}

	env, err := BuildEnvMap(stack)
	require.ErrorContains(t, err, "failed to parse stack environment variables")
	require.Nil(t, env)
}

func TestRemoveGeneratedEnvFiles(t *testing.T) {
	t.Parallel()

	dataPath := t.TempDir()
	copyRoot := t.TempDir()

	project := func(id portainer.StackID) string {
		return filesystem.JoinPaths(dataPath, "compose", strconv.Itoa(int(id)))
	}
	writeCopy := func(id portainer.StackID) string {
		path := filesystem.JoinPaths(copyRoot, "compose", strconv.Itoa(int(id)), "stack.env")
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte("A=1\n"), 0o600))
		return path
	}

	stacks := []portainer.Stack{
		{ID: 1, Type: portainer.DockerComposeStack, ProjectPath: project(1)},
		{ID: 2, Type: portainer.DockerComposeStack, ProjectPath: project(2), WorkflowID: 1, Env: []portainer.Pair{{Name: "A", Value: "1"}}},
		{ID: 3, Type: portainer.DockerComposeStack, ProjectPath: project(3), WorkflowID: 1, SecretMappings: []portainer.StackSecretMapping{{SourceID: 1}}},
		{ID: 4, Type: portainer.DockerComposeStack, ProjectPath: project(4), WorkflowID: 1},
		{ID: 5, Type: portainer.DockerSwarmStack, ProjectPath: project(5)},
		{ID: 6, Type: portainer.DockerComposeStack, ProjectPath: filesystem.JoinPaths(t.TempDir(), "elsewhere")},
		{ID: 7, Type: portainer.DockerComposeStack, ProjectPath: project(7)},
	}

	paths := map[portainer.StackID]string{}
	for _, id := range []portainer.StackID{1, 2, 3, 4, 5} {
		paths[id] = writeCopy(id)
	}
	// Stack 6 points outside the data folder; its file under the copy must stay
	outside := filesystem.JoinPaths(copyRoot, "elsewhere", "stack.env")
	require.NoError(t, os.MkdirAll(filepath.Dir(outside), 0o700))
	require.NoError(t, os.WriteFile(outside, []byte("A=1\n"), 0o600))

	// Stack 7 has no file: that is fine
	require.NoError(t, RemoveGeneratedEnvFiles(stacks, dataPath, copyRoot))

	for _, id := range []portainer.StackID{1, 2, 3} {
		assert.NoFileExists(t, paths[id], "Vessel wrote the stack.env of stack %d", id)
	}
	assert.FileExists(t, paths[4], "a Git stack without variables keeps the repository's stack.env")
	assert.FileExists(t, paths[5], "Swarm stacks do not get a stack.env")
	assert.FileExists(t, outside)
}
