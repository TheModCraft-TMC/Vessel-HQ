package images

import (
	"testing"

	"github.com/moby/moby/api/types/image"
	"github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/require"
)

func TestParseLocalImage(t *testing.T) {
	t.Parallel()
	// Test with a regular image

	img, err := ParseLocalImage(image.InspectResponse{
		ID:          "sha256:9234e8fb04c47cfe0f49931e4ac7eb76fa904e33b7f8576aec0501c085f02516",
		RepoTags:    []string{"myimage:latest"},
		RepoDigests: []string{"myimage@sha256:4bcff63911fcb4448bd4fdacec207030997caf25e9bea4045fa6c8c44de311d1"},
	})
	require.NoError(t, err)
	require.NotNil(t, img)
	require.Equal(t, "library/myimage", img.Path)
	require.Equal(t, "latest", img.Tag)
	require.Equal(t, "sha256:4bcff63911fcb4448bd4fdacec207030997caf25e9bea4045fa6c8c44de311d1", img.Digest.String())

	// Test with a dangling image

	img, err = ParseLocalImage(image.InspectResponse{
		ID:          "sha256:abcdef1234567890",
		RepoTags:    []string{"<none>:<none>"},
		RepoDigests: []string{"<none>@<none>"},
	})
	require.Error(t, err)
	require.Nil(t, img)
}

func TestLocalRepoDigest(t *testing.T) {
	t.Parallel()

	const (
		a = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		b = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)

	f := func(repoDigests []string, ref string, expected digest.Digest) {
		t.Helper()
		require.Equal(t, expected, LocalRepoDigest(repoDigests, ref))
	}

	// Docker Hub short names match their normalized repository
	f([]string{"nginx@" + a}, "nginx:1.27", a)
	f([]string{"docker.io/library/nginx@" + a}, "nginx", a)
	// Only the repository the workload was deployed from counts
	f([]string{"mirror.local/nginx@" + a, "ghcr.io/acme/nginx@" + b}, "ghcr.io/acme/nginx:2", b)
	f([]string{"mirror.local/nginx@" + a}, "ghcr.io/acme/nginx:2", "")
	// A digest pinned in the reference wins when present
	f([]string{"nginx@" + a, "nginx@" + b}, "nginx:1.27@"+b, b)
	// Several digests for the repository without a pin are ambiguous
	f([]string{"nginx@" + a, "nginx@" + b}, "nginx:1.27", "")
	f([]string{"nginx@" + a, "docker.io/library/nginx@" + a}, "nginx:1.27", a)
	// GitHub registry references without an owner do not panic
	f([]string{"ghcr.io/app@" + a}, "ghcr.io/app:1", a)
	// Local builds and invalid input have no digest
	f(nil, "app:dev", "")
	f([]string{"<none>@<none>"}, "app:dev", "")
	f([]string{"nginx@" + a}, "INVALID REF", "")
}

func TestAggregateImageCheck(t *testing.T) {
	t.Parallel()

	const (
		a = digest.Digest("sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
		b = digest.Digest("sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
	)

	same := AggregateImageCheck([]ImageCheck{{Status: Updated, LocalDigest: a, RemoteDigest: a}, {Status: Updated, LocalDigest: a, RemoteDigest: a}})
	require.Equal(t, ImageCheck{Status: Updated, LocalDigest: a, RemoteDigest: a}, same)

	mixed := AggregateImageCheck([]ImageCheck{{Status: Updated, LocalDigest: b, RemoteDigest: b}, {Status: Outdated, LocalDigest: a, RemoteDigest: b}})
	require.Equal(t, ImageCheck{Status: Outdated, RemoteDigest: b}, mixed, "replicas on different digests report no running digest")

	unknown := AggregateImageCheck([]ImageCheck{{Status: Updated, LocalDigest: a, RemoteDigest: a}, {Status: Error}})
	require.Equal(t, ImageCheck{Status: Error}, unknown)

	require.Equal(t, ImageCheck{Status: Updated}, AggregateImageCheck(nil))
}
