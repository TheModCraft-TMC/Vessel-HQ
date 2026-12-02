package images

import (
	"testing"

	"github.com/moby/moby/api/types/image"
	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/require"
)

func TestRepositoryDigestsUseTheRequestedRepository(t *testing.T) {
	native := digest.FromString("native")
	mirror := digest.FromString("mirror")
	installed := image.InspectResponse{RepoDigests: []string{
		"example.com/library/nginx@" + mirror.String(),
		"nginx@" + native.String(),
	}}

	ref, digests := repositoryDigests(installed, "docker.io/library/nginx:stable")
	require.Equal(t, "docker.io/library/nginx:stable", ref.String())
	require.Equal(t, []digest.Digest{native}, digests)

	_, digests = repositoryDigests(installed, "ghcr.io/local:latest")
	require.Empty(t, digests)
}
