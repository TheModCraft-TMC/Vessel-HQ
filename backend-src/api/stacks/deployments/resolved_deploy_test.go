package deployments

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices/source"
	"github.com/portainer/portainer/api/datastore"
	"github.com/portainer/portainer/api/filesystem"
	gittypes "github.com/portainer/portainer/api/git/types"
	"github.com/portainer/portainer/api/internal/testhelpers"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const resolvedSecretValue = "vault-secret-value"

var (
	resolvedSecretPair  = portainer.Pair{Name: "TOKEN", Value: resolvedSecretValue}
	errDeployWithSecret = errors.New(`services.web.cpus: invalid value "` + resolvedSecretValue + `"`)
)

// resolvingDeployer resolves secret mappings the way Vault does and records what it deploys
type resolvingDeployer struct {
	noopDeployer
	deployed *portainer.Stack
}

func (d *resolvingDeployer) ResolveStackSecrets(_ context.Context, stack *portainer.Stack) (*portainer.Stack, error) {
	resolved := *stack
	resolved.Env = append(slices.Clone(stack.Env), resolvedSecretPair)
	resolved.SecretMappings = nil

	return &resolved, nil
}

func (d *resolvingDeployer) DeployComposeStack(_ context.Context, stack *portainer.Stack, _ *portainer.Endpoint, _ []portainer.Registry, _, _, _ bool) error {
	d.deployed = stack

	return errDeployWithSecret
}

func (d *resolvingDeployer) DeploySwarmStack(_ context.Context, stack *portainer.Stack, _ *portainer.Endpoint, _ []portainer.Registry, _, _ bool) error {
	d.deployed = stack

	return errDeployWithSecret
}

func newStackWithSecretMappings(t *testing.T, stackType portainer.StackType) *portainer.Stack {
	t.Helper()

	projectPath := t.TempDir()
	require.NoError(t, os.WriteFile(filesystem.JoinPaths(projectPath, "docker-compose.yml"), []byte("services:\n  web:\n    image: alpine\n"), 0o600))

	return &portainer.Stack{
		ID:             9,
		Name:           "app",
		Type:           stackType,
		EndpointID:     1,
		ProjectPath:    projectPath,
		EntryPoint:     "docker-compose.yml",
		Env:            []portainer.Pair{{Name: "MODE", Value: "safe"}},
		SecretMappings: []portainer.StackSecretMapping{{SourceID: 1, Path: "secret/app"}},
	}
}

func requireStoredStackUnresolved(t *testing.T, stack *portainer.Stack) {
	t.Helper()

	assert.Equal(t, []portainer.Pair{{Name: "MODE", Value: "safe"}}, stack.Env)
	assert.Equal(t, []portainer.StackSecretMapping{{SourceID: 1, Path: "secret/app"}}, stack.SecretMappings)
}

func TestSwarmDeploy_DeploysResolvedSecretsAndRedactsErrors(t *testing.T) {
	t.Parallel()

	fileService, err := filesystem.NewService(t.TempDir(), "")
	require.NoError(t, err)

	stack := newStackWithSecretMappings(t, portainer.DockerSwarmStack)
	deployer := &resolvingDeployer{}
	config := &SwarmStackDeploymentConfig{
		stack:         stack,
		endpoint:      &portainer.Endpoint{ID: 1},
		user:          &portainer.User{ID: 1, Role: portainer.AdministratorRole},
		FileService:   fileService,
		StackDeployer: deployer,
	}

	err = config.Deploy(t.Context())
	require.Error(t, err)
	require.NotContains(t, err.Error(), resolvedSecretValue)

	require.NotNil(t, deployer.deployed)
	assert.Contains(t, deployer.deployed.Env, resolvedSecretPair)
	requireStoredStackUnresolved(t, stack)
}

func TestRedeployWhenChanged_DeploysResolvedSecretsAndStoresRedactedErrors(t *testing.T) {
	t.Parallel()

	_, store := datastore.MustNewTestStore(t, false, true)

	fileService, err := filesystem.NewService(t.TempDir(), "")
	require.NoError(t, err)

	require.NoError(t, store.Endpoint().Create(&portainer.Endpoint{ID: 1}))

	admin := &portainer.User{Username: "admin", Role: portainer.AdministratorRole}
	require.NoError(t, store.User().Create(admin))

	src := &portainer.Source{Type: portainer.SourceTypeGit, Git: &gittypes.GitSource{URL: "url"}}
	require.NoError(t, store.Source().Create(source.NewUserContext(admin, nil), src))

	// RedeployWhenChanged deduplicates polls by stack ID across the package: use an ID no other test uses
	stack := newStackWithSecretMappings(t, portainer.DockerComposeStack)
	stack.ID = 18

	wf := &portainer.Workflow{Artifacts: []portainer.Artifact{{StackID: stack.ID, Files: []portainer.ArtifactFile{{SourceID: src.ID}}}}}
	require.NoError(t, store.Workflow().Create(wf))

	stack.UpdatedBy = admin.Username
	stack.WorkflowID = wf.ID
	require.NoError(t, store.Stack().Create(stack))

	deployer := &resolvingDeployer{}

	err = RedeployWhenChanged(t.Context(), stack.ID, deployer, store, testhelpers.NewGitService(nil, "newHash"), fileService)
	require.NoError(t, err)

	require.NotNil(t, deployer.deployed)
	assert.Contains(t, deployer.deployed.Env, resolvedSecretPair)

	updated, err := store.Stack().Read(stack.ID)
	require.NoError(t, err)
	requireStoredStackUnresolved(t, updated)
	require.Equal(t, portainer.StackStatusError, updated.Status)
	require.NotEmpty(t, updated.DeploymentStatus)
	message := updated.DeploymentStatus[len(updated.DeploymentStatus)-1].Message
	assert.NotContains(t, message, resolvedSecretValue)
	assert.Contains(t, message, redactedSecretValue)
}
