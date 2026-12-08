package compose

import (
	"context"
	"testing"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/docker/cli/cli/command"
	"github.com/docker/compose/v5/pkg/api"
	"github.com/docker/compose/v5/pkg/compose"
	"github.com/portainer/portainer/pkg/libstack"
	"github.com/stretchr/testify/require"
)

const pinnedDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

type projectCapturingCompose struct {
	api.Compose
	built, upped *types.Project
	upOptions    api.UpOptions
}

func (s *projectCapturingCompose) Build(_ context.Context, project *types.Project, _ api.BuildOptions) error {
	s.built = project
	return nil
}

func (s *projectCapturingCompose) Up(_ context.Context, project *types.Project, options api.UpOptions) error {
	s.upped = project
	s.upOptions = options
	return nil
}

func TestComposeDeployRunsPinnedImages(t *testing.T) {
	useCLIProtocolEngine(t, "1.39")

	service := &projectCapturingCompose{}
	d := &ComposeDeployer{createComposeServiceFn: func(command.Cli, ...compose.Option) (api.Compose, error) {
		return service, nil
	}}
	file := createFile(t, t.TempDir(), "compose.yaml", `services:
  web:
    image: nginx:1.27
    pull_policy: always
    build: .
  db:
    image: postgres:16
`)

	require.NoError(t, d.Deploy(t.Context(), []string{file}, libstack.DeployOptions{Options: libstack.Options{
		ProjectName:    "vessel-pin",
		ImageOverrides: map[string]string{"web": "nginx:1.27@" + pinnedDigest, "gone": "busybox@" + pinnedDigest},
	}}))

	web := service.upped.Services["web"]
	require.Equal(t, "nginx:1.27@"+pinnedDigest, web.Image)
	require.Nil(t, web.Build, "a pinned service runs its image, it is not built")
	require.Equal(t, types.PullPolicyMissing, web.PullPolicy, "the pinned digest is pulled only when missing")
	require.Equal(t, "postgres:16", service.upped.Services["db"].Image)
	require.NotContains(t, service.upped.Services, "gone")
}

func TestComposeDeployOfSelectedServicesLeavesTheOthersAlone(t *testing.T) {
	useCLIProtocolEngine(t, "1.39")

	service := &projectCapturingCompose{}
	d := &ComposeDeployer{createComposeServiceFn: func(command.Cli, ...compose.Option) (api.Compose, error) {
		return service, nil
	}}
	file := createFile(t, t.TempDir(), "compose.yaml", `services:
  web:
    image: nginx:1.27
    depends_on: [db]
  db:
    image: postgres:16
    pull_policy: always
`)

	require.NoError(t, d.Deploy(t.Context(), []string{file}, libstack.DeployOptions{
		Options:  libstack.Options{ProjectName: "vessel-pin-select", ImageOverrides: map[string]string{"web": "nginx:1.27@" + pinnedDigest}},
		Services: []string{"web"},
	}))

	require.Equal(t, []string{"web"}, service.upped.ServiceNames())
	require.Contains(t, service.upped.DisabledServices, "db", "db stays part of the project, so it is no orphan")
	require.Equal(t, []string{"web"}, service.built.ServiceNames())
}

// A repull recreates every service but the pinned ones: their image cannot change.
func TestComposeForcedRecreationSkipsPinnedServices(t *testing.T) {
	useCLIProtocolEngine(t, "1.39")

	file := createFile(t, t.TempDir(), "compose.yaml", "services:\n  web:\n    image: nginx:1.27\n  db:\n    image: postgres:16\n")
	deploy := func(overrides map[string]string) api.CreateOptions {
		service := &projectCapturingCompose{}
		d := &ComposeDeployer{createComposeServiceFn: func(command.Cli, ...compose.Option) (api.Compose, error) {
			return service, nil
		}}
		require.NoError(t, d.Deploy(t.Context(), []string{file}, libstack.DeployOptions{
			Options:       libstack.Options{ProjectName: "vessel-pin-recreate", ImageOverrides: overrides},
			ForceRecreate: true,
		}))
		return service.upOptions.Create
	}

	create := deploy(map[string]string{"web": "nginx:1.27@" + pinnedDigest})
	require.Equal(t, []string{"db"}, create.Services)
	require.Equal(t, api.RecreateForce, create.Recreate)
	require.Equal(t, api.RecreateDiverged, create.RecreateDependencies)

	create = deploy(map[string]string{"web": "nginx:1.27@" + pinnedDigest, "db": "postgres:16@" + pinnedDigest})
	require.Empty(t, create.Services)
	require.Equal(t, api.RecreateDiverged, create.Recreate, "nothing to force when every service is pinned")

	create = deploy(nil)
	require.Empty(t, create.Services)
	require.Equal(t, api.RecreateForce, create.Recreate)
}
