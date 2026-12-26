package exec

import (
	"context"
	"errors"
	"io"
	"os"
	"testing"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/filesystem"
	"github.com/portainer/portainer/api/stacks/stackutils"
	"github.com/portainer/portainer/pkg/libstack"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_createEnvFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	tests := []struct {
		name         string
		stack        *portainer.Stack
		expected     string
		expectedFile bool
	}{
		{
			name: "should not add env file option if stack doesn't have env variables",
			stack: &portainer.Stack{
				ProjectPath: dir,
				Env:         nil,
			},
			expected: "",
		},
		{
			name: "should not add env file option if stack's env variables are empty",
			stack: &portainer.Stack{
				ProjectPath: dir,
				Env:         []portainer.Pair{},
			},
			expected: "",
		},
		{
			name: "should add env file option if stack has env variables",
			stack: &portainer.Stack{
				ProjectPath: dir,
				Env: []portainer.Pair{
					{Name: "var1", Value: "value1"},
					{Name: "var2", Value: "value2"},
				},
			},
			expected: stackutils.GeneratedEnvFileMarker + "var1=value1\nvar2=value2\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, remove, err := createEnvFile(tt.stack)
			require.NoError(t, err)
			defer remove()

			if tt.expected != "" {
				assert.Equal(t, filesystem.JoinPaths(tt.stack.ProjectPath, "stack.env"), result)

				f, _ := os.Open(filesystem.JoinPaths(dir, "stack.env"))
				content, _ := io.ReadAll(f)

				assert.Equal(t, tt.expected, string(content))
			} else {
				assert.Empty(t, result)
			}
		})
	}
}

func Test_createEnvFile_mergesDefultAndInplaceEnvVars(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	err := os.WriteFile(filesystem.JoinPaths(dir, ".env"), []byte("VAR1=VAL1\nVAR2=VAL2\n"), 0600)
	require.NoError(t, err)

	stack := &portainer.Stack{
		ProjectPath: dir,
		Env: []portainer.Pair{
			{Name: "VAR1", Value: "NEW_VAL1"},
			{Name: "VAR3", Value: "VAL3"},
		},
	}
	result, remove, err := createEnvFile(stack)
	require.NoError(t, err)
	defer remove()
	assert.Equal(t, filesystem.JoinPaths(stack.ProjectPath, "stack.env"), result)
	assert.FileExists(t, filesystem.JoinPaths(dir, "stack.env"))

	f, err := os.Open(filesystem.JoinPaths(dir, "stack.env"))
	require.NoError(t, err)

	content, err := io.ReadAll(f)
	require.NoError(t, err)

	assert.Equal(t, stackutils.GeneratedEnvFileMarker+"VAR1=VAL1\nVAR2=VAL2\n\nVAR1=NEW_VAL1\nVAR3=VAL3\n", string(content))
}

// envFileCheckingDeployer records whether stack.env, with its value, was there while Compose ran
type envFileCheckingDeployer struct {
	libstack.Deployer

	seen  []string
	check func()
}

func (d *envFileCheckingDeployer) record(options libstack.Options) {
	if d.check != nil {
		d.check()
	}

	content, err := os.ReadFile(options.EnvFilePath)
	if err != nil {
		d.seen = append(d.seen, "missing")
		return
	}

	d.seen = append(d.seen, string(content))
}

func (d *envFileCheckingDeployer) Deploy(_ context.Context, _ []string, options libstack.DeployOptions) error {
	d.record(options.Options)
	return nil
}

func (d *envFileCheckingDeployer) Pull(_ context.Context, _ []string, options libstack.Options) error {
	d.record(options)
	return errors.New("pull failed")
}

func (d *envFileCheckingDeployer) Run(_ context.Context, _ []string, _ string, options libstack.RunOptions) error {
	d.record(options.Options)
	return nil
}

