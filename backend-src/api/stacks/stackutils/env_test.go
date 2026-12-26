package stackutils

import (
	"os"
	"path/filepath"
	"strings"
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

	for _, removeUnsure := range []bool{false, true} {
		dataRoot := t.TempDir()
		write := func(dir, content string) string {
			path := filesystem.JoinPaths(dataRoot, "compose", dir, "stack.env")
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
			require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
			return path
		}

		marked := GeneratedEnvFileMarker + "A=1\n"
		vars := []portainer.Pair{{Name: "A", Value: "1"}}

		// Project paths point to another data folder, as after a move or a restore: the folder is
		// found from the stack ID
		elsewhere := filesystem.JoinPaths(t.TempDir(), "compose")
		stacks := []portainer.Stack{
			{ID: 1, Type: portainer.DockerComposeStack, ProjectPath: elsewhere + "/1"},                                                                               // marked, no variables left
			{ID: 2, Type: portainer.DockerComposeStack, ProjectPath: elsewhere + "/2", WorkflowID: 1, Env: vars},                                                     // older version's file
			{ID: 3, Type: portainer.DockerComposeStack, ProjectPath: elsewhere + "/3", WorkflowID: 1, SecretMappings: []portainer.StackSecretMapping{{SourceID: 1}}}, // older version's file
			{ID: 4, Type: portainer.DockerComposeStack, ProjectPath: elsewhere + "/4", WorkflowID: 1},                                                                // Git stack, no variables: repository's file or older version's, unsure
			{ID: 5, Type: portainer.DockerComposeStack, ProjectPath: elsewhere + "/5", FromAppTemplate: true},                                                        // detached Git stack, variables cleared: unsure
			{ID: 6, Type: portainer.DockerSwarmStack, ProjectPath: elsewhere + "/6", Env: vars},                                                                      // Swarm writes none
			{ID: 7, Type: portainer.DockerComposeStack, ProjectPath: elsewhere + "/7", Env: vars},                                                                    // no file
			{ID: 8, Type: portainer.DockerComposeStack, WorkflowID: 1, SupportRelativePath: true, FilesystemPath: "/srv", Env: vars},                                 // older version's file: images were pulled here
			{ID: 9, Type: portainer.DockerComposeStack, Env: vars},                                                                                                   // stack.env is a folder
			{ID: 10, Type: portainer.DockerComposeStack},                                                                                                             // editor stack, variables cleared: older version's file
		}

		removed := []string{write("1", marked), write("2", "A=1\n"), write("3", "A=1\n"), write("2-old", marked), write("99", marked), write("8", "A=1\n"), write("10", "A=1\n")}
		kept := []string{write("6", "A=1\n"), write("98", "A=1\n"), write("9/stack.env", "A=1\n")}
		unsure := []string{write("4", "FROM_REPO=1\n"), write("4-old", "FROM_REPO=1\n"), write("5", "A=1\n")}
		require.NoError(t, os.WriteFile(filesystem.JoinPaths(dataRoot, "compose", "not-a-folder"), nil, 0o600))

		require.NoError(t, RemoveGeneratedEnvFiles(stacks, dataRoot, removeUnsure))

		for _, path := range removed {
			assert.NoFileExists(t, path)
		}
		for _, path := range kept {
			assert.FileExists(t, path)
		}
		for _, path := range unsure {
			if removeUnsure {
				assert.NoFileExists(t, path)
			} else {
				assert.FileExists(t, path)
			}
		}
	}
}

func TestRemoveGeneratedEnvFiles_NoComposeFolder(t *testing.T) {
	t.Parallel()

	require.NoError(t, RemoveGeneratedEnvFiles([]portainer.Stack{{ID: 1, Type: portainer.DockerComposeStack}}, t.TempDir(), true))
}

func TestCopyDefaultEnvFile_DropsByteOrderMark(t *testing.T) {
	t.Parallel()

	path := filesystem.JoinPaths(t.TempDir(), ".env")
	require.NoError(t, os.WriteFile(path, []byte(utf8BOM+"A=1\n"), 0o600))

	var out strings.Builder
	require.NoError(t, copyDefaultEnvFile(&out, path))
	require.Equal(t, "A=1\n\n", out.String())
}

func TestRemoveGeneratedEnvFiles_ReadError(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("root can read any file")
	}

	dataRoot := t.TempDir()
	path := filesystem.JoinPaths(dataRoot, "compose", "1", "stack.env")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte("A=1\n"), 0o000))

	err := RemoveGeneratedEnvFiles([]portainer.Stack{{ID: 1, Type: portainer.DockerComposeStack}}, dataRoot, true)
	require.Error(t, err)
	require.FileExists(t, path)
}
