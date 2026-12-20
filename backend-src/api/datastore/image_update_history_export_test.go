package datastore

import (
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/filesystem"

	"github.com/stretchr/testify/require"
)

func TestExportImportKeepsImageUpdateHistory(t *testing.T) {
	t.Parallel()

	_, source := MustNewTestStore(t, true, false)
	entry := &portainer.ImageUpdateHistoryEntry{WorkloadKey: "1/web/app", StackID: 1, EnvironmentID: 1, DeployedDigest: "sha256:abc", Outcome: portainer.ImageUpdateOutcomeSuccess}
	require.NoError(t, source.ImageUpdateHistory().Create(entry))

	file := filesystem.JoinPaths(t.TempDir(), "export.json")
	require.NoError(t, source.Export(file))

	_, target := MustNewTestStore(t, true, false)
	require.NoError(t, target.Import(file))

	imported, err := target.ImageUpdateHistory().Read(entry.ID)
	require.NoError(t, err)
	require.Equal(t, *entry, *imported)
}
