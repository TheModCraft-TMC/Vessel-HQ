package deployments

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/datastore"
	dockerclient "github.com/portainer/portainer/api/docker/client"
	"github.com/portainer/portainer/api/filesystem"
	"github.com/portainer/portainer/api/stacks/stackutils"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type capturePullComposeManager struct {
	pulledStack *portainer.Stack
	pullErr     error
}

func (manager *capturePullComposeManager) ComposeSyntaxMaxVersion() string { return "" }

func (manager *capturePullComposeManager) NormalizeStackName(name string) string { return name }

func (manager *capturePullComposeManager) Run(context.Context, *portainer.Stack, *portainer.Endpoint, string, portainer.ComposeRunOptions) error {
	return nil
}

func (manager *capturePullComposeManager) Up(context.Context, *portainer.Stack, *portainer.Endpoint, portainer.ComposeUpOptions) error {
	return nil
}

func (manager *capturePullComposeManager) Down(context.Context, *portainer.Stack, *portainer.Endpoint) error {
	return nil
}

func (manager *capturePullComposeManager) Pull(_ context.Context, stack *portainer.Stack, _ *portainer.Endpoint, _ portainer.ComposeOptions) error {
	manager.pulledStack = stack
	return manager.pullErr
}

func TestDeployRemoteComposeStackResolvesSecretsBeforePull(t *testing.T) {
	t.Parallel()

	vaultServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v1/secret/data/app", r.URL.Path)
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"data": map[string]any{"IMAGE_TAG": "vault-release"},
			},
		}))
	}))
	t.Cleanup(vaultServer.Close)

	_, store := datastore.MustNewTestStore(t, false, true)
	src := &portainer.Source{
		Type: portainer.SourceTypeVault,
		Vault: &portainer.VaultConfig{
			Address:   vaultServer.URL,
			KVVersion: 2,
			Authentication: portainer.VaultAuthentication{
				Method: "token",
				Token:  "token-value",
			},
		},
	}
	require.NoError(t, store.Source().Create(adminUserContext, src))

	pullErr := errors.New("stop after pull")
	composeManager := &capturePullComposeManager{pullErr: pullErr}
	deployer := NewStackDeployer(nil, composeManager, nil, nil, store)
	stack := &portainer.Stack{
		SecretMappings: []portainer.StackSecretMapping{{
			SourceID: src.ID,
			Path:     "secret/app",
			Key:      "IMAGE_TAG",
		}},
	}

	err := deployer.DeployRemoteComposeStack(t.Context(), 1, stack, &portainer.Endpoint{}, nil, false, true, false)
	require.ErrorIs(t, err, pullErr)
	require.NotNil(t, composeManager.pulledStack)
	assert.Contains(t, composeManager.pulledStack.Env, portainer.Pair{Name: "IMAGE_TAG", Value: "vault-release"})
}

func TestRemoteComposeDestination(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		stack    *portainer.Stack
		expected string
	}{
		{
			name: "standard stack uses project path",
			stack: &portainer.Stack{
				ID:          12,
				ProjectPath: "/data/compose/12",
			},
			expected: "/data/compose/12/portainer-compose-unpacker",
		},
		{
			name: "relative path git stack uses target filesystem path",
			stack: &portainer.Stack{
				ID:                  12,
				ProjectPath:         "/data/compose/12",
				WorkflowID:          1,
				SupportRelativePath: true,
				FilesystemPath:      "/mnt/stacks",
			},
			expected: "/mnt/stacks",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, test.expected, remoteComposeDestination(test.stack, ""))
		})
	}
}

func TestRemoteComposeDestinationAppendsTargetNameOnce(t *testing.T) {
	t.Parallel()

	stack := &portainer.Stack{
		ID:                  12,
		ProjectPath:         "/data/compose/12",
		WorkflowID:          1,
		SupportRelativePath: true,
		FilesystemPath:      "/data/compose",
	}

	assert.Equal(t, "/data/compose/tmc-proxy", remoteComposeDestination(stack, "tmc-proxy"))

	stack.FilesystemPath = "/data/compose/tmc-proxy"
	assert.Equal(t, "/data/compose/tmc-proxy", remoteComposeDestination(stack, "tmc-proxy"))
}

