package scheduling

import (
	"context"
	"os"
	"strconv"
	"sync"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices/source"
	"github.com/portainer/portainer/api/datastore"
	"github.com/portainer/portainer/api/filesystem"
	gittypes "github.com/portainer/portainer/api/git/types"
	"github.com/portainer/portainer/api/git/update"
	"github.com/portainer/portainer/api/scheduler"

	"github.com/stretchr/testify/require"
)

type countingGitService struct {
	portainer.GitService

	mu      sync.Mutex
	commits int
	clones  int
}

func (g *countingGitService) LatestCommitID(_ context.Context, _, _, _, _ string, _ bool) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.commits++

	return "abc123", nil
}

func (g *countingGitService) CloneRepository(_ context.Context, destination, _, _, _, _ string, _ bool) error {
	g.mu.Lock()
	g.clones++
	g.mu.Unlock()

	if err := os.MkdirAll(destination, 0o755); err != nil {
		return err
	}

	return os.WriteFile(filesystem.JoinPaths(destination, "compose.yml"), []byte("services: {}"), 0o644)
}

func (g *countingGitService) counts() (int, int) {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.commits, g.clones
}

// Two stacks on one source run the production updater during a poll, and share one commit lookup
// and one clone while each still gets its own copy of the files.
func TestSourceScheduler_TickSharesUpdaterGitWorkBetweenStacks(t *testing.T) {
	t.Parallel()

	_, store := datastore.MustNewTestStore(t, false, true)

	src := &portainer.Source{
		Name: "shared",
		Type: portainer.SourceTypeGit,
		Git: &gittypes.GitSource{
			URL:            "https://example.com/repo.git",
			Authentication: &gittypes.GitAuthentication{Username: "u", Password: "p"},
		},
	}
	err := store.Source().Create(source.InsecureNewAdminContext(), src)
	require.NoError(t, err)

	err = store.Workflow().Create(&portainer.Workflow{
		Name: "wf",
		Artifacts: []portainer.Artifact{
			{StackID: 11, Files: []portainer.ArtifactFile{{SourceID: src.ID}}},
			{StackID: 22, Files: []portainer.ArtifactFile{{SourceID: src.ID}}},
		},
	})
	require.NoError(t, err)

	composeDir := filesystem.JoinPaths(t.TempDir(), "compose")
	gitService := &countingGitService{}

	projectPath := func(id portainer.StackID) string {
		return filesystem.JoinPaths(composeDir, strconv.Itoa(int(id)))
	}

	sched := scheduler.NewScheduler(t.Context())
	poller := NewSourceScheduler(sched, store, Deployers{
		Stack: func(ctx context.Context, id portainer.StackID) error {
			gitConfig := &gittypes.RepoConfig{
				URL:            src.Git.URL,
				ReferenceName:  "refs/heads/main",
				Authentication: src.Git.Authentication,
				ConfigHash:     "old",
			}

			updated, hash, err := update.UpdateGitObject(ctx, gitService, "stack:"+strconv.Itoa(int(id)), gitConfig, false, projectPath(id))
			require.NoError(t, err)
			require.True(t, updated)
			require.Equal(t, "abc123", hash)

			return nil
		},
	})

	err = poller.tick(t.Context(), src.ID)
	require.NoError(t, err)

	commits, clones := gitService.counts()
	require.Equal(t, 1, commits)
	require.Equal(t, 1, clones)

	for _, id := range []portainer.StackID{11, 22} {
		require.FileExists(t, filesystem.JoinPaths(projectPath(id), "compose.yml"))
	}

	entries, err := os.ReadDir(composeDir)
	require.NoError(t, err)

	for _, e := range entries {
		require.NotContains(t, e.Name(), ".gitops-clone-")
	}

	// The next poll looks the commit up again rather than reusing the previous poll's result.
	err = poller.tick(t.Context(), src.ID)
	require.NoError(t, err)

	commits, clones = gitService.counts()
	require.Equal(t, 2, commits)
	require.Equal(t, 2, clones)
}
