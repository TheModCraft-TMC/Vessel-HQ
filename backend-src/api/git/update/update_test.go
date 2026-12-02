package update

import (
	"context"
	"os"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/filesystem"
	gittypes "github.com/portainer/portainer/api/git/types"

	"github.com/stretchr/testify/require"
)

// movingRefGitService reports one commit for the reference but checks out another, as when the
// reference moves between the commit lookup and the clone.
type movingRefGitService struct {
	portainer.GitService

	latest, cloned string
	clones         int
}

func (g *movingRefGitService) LatestCommitID(_ context.Context, _, _, _, _ string, _ bool) (string, error) {
	return g.latest, nil
}

func (g *movingRefGitService) CloneRepository(ctx context.Context, destination, url, ref, username, password string, tlsSkipVerify bool) error {
	_, err := g.CloneRepositoryWithCommit(ctx, destination, url, ref, username, password, tlsSkipVerify)

	return err
}

func (g *movingRefGitService) CloneRepositoryWithCommit(_ context.Context, destination, _, _, _, _ string, _ bool) (string, error) {
	g.clones++

	if err := os.MkdirAll(destination, 0o755); err != nil {
		return "", err
	}

	return g.cloned, os.WriteFile(filesystem.JoinPaths(destination, "compose.yml"), []byte(g.cloned), 0o644)
}

func TestUpdateGitObject_RecordsClonedCommit(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	gitService := &movingRefGitService{latest: "aaa111", cloned: "bbb222"}

	ctx, tmpClones := WithTmpClones(t.Context())
	defer tmpClones.Close()

	for _, name := range []string{"1", "2"} {
		gitConfig := &gittypes.RepoConfig{URL: "https://example.com/repo.git", ReferenceName: "refs/heads/main", ConfigHash: "old"}
		projectPath := filesystem.JoinPaths(root, name)

		updated, hash, err := UpdateGitObject(ctx, gitService, "stack:"+name, gitConfig, false, projectPath)
		require.NoError(t, err)
		require.True(t, updated)
		require.Equal(t, "bbb222", hash, "the recorded commit must be the one checked out")

		content, err := os.ReadFile(filesystem.JoinPaths(projectPath, "compose.yml"))
		require.NoError(t, err)
		require.Equal(t, "bbb222", string(content))
	}

	require.Equal(t, 1, gitService.clones)
}

func TestUpdateGitObject_VersionFolderRejectsMovedReference(t *testing.T) {
	t.Parallel()

	projectPath := t.TempDir()
	gitService := &movingRefGitService{latest: "aaa111", cloned: "bbb222"}
	gitConfig := &gittypes.RepoConfig{URL: "https://example.com/repo.git", ReferenceName: "refs/heads/main", ConfigHash: "old"}

	updated, hash, err := UpdateGitObject(t.Context(), gitService, "stack:1", gitConfig, true, projectPath)
	require.Error(t, err)
	require.False(t, updated)
	require.Empty(t, hash)
	require.NoDirExists(t, filesystem.JoinPaths(projectPath, "aaa111"))
}