func TestApplyRelativePathStackConfigSetsSourceDirAndDestination(t *testing.T) {
	t.Parallel()

	projectPath := t.TempDir()
	configDir := filesystem.JoinPaths(projectPath, "tmc-proxy")
	require.NoError(t, os.MkdirAll(configDir, 0755))
	require.NoError(t, os.WriteFile(filesystem.JoinPaths(configDir, stackutils.PortainerStackConfigFile), []byte(`version: 1
deploy:
  mode: flat
  targetName: tmc-proxy
  deploymentDir: .deployed
  cleanupDeploymentFiles: true
compose:
  files:
    - docker-compose.yml
`), 0644))

	stack := &portainer.Stack{
		ID:                  12,
		ProjectPath:         projectPath,
		WorkflowID:          1,
		SupportRelativePath: true,
		FilesystemPath:      "/data/compose",
		EntryPoint:          "tmc-proxy/docker-compose.yml",
	}
	opts := unpackerCmdBuilderOptions{}

	found, err := applyRelativePathStackConfig(stack, &opts)
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, "tmc-proxy", opts.sourceDir)
	assert.Equal(t, ".deployed", opts.deploymentDir)
	assert.True(t, opts.cleanupDeploymentFiles)
	assert.Equal(t, "/data/compose/tmc-proxy", opts.composeDestination)

	stack.FilesystemPath = "/data/compose/tmc-proxy"
	opts = unpackerCmdBuilderOptions{}
	found, err = applyRelativePathStackConfig(stack, &opts)
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, "/data/compose/tmc-proxy", opts.composeDestination)
}

func TestApplyRelativePathStackConfigReportsMissingConfig(t *testing.T) {
	t.Parallel()

	stack := &portainer.Stack{
		ID:                  12,
		ProjectPath:         t.TempDir(),
		WorkflowID:          1,
		SupportRelativePath: true,
		FilesystemPath:      "/data/compose",
		EntryPoint:          "docker-compose.yml",
	}
	opts := unpackerCmdBuilderOptions{}

	found, err := applyRelativePathStackConfig(stack, &opts)
	require.NoError(t, err)
	assert.False(t, found)
}

func TestRequiresPortainerStackConfig(t *testing.T) {
	t.Parallel()

	assert.True(t, requiresPortainerStackConfig(OperationDeploy))
	assert.True(t, requiresPortainerStackConfig(OperationComposeStart))
	assert.True(t, requiresPortainerStackConfig(OperationSwarmDeploy))
	assert.True(t, requiresPortainerStackConfig(OperationSwarmStart))
	assert.False(t, requiresPortainerStackConfig(OperationUndeploy))
	assert.False(t, requiresPortainerStackConfig(OperationComposeStop))
	assert.False(t, requiresPortainerStackConfig(OperationSwarmUndeploy))
	assert.False(t, requiresPortainerStackConfig(OperationSwarmStop))
}

func TestGetUnpackerImage(t *testing.T) {
	t.Setenv(composeUnpackerImageEnvVar, "")

	assert.Equal(t, defaultUnpackerImage, getUnpackerImage())

	t.Setenv(composeUnpackerImageEnvVar, "example.com/custom/compose-unpacker:test")

	assert.Equal(t, "example.com/custom/compose-unpacker:test", getUnpackerImage())
}

func Test_unpackerImageRegistryAuth(t *testing.T) {
	t.Parallel()
	_, store := datastore.MustNewTestStore(t, false, true)

	d := NewStackDeployer(nil, nil, nil, nil, store)

	err := store.Registry().Create(&portainer.Registry{
		ID:             1,
		Type:           portainer.CustomRegistry,
		URL:            "myregistry.example.com",
		Authentication: true,
		Username:       "someuser",
		Password:       "somepass",
	})
	require.NoError(t, err, "failed to create a test registry")

	err = store.Registry().Create(&portainer.Registry{
		ID:   2,
		Type: portainer.CustomRegistry,
		URL:  "noauth.example.com",
	})
	require.NoError(t, err, "failed to create a test registry")

	// an unparsable image name is rejected before any registry lookup happens
	auth, err := d.unpackerImageRegistryAuth("INVALID IMAGE NAME")
	require.Error(t, err)
	require.Empty(t, auth)

	// no registry matches this image, so callers must fall back to an unauthenticated pull
	auth, err = d.unpackerImageRegistryAuth("unmatched.example.com/portainer/compose-unpacker:2.0.0")
	require.Error(t, err)
	require.Empty(t, auth)

	// the matching registry has authentication disabled, so callers must fall back to an unauthenticated pull
	auth, err = d.unpackerImageRegistryAuth("noauth.example.com/portainer/compose-unpacker:2.0.0")
	require.Error(t, err)
	require.Empty(t, auth)

	// the matching registry has authentication enabled, so callers get an encoded basic-auth header
	auth, err = d.unpackerImageRegistryAuth("myregistry.example.com/portainer/compose-unpacker:2.0.0")
	require.NoError(t, err)
	require.NotEmpty(t, auth)

	decoded, err := base64.StdEncoding.DecodeString(auth)
	require.NoError(t, err)
	require.Contains(t, string(decoded), "someuser")
	require.Contains(t, string(decoded), "somepass")
}

