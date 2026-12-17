package datastore

import (
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/filesystem"

	"github.com/stretchr/testify/require"
)

func TestExportImportKeepsStackDeploymentHistory(t *testing.T) {
	t.Parallel()

	_, source := MustNewTestStore(t, true, false)
	files := &portainer.StackDeploymentFiles{StackID: 1, FilesHash: "sha256:a", Files: []portainer.StackDeploymentFile{{Path: "docker-compose.yml", Content: []byte("services: {}\n")}}}
	require.NoError(t, source.StackDeployment().SaveFiles(files))
	entry := &portainer.StackDeployment{StackID: 1, EnvironmentID: 1, StartedAt: 1, Outcome: portainer.StackDeploymentOutcomeSuccess, FilesHash: "sha256:a", FilesStored: true}
	require.NoError(t, source.StackDeployment().Create(entry))

	file := filesystem.JoinPaths(t.TempDir(), "export.json")
	require.NoError(t, source.Export(file))

	_, target := MustNewTestStore(t, true, false)
	require.NoError(t, target.Import(file))

	imported, err := target.StackDeployment().Read(entry.ID)
	require.NoError(t, err)
	require.Equal(t, *entry, *imported)

	importedFiles, err := target.StackDeployment().ReadFiles(1, "sha256:a")
	require.NoError(t, err)
	require.Equal(t, *files, *importedFiles)
}
