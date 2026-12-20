package exec

import (
	"context"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/stacks/stackutils"
	"github.com/portainer/portainer/pkg/libstack"

	"github.com/stretchr/testify/require"
)

const pinnedReference = "nginx:1.27@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

type recordingComposeDeployer struct {
	libstack.Deployer

	deployOptions libstack.DeployOptions
	pullOptions   libstack.Options
}

func (r *recordingComposeDeployer) Deploy(_ context.Context, _ []string, options libstack.DeployOptions) error {
	r.deployOptions = options
	return nil
}

func (r *recordingComposeDeployer) Pull(_ context.Context, _ []string, options libstack.Options) error {
	r.pullOptions = options
	return nil
}

func pinnedStack(stackType portainer.StackType) *portainer.Stack {
	return &portainer.Stack{
		Name: "web", Type: stackType, EntryPoint: "docker-compose.yml", ProjectPath: "/tmp/project",
		ImagePins: map[string]portainer.StackImagePin{"nginx": {Image: pinnedReference}},
	}
}

// Every deployment of a pinned stack, whatever started it, runs the pinned images
func TestComposeStackManagerAppliesImagePins(t *testing.T) {
	t.Parallel()

	deployer := &recordingComposeDeployer{}
	manager := NewComposeStackManager(deployer, nil)
	endpoint := &portainer.Endpoint{URL: "unix:///var/run/docker.sock"}
	stack := pinnedStack(portainer.DockerComposeStack)

	require.NoError(t, manager.Pull(t.Context(), stack, endpoint, portainer.ComposeOptions{}))
	require.Equal(t, map[string]string{"nginx": pinnedReference}, deployer.pullOptions.ImageOverrides)

	require.NoError(t, manager.Up(t.Context(), stack, endpoint, portainer.ComposeUpOptions{}))
	require.Equal(t, map[string]string{"nginx": pinnedReference}, deployer.deployOptions.ImageOverrides)
	require.Empty(t, deployer.deployOptions.Services, "ordinary deployments deploy every service")

	ctx := stackutils.WithSelectedServices(t.Context(), []string{"nginx"})
	require.NoError(t, manager.Up(ctx, stack, endpoint, portainer.ComposeUpOptions{}))
	require.Equal(t, []string{"nginx"}, deployer.deployOptions.Services)
}

func TestSwarmStackManagerAppliesImagePins(t *testing.T) {
	t.Parallel()

	deployer := &stubSwarmDeployer{waitResult: libstack.WaitResult{Status: libstack.StatusRunning}}
	manager := NewSwarmStackManager(deployer, nil)
	endpoint := &portainer.Endpoint{URL: "unix:///var/run/docker.sock"}

	require.NoError(t, manager.Deploy(t.Context(), pinnedStack(portainer.DockerSwarmStack), false, true, endpoint, nil))
	require.Equal(t, map[string]string{"nginx": pinnedReference}, deployer.deployOptions.ImageOverrides)
}