func Test_resolveUnpackerRegistryAuth(t *testing.T) {
	t.Parallel()
	_, store := datastore.MustNewTestStore(t, false, true)

	d := NewStackDeployer(nil, nil, nil, nil, store)

	// no registry matches, so resolveUnpackerRegistryAuth swallows the error and returns an empty auth
	require.Empty(t, d.resolveUnpackerRegistryAuth("unmatched.example.com/portainer/compose-unpacker:2.0.0"))

	err := store.Registry().Create(&portainer.Registry{
		ID:             1,
		Type:           portainer.CustomRegistry,
		URL:            "resolveauth.example.com",
		Authentication: true,
		Username:       "someuser",
		Password:       "somepass",
	})
	require.NoError(t, err, "failed to create a test registry")

	auth := d.resolveUnpackerRegistryAuth("resolveauth.example.com/portainer/compose-unpacker:2.0.0")
	require.NotEmpty(t, auth)

	decoded, err := base64.StdEncoding.DecodeString(auth)
	require.NoError(t, err)
	require.Contains(t, string(decoded), "someuser")
}

func TestDeployRemoteComposeStackDeploysThePulledResolvedStack(t *testing.T) {
	t.Parallel()

	_, store := datastore.MustNewTestStore(t, false, true)
	src, reads := newVaultSource(t, store, map[string]any{"IMAGE_TAG": "vault-release"})

	composeManager := &capturePullComposeManager{}
	// The Azure environment makes the unpacker stage stop right after the resolution step
	deployer := NewStackDeployer(nil, composeManager, nil, dockerclient.NewClientFactory(nil, nil), store)
	stack := &portainer.Stack{SecretMappings: []portainer.StackSecretMapping{{SourceID: src.ID, Path: "secret/app", Key: "IMAGE_TAG"}}}

	err := deployer.DeployRemoteComposeStack(t.Context(), 1, stack, &portainer.Endpoint{Type: portainer.AzureEnvironment}, nil, false, true, false)
	require.ErrorContains(t, err, "environment not supported")
	require.NotNil(t, composeManager.pulledStack)
	assert.Equal(t, int32(1), reads.Load(), "the unpacker must deploy the stack that was resolved for the pull")
}

func TestUnpackerErrorReadsLogLines(t *testing.T) {
	t.Parallel()

	output := `{"level":"info","message":"Cloning git repository"}
not json at all
{"level":"error","error":"first failure","message":"Failed"}
{"level":"error","error":"second failure","message":"Failed"}
stack deployment failure: first failure
`
	assert.EqualError(t, unpackerError(output, 255), "an error occurred while running unpacker container with exit code 255: first failure")
}

// An older image prints a plain usage error: reading must end instead of retrying the same bytes
func TestUnpackerErrorEndsOnPlainTextOutput(t *testing.T) {
	t.Parallel()

	done := make(chan error, 1)
	go func() {
		done <- unpackerError("unpacker: error: unknown flag --git-commit\nUsage: unpacker deploy ...\n", 80)
	}()

	select {
	case err := <-done:
		require.EqualError(t, err, "the compose-unpacker image does not support --git-commit or --input-file: set COMPOSE_UNPACKER_IMAGE to "+defaultUnpackerImage+" or newer")
	case <-time.After(5 * time.Second):
		t.Fatal("unpackerError did not return on plain text output")
	}
}

func TestUnpackerErrorUnavailablePinnedCommitSaysRedeploy(t *testing.T) {
	t.Parallel()

	output := `{"level":"error","error":"pinned commit 0123456789abcdef0123456789abcdef01234567 is not available from the repository: object not found"}` + "\n"
	err := unpackerError(output, 255)
	require.ErrorContains(t, err, "pinned commit 0123456789abcdef0123456789abcdef01234567 is not available")
	require.ErrorContains(t, err, "pull and redeploy the stack from Git")
}

func TestUnpackerErrorPlainTextWithoutKnownCause(t *testing.T) {
	t.Parallel()

	assert.EqualError(t, unpackerError("panic: something\n", 2), "an error occurred while running unpacker container with exit code 2")
}
