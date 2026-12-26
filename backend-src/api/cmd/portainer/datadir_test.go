package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPrepareDataDirCreatesMissingDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")

	require.NoError(t, prepareDataDir(dir))

	info, err := os.Stat(dir)
	require.NoError(t, err)
	require.True(t, info.IsDir())
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Empty(t, entries, "the write check leaves nothing behind")
}

func TestPrepareDataDirKeepsExistingData(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "portainer.db")
	require.NoError(t, os.WriteFile(db, []byte("existing"), 0o600))

	require.NoError(t, prepareDataDir(dir))

	content, err := os.ReadFile(db)
	require.NoError(t, err)
	require.Equal(t, "existing", string(content))
}

func TestPrepareDataDirExplainsAnUnwritableDirectory(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can write to a read-only directory")
	}

	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	err := prepareDataDir(dir)

	require.ErrorContains(t, err, "cannot be written by UID")
	require.ErrorContains(t, err, "named Docker volume")
	require.ErrorContains(t, err, "Existing data was not changed")
}
