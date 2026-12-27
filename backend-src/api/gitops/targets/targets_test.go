package targets

import (
	"slices"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func environmentsExist(ids ...portainer.EndpointID) func(portainer.EndpointID) (bool, error) {
	return func(id portainer.EndpointID) (bool, error) {
		return slices.Contains(ids, id), nil
	}
}

func TestNormalize(t *testing.T) {
	t.Parallel()

	result, defaultTarget, err := Normalize([]portainer.GitOpsTarget{
		{Name: " Node4 ", Aliases: []string{"Edge"}, EnvironmentID: 4},
		{Name: "cluster", EnvironmentID: 7},
	}, "EDGE", environmentsExist(4, 7))
	require.NoError(t, err)

	assert.Equal(t, []portainer.GitOpsTarget{
		{Name: "node4", Aliases: []string{"edge"}, EnvironmentID: 4},
		{Name: "cluster", EnvironmentID: 7},
	}, result)
	assert.Equal(t, "node4", defaultTarget, "the default is stored by its target's name")
}

func TestNormalizeRejects(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		targets       []portainer.GitOpsTarget
		defaultTarget string
		message       string
	}{
		"a duplicate name": {
			targets: []portainer.GitOpsTarget{{Name: "node4", EnvironmentID: 4}, {Name: "NODE4", EnvironmentID: 7}},
			message: `"node4" is used by target "node4"`,
		},
		"an alias that is another target's name": {
			targets: []portainer.GitOpsTarget{{Name: "node4", EnvironmentID: 4}, {Name: "cluster", Aliases: []string{"node4"}, EnvironmentID: 7}},
			message: `"node4" is used by target "node4"`,
		},
		"an invalid name": {
			targets: []portainer.GitOpsTarget{{Name: "node 4", EnvironmentID: 4}},
			message: `"node 4" must be`,
		},
		"an empty name": {
			targets: []portainer.GitOpsTarget{{Name: " ", EnvironmentID: 4}},
			message: `"" must be`,
		},
		"no environment": {
			targets: []portainer.GitOpsTarget{{Name: "node4"}},
			message: "needs an environment",
		},
		"an environment that does not exist": {
			targets: []portainer.GitOpsTarget{{Name: "node4", EnvironmentID: 9}},
			message: "environment 9, which does not exist",
		},
		"a default that is not a target": {
			targets:       []portainer.GitOpsTarget{{Name: "node4", EnvironmentID: 4}},
			defaultTarget: "cluster",
			message:       `the default "cluster" is not one of the targets`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, _, err := Normalize(tc.targets, tc.defaultTarget, environmentsExist(4, 7))
			require.ErrorIs(t, err, ErrInvalidTargets)
			require.ErrorContains(t, err, tc.message)
		})
	}
}

func testSource() *portainer.Source {
	return &portainer.Source{
		Name: "infra",
		Targets: []portainer.GitOpsTarget{
			{Name: "node4", Aliases: []string{"edge"}, EnvironmentID: 4},
			{Name: "cluster", EnvironmentID: 7},
		},
		DefaultTarget: "node4",
	}
}

func TestResolve(t *testing.T) {
	t.Parallel()

	src := testSource()

	target, err := Resolve(src, "Edge")
	require.NoError(t, err)
	assert.Equal(t, portainer.EndpointID(4), target.EnvironmentID)

	target, err = Resolve(src, "")
	require.NoError(t, err)
	assert.Equal(t, "node4", target.Name, "no name deploys to the default")

	target, err = Resolve(&portainer.Source{}, "")
	require.NoError(t, err)
	assert.Nil(t, target, "no name and no default")

	_, err = Resolve(src, "node5")
	require.ErrorIs(t, err, ErrUnknownTarget, "an unknown name never falls back to the default")

	_, err = Resolve(nil, "node4")
	require.ErrorIs(t, err, ErrUnknownTarget)
}

func TestCheckStack(t *testing.T) {
	t.Parallel()

	src := testSource()
	docker := &portainer.Endpoint{ID: 4, Name: "node4", Type: portainer.AgentOnDockerEnvironment}
	kubernetes := &portainer.Endpoint{ID: 7, Name: "cluster", Type: portainer.AgentOnKubernetesEnvironment}
	compose := &portainer.Stack{EndpointID: 4, Type: portainer.DockerComposeStack}

	require.NoError(t, CheckStack(src, "", compose, docker), "a manifest that names no environment keeps the stack where it is")
	require.NoError(t, CheckStack(src, "edge", compose, docker))

	err := CheckStack(src, "cluster", compose, docker)
	require.ErrorIs(t, err, ErrTargetMismatch, "a stack is never moved")
	require.True(t, IsTargetError(err))

	require.ErrorIs(t, CheckStack(src, "node5", compose, docker), ErrUnknownTarget)

	require.ErrorIs(t, CheckStack(src, "cluster", &portainer.Stack{EndpointID: 7, Type: portainer.DockerComposeStack}, kubernetes), ErrWrongWorkloadType)
	require.NoError(t, CheckStack(src, "cluster", &portainer.Stack{EndpointID: 7, Type: portainer.KubernetesStack}, kubernetes))
	require.ErrorIs(t, CheckStack(src, "node4", &portainer.Stack{EndpointID: 4, Type: portainer.KubernetesStack}, docker), ErrWrongWorkloadType)
}
