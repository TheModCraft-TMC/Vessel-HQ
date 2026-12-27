package deployments

import (
	"os"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/filesystem"
	"github.com/portainer/portainer/api/gitops/targets"

	"github.com/stretchr/testify/require"
)

func TestCheckManifestTarget(t *testing.T) {
	t.Parallel()

	src := &portainer.Source{Name: "infra", Targets: []portainer.GitOpsTarget{{Name: "node4", EnvironmentID: 4}, {Name: "node5", EnvironmentID: 5}}}
	endpoint := &portainer.Endpoint{ID: 4, Name: "node4", Type: portainer.AgentOnDockerEnvironment}

	check := func(manifest string) error {
		projectPath := t.TempDir()
		if manifest != "" {
			require.NoError(t, os.WriteFile(filesystem.JoinPaths(projectPath, "portainer.yml"), []byte(manifest), 0o600))
		}

		stack := &portainer.Stack{ProjectPath: projectPath, EndpointID: 4, Type: portainer.DockerComposeStack}

		return checkManifestTarget(stack, src, "docker-compose.yml", endpoint)
	}

	require.NoError(t, check(""), "no portainer.yml")
	require.NoError(t, check("version: 1\n"), "a version 1 manifest keeps the stack where it is")
	require.NoError(t, check("version: 2\ndeploy:\n  environment: node4\n"))
	require.NoError(t, check("version: 9\n"), "an unreadable manifest is reported by the deployment, as before")

	err := check("version: 2\ndeploy:\n  environment: node5\n")
	require.ErrorIs(t, err, targets.ErrTargetMismatch, "a push that names another environment does not move the stack")

	require.ErrorIs(t, check("version: 2\ndeploy:\n  environment: node9\n"), targets.ErrUnknownTarget)
}
