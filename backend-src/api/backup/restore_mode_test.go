package backup

import (
	"os"
	"testing"

	"github.com/portainer/portainer/api/filesystem"

	"github.com/stretchr/testify/require"
)

// Restoring over an existing private file keeps its mode; extracted archive files are created with
// a default mode and must not loosen it.
func TestRestoreFiles_KeepsExistingFileMode(t *testing.T) {
	t.Parallel()

	srcDir := t.TempDir()
	destDir := t.TempDir()

	err := os.WriteFile(filesystem.JoinPaths(srcDir, "portainer.key"), []byte("restored-key"), 0o644)
	require.NoError(t, err)
	err = os.Chmod(filesystem.JoinPaths(srcDir, "portainer.key"), 0o644)
	require.NoError(t, err)

	err = os.WriteFile(filesystem.JoinPaths(destDir, "portainer.key"), []byte("current-key"), 0o600)
	require.NoError(t, err)
	err = os.Chmod(filesystem.JoinPaths(destDir, "portainer.key"), 0o600)
	require.NoError(t, err)

	err = restoreFiles(srcDir, destDir)
	require.NoError(t, err)

	info, err := os.Stat(filesystem.JoinPaths(destDir, "portainer.key"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	content, err := os.ReadFile(filesystem.JoinPaths(destDir, "portainer.key"))
	require.NoError(t, err)
	require.Equal(t, "restored-key", string(content))
}
