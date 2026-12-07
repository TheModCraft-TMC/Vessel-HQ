package git

import (
	"context"
	"os"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/filesystem"

	"github.com/stretchr/testify/require"
)

type commitGitService struct {
	portainer.GitService
	commit string
}

func (g *commitGitService) CloneRepositoryWithCommit(_ context.Context, destination, _, _, _, _ string, _ bool) (string, error) {
	if err := os.MkdirAll(destination, 0o755); err != nil {
		return "", err
	}

	return g.commit, os.WriteFile(filesystem.JoinPaths(destination, "docker-compose.yml"), []byte("new"), 0o600)
}

// LatestCommitID would report a newer commit when the reference moves after the clone
func (g *commitGitService) LatestCommitID(context.Context, string, string, string, string, bool) (string, error) {
	return "moved-after-the-clone", nil
}

func TestCloneWithBackupAndCommitReturnsTheClonedCommit(t *testing.T) {
	t.Parallel()

	projectPath := filesystem.JoinPaths(t.TempDir(), "stack")
	require.NoError(t, os.MkdirAll(projectPath, 0o755))
	require.NoError(t, os.WriteFile(filesystem.JoinPaths(projectPath, "docker-compose.yml"), []byte("old"), 0o600))

	fileService, err := filesystem.NewService(t.TempDir(), "")
	require.NoError(t, err)

	commit, clean, err := CloneWithBackupAndCommit(t.Context(), &commitGitService{commit: "cloned-commit"}, fileService, CloneOptions{ProjectPath: projectPath})
	require.NoError(t, err)
	clean()

	require.Equal(t, "cloned-commit", commit)
	content, err := os.ReadFile(filesystem.JoinPaths(projectPath, "docker-compose.yml"))
	require.NoError(t, err)
	require.Equal(t, "new", string(content))
	require.NoDirExists(t, projectPath+"-old")
}

func TestCloneWithBackupAndCommitRestoresBackupWithoutCommit(t *testing.T) {
	t.Parallel()

	projectPath := filesystem.JoinPaths(t.TempDir(), "stack")
	require.NoError(t, os.MkdirAll(projectPath, 0o755))
	require.NoError(t, os.WriteFile(filesystem.JoinPaths(projectPath, "docker-compose.yml"), []byte("old"), 0o600))

	fileService, err := filesystem.NewService(t.TempDir(), "")
	require.NoError(t, err)

	_, clean, err := CloneWithBackupAndCommit(t.Context(), &commitGitService{}, fileService, CloneOptions{ProjectPath: projectPath})
	require.ErrorContains(t, err, "unable to determine the cloned commit")
	clean()

	content, err := os.ReadFile(filesystem.JoinPaths(projectPath, "docker-compose.yml"))
	require.NoError(t, err)
	require.Equal(t, "old", string(content), "the previous checkout is restored")
	require.NoDirExists(t, projectPath+"-old")
}