// stack.env holds resolved Vault values: Compose reads it during the operation, and it is gone
// afterwards, also when the operation fails
func TestComposeStackManagerRemovesStackEnvAfterEachOperation(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	stack := &portainer.Stack{
		Name: "web", Type: portainer.DockerComposeStack, EntryPoint: "docker-compose.yml", ProjectPath: dir,
		Env: []portainer.Pair{{Name: "TOKEN", Value: "fake-resolved-value"}},
	}
	endpoint := &portainer.Endpoint{URL: "unix:///var/run/docker.sock"}
	deployer := &envFileCheckingDeployer{}
	manager := NewComposeStackManager(deployer, nil)
	envFile := filesystem.JoinPaths(dir, "stack.env")

	// A file already there, such as one a repository ships, is replaced by a private one
	require.NoError(t, os.WriteFile(envFile, []byte("OLD=1\n"), 0o644))
	deployer.check = func() {
		info, err := os.Stat(envFile)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}

	require.NoError(t, manager.Up(t.Context(), stack, endpoint, portainer.ComposeUpOptions{}))
	assert.NoFileExists(t, envFile)

	require.Error(t, manager.Pull(t.Context(), stack, endpoint, portainer.ComposeOptions{}))
	assert.NoFileExists(t, envFile)

	require.NoError(t, manager.Run(t.Context(), stack, endpoint, "web", portainer.ComposeRunOptions{}))
	assert.NoFileExists(t, envFile)

	want := stackutils.GeneratedEnvFileMarker + "TOKEN=fake-resolved-value\n"
	assert.Equal(t, []string{want, want, want}, deployer.seen)
}

func Test_portainerRegistriesToAuthConfigs(t *testing.T) {
	t.Parallel()

	t.Run("returns empty slice for empty input", func(t *testing.T) {
		t.Parallel()
		result := portainerRegistriesToAuthConfigs([]portainer.Registry{})
		require.Nil(t, result)
	})

	t.Run("uses registry URL, username and password for non-authenticated registry", func(t *testing.T) {
		t.Parallel()
		registries := []portainer.Registry{
			{URL: "registry.example.com", Username: "user", Password: "pass", Authentication: false},
		}
		result := portainerRegistriesToAuthConfigs(registries)
		require.Len(t, result, 1)
		require.Equal(t, "registry.example.com", result[0].ServerAddress)
		require.Equal(t, "user", result[0].Username)
		require.Equal(t, "pass", result[0].Password)
	})

	t.Run("uses username and password for authenticated non-ECR registry", func(t *testing.T) {
		t.Parallel()
		registries := []portainer.Registry{
			{URL: "registry.example.com", Username: "user", Password: "pass", Authentication: true, Type: portainer.CustomRegistry},
		}
		result := portainerRegistriesToAuthConfigs(registries)
		require.Len(t, result, 1)
		require.Equal(t, "user", result[0].Username)
		require.Equal(t, "pass", result[0].Password)
	})

	t.Run("parses ECR access token for authenticated ECR registry with valid token", func(t *testing.T) {
		t.Parallel()
		registries := []portainer.Registry{
			{
				URL:               "123456789.dkr.ecr.us-east-1.amazonaws.com",
				Username:          "AKIAIOSFODNN7EXAMPLE",
				Password:          "secretkey",
				Authentication:    true,
				Type:              portainer.EcrRegistry,
				Ecr:               portainer.EcrData{Region: "us-east-1"},
				AccessToken:       "AWS:ecr-password",
				AccessTokenExpiry: time.Now().Add(time.Hour).Unix(),
			},
		}
		result := portainerRegistriesToAuthConfigs(registries)
		require.Len(t, result, 1)
		require.Equal(t, "AWS", result[0].Username)
		require.Equal(t, "ecr-password", result[0].Password)
	})

	t.Run("includes valid registries and skips ones with credential errors", func(t *testing.T) {
		t.Parallel()
		registries := []portainer.Registry{
			{URL: "valid.example.com", Username: "user", Password: "pass", Authentication: false},
			{
				URL:               "123456789.dkr.ecr.us-east-1.amazonaws.com",
				Authentication:    true,
				Type:              portainer.EcrRegistry,
				Ecr:               portainer.EcrData{Region: "us-east-1"},
				AccessToken:       "no-colon-token",
				AccessTokenExpiry: time.Now().Add(time.Hour).Unix(),
			},
		}
		result := portainerRegistriesToAuthConfigs(registries)
		require.Len(t, result, 1)
		require.Equal(t, "valid.example.com", result[0].ServerAddress)
	})
}
