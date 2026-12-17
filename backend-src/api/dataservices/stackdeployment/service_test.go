package stackdeployment

import (
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/database"
	"github.com/portainer/portainer/api/dataservices"

	"github.com/stretchr/testify/require"
)

func newTestService(t *testing.T) *Service {
	t.Helper()

	connection, err := database.NewDatabase("boltdb", t.TempDir(), nil, false)
	require.NoError(t, err)
	require.NoError(t, connection.Open())
	t.Cleanup(func() { require.NoError(t, connection.Close()) })

	service, err := NewService(connection)
	require.NoError(t, err)

	return service
}

func finished(stackID portainer.StackID, startedAt int64) *portainer.StackDeployment {
	return &portainer.StackDeployment{StackID: stackID, StartedAt: startedAt, Outcome: portainer.StackDeploymentOutcomeSuccess}
}

func TestCreateKeepsTheNewestFinishedEntriesPerStack(t *testing.T) {
	t.Parallel()

	service := newTestService(t)

	pending := &portainer.StackDeployment{StackID: 1, StartedAt: 1, Outcome: portainer.StackDeploymentOutcomePending}
	require.NoError(t, service.Create(pending))

	for i := range RetainedPerStack + 5 {
		require.NoError(t, service.Create(finished(1, int64(1000+i))))
	}
	require.NoError(t, service.Create(finished(2, 1)))

	entries, err := service.ReadByStack(1)
	require.NoError(t, err)
	require.Len(t, entries, RetainedPerStack+1, "the pending entry does not count and is not dropped")
	require.Equal(t, int64(1000+RetainedPerStack+4), entries[0].StartedAt, "newest first")
	require.Equal(t, pending.ID, entries[len(entries)-1].ID)
	require.Equal(t, int64(1005), entries[len(entries)-2].StartedAt, "the oldest finished entries were dropped")

	other, err := service.ReadByStack(2)
	require.NoError(t, err)
	require.Len(t, other, 1, "other stacks keep their history")

	none, err := service.ReadByStack(0)
	require.NoError(t, err)
	require.Empty(t, none)
}

func TestEntriesWithTheSameFilesShareOneCopy(t *testing.T) {
	t.Parallel()

	service := newTestService(t)

	files := &portainer.StackDeploymentFiles{StackID: 1, FilesHash: "sha256:a", Files: []portainer.StackDeploymentFile{{Path: "docker-compose.yml", Content: []byte("services: {}\n")}}}
	require.NoError(t, service.SaveFiles(files))

	first := finished(1, 1)
	first.FilesHash, first.FilesStored = "sha256:a", true
	second := finished(1, 2)
	second.FilesHash, second.FilesStored = "sha256:a", true
	require.NoError(t, service.Create(first))
	require.NoError(t, service.Create(second))

	require.NoError(t, service.Delete(first.ID))
	stored, err := service.ReadFiles(1, "sha256:a")
	require.NoError(t, err, "the second entry still uses the copy")
	require.Equal(t, files.Files, stored.Files)

	_, err = service.ReadFiles(2, "sha256:a")
	require.True(t, dataservices.IsErrObjectNotFound(err), "copies belong to one stack")

	require.NoError(t, service.Delete(second.ID))
	_, err = service.ReadFiles(1, "sha256:a")
	require.True(t, dataservices.IsErrObjectNotFound(err), "the last entry took the copy with it")
}

func TestPruningDropsCopiesNoEntryUses(t *testing.T) {
	t.Parallel()

	service := newTestService(t)

	old := finished(1, 1)
	old.FilesHash, old.FilesStored = "sha256:old", true
	require.NoError(t, service.SaveFiles(&portainer.StackDeploymentFiles{StackID: 1, FilesHash: "sha256:old"}))
	require.NoError(t, service.Create(old))

	for i := range RetainedPerStack {
		require.NoError(t, service.Create(finished(1, int64(10+i))))
	}

	_, err := service.Read(old.ID)
	require.True(t, dataservices.IsErrObjectNotFound(err))
	_, err = service.ReadFiles(1, "sha256:old")
	require.True(t, dataservices.IsErrObjectNotFound(err))
}

func TestDeleteByStackRemovesEntriesAndCopies(t *testing.T) {
	t.Parallel()

	service := newTestService(t)

	for stackID := portainer.StackID(1); stackID <= 2; stackID++ {
		entry := finished(stackID, 1)
		entry.FilesHash, entry.FilesStored = "sha256:a", true
		require.NoError(t, service.SaveFiles(&portainer.StackDeploymentFiles{StackID: stackID, FilesHash: "sha256:a"}))
		require.NoError(t, service.Create(entry))
	}

	require.NoError(t, service.DeleteByStack(1))

	entries, err := service.ReadByStack(1)
	require.NoError(t, err)
	require.Empty(t, entries)
	_, err = service.ReadFiles(1, "sha256:a")
	require.True(t, dataservices.IsErrObjectNotFound(err))

	entries, err = service.ReadByStack(2)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	_, err = service.ReadFiles(2, "sha256:a")
	require.NoError(t, err)

	all, err := service.ReadAllFiles()
	require.NoError(t, err)
	require.Len(t, all, 1)
}
