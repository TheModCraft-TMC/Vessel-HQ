package swarm

import (
	"context"
	"os"
	"testing"

	"github.com/docker/cli/cli/compose/convert"
	"github.com/moby/moby/api/types/swarm"
	"github.com/moby/moby/client"
	"github.com/portainer/portainer/api/filesystem"
	"github.com/stretchr/testify/require"
)

const (
	pinnedDigest  = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	runningDigest = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	dbDigest      = "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
)

// A pinned service is deployed on its digest whatever the stack file says, while
// the other services keep the digest they run: nothing else is resolved again.
func Test_deploy_appliesImageOverrides(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filesystem.JoinPaths(dir, "docker-compose.yml")
	require.NoError(t, os.WriteFile(path, []byte("version: '3.8'\nservices:\n  web:\n    image: nginx:1.27\n  db:\n    image: postgres:16\n"), 0o600))

	config, err := getConfig([]string{path}, dir, nil)
	require.NoError(t, err)
	overrideImages(config, map[string]string{"web": "nginx:1.27@" + pinnedDigest, "gone": "busybox@" + pinnedDigest})

	namespace := convert.NewNamespace("mystack")
	existing := func(name, label, image string) swarm.Service {
		return swarm.Service{
			ID: name,
			Spec: swarm.ServiceSpec{
				Annotations:  swarm.Annotations{Name: namespace.Scope(name), Labels: map[string]string{convert.LabelImage: label}},
				TaskTemplate: swarm.TaskSpec{ContainerSpec: &swarm.ContainerSpec{Image: image}},
			},
		}
	}

	deployed := map[string]string{}
	mock := &mockAPIClient{
		serviceListFn: func(context.Context, client.ServiceListOptions) ([]swarm.Service, error) {
			return []swarm.Service{
				existing("web", "nginx:1.27", "nginx:1.27@"+runningDigest),
				existing("db", "postgres:16", "postgres:16@"+dbDigest),
			}, nil
		},
		serviceUpdateFn: func(_ context.Context, id string, _ swarm.Version, spec swarm.ServiceSpec, opts client.ServiceUpdateOptions) (swarm.ServiceUpdateResponse, error) {
			require.False(t, opts.QueryRegistry, "a rollback does not resolve images again")
			deployed[id] = spec.TaskTemplate.ContainerSpec.Image
			return swarm.ServiceUpdateResponse{}, nil
		},
	}

	services, err := convert.Services(t.Context(), namespace, config, mock)
	require.NoError(t, err)
	require.NoError(t, deployServices(t.Context(), mock, nil, services, namespace, false, false))

	require.Equal(t, map[string]string{
		"web": "nginx:1.27@" + pinnedDigest,
		"db":  "postgres:16@" + dbDigest,
	}, deployed)
}
