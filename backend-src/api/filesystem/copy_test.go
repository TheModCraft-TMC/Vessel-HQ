package filesystem

import (
	"errors"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_copyFile_returnsError_whenSourceDoesNotExist(t *testing.T) {
	t.Parallel()
	tmpdir := t.TempDir()
	err := copyFile("does-not-exist", tmpdir, false)
	require.Error(t, err)
}

func Test_copyFile_shouldMakeAbackup(t *testing.T) {
	t.Parallel()
	tmpdir := t.TempDir()
	content := []byte("content")

	err := os.WriteFile(JoinPaths(tmpdir, "origin"), content, 0600)
	require.NoError(t, err)

	err = copyFile(JoinPaths(tmpdir, "origin"), JoinPaths(tmpdir, "copy"), false)
	require.NoError(t, err)

	copyContent, err := os.ReadFile(JoinPaths(tmpdir, "copy"))
	require.NoError(t, err)
	assert.Equal(t, content, copyContent)
}

func Test_CopyDir_shouldCopyAllFilesAndDirectories(t *testing.T) {
	t.Parallel()
	destination := t.TempDir()
	err := CopyDir("./testdata/copy_test", destination, true)
	require.NoError(t, err)

	assert.FileExists(t, JoinPaths(destination, "copy_test", "outer"))
	assert.FileExists(t, JoinPaths(destination, "copy_test", "dir", ".dotfile"))
	assert.FileExists(t, JoinPaths(destination, "copy_test", "dir", "inner"))
}

func Test_CopyDir_shouldCopyOnlyDirContents(t *testing.T) {
	t.Parallel()
	destination := t.TempDir()
	err := CopyDir("./testdata/copy_test", destination, false)
	require.NoError(t, err)

	assert.FileExists(t, JoinPaths(destination, "outer"))
	assert.FileExists(t, JoinPaths(destination, "dir", ".dotfile"))
	assert.FileExists(t, JoinPaths(destination, "dir", "inner"))
}

func Test_CopyPath_shouldSkipWhenNotExist(t *testing.T) {
	t.Parallel()
	tmpdir := t.TempDir()
	err := CopyPath("does-not-exists", tmpdir)
	require.NoError(t, err)

	assert.NoFileExists(t, tmpdir)
}

func Test_CopyPath_shouldCopyFile(t *testing.T) {
	t.Parallel()
	tmpdir := t.TempDir()
	content := []byte("content")

	err := os.WriteFile(JoinPaths(tmpdir, "file"), content, 0600)
	require.NoError(t, err)

	err = os.MkdirAll(JoinPaths(tmpdir, "backup"), 0700)
	require.NoError(t, err)

	err = CopyPath(JoinPaths(tmpdir, "file"), JoinPaths(tmpdir, "backup"))
	require.NoError(t, err)

	copyContent, err := os.ReadFile(JoinPaths(tmpdir, "backup", "file"))
	require.NoError(t, err)
	assert.Equal(t, content, copyContent)
}

func Test_CopyPath_shouldCopyDir(t *testing.T) {
	t.Parallel()
	destination := t.TempDir()
	err := CopyPath("./testdata/copy_test", destination)
	require.NoError(t, err)

	assert.FileExists(t, JoinPaths(destination, "copy_test", "outer"))
	assert.FileExists(t, JoinPaths(destination, "copy_test", "dir", ".dotfile"))
	assert.FileExists(t, JoinPaths(destination, "copy_test", "dir", "inner"))
}

func Test_RunWithTimeout_returnsUnderlyingResult(t *testing.T) {
	t.Parallel()

	require.NoError(t, RunWithTimeout("op", time.Hour, func() error { return nil }))

	boom := errors.New("boom")
	require.ErrorIs(t, RunWithTimeout("op", time.Hour, func() error { return boom }), boom)
}

func Test_RunWithTimeout_timesOutWhenFnNeverReturnsInTime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})

		err := RunWithTimeout("op", time.Hour, func() error {
			<-release
			return nil
		})
		require.Error(t, err)

		close(release)
	})
}

func Test_resolveBackupTimeout_returnsDefaultWhenUnset(t *testing.T) {
	t.Setenv(backupTimeoutEnvVar, "")
	assert.Equal(t, time.Hour, resolveBackupTimeout(time.Hour))
}

func Test_resolveBackupTimeout_usesParsedValue(t *testing.T) {
	t.Setenv(backupTimeoutEnvVar, "30m")
	assert.Equal(t, 30*time.Minute, resolveBackupTimeout(time.Hour))
}

func Test_resolveBackupTimeout_returnsDefaultWhenInvalid(t *testing.T) {
	t.Setenv(backupTimeoutEnvVar, "not-a-duration")
	assert.Equal(t, time.Hour, resolveBackupTimeout(time.Hour))
}

func TestCopyPathPanic(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := JoinPaths(dir, "myfile")

	err := os.WriteFile(p, []byte("contents"), 0644)
	require.NoError(t, err)

	err = os.Chmod(dir, 0)
	require.NoError(t, err)

	err = CopyPath(p, t.TempDir())
	require.Error(t, err)

	err = os.Chmod(dir, 0755)
	require.NoError(t, err)
}

func Test_copyFile_shouldKeepFileMode(t *testing.T) {
	t.Parallel()
	tmpdir := t.TempDir()

	err := os.WriteFile(JoinPaths(tmpdir, "script"), []byte("#!/bin/sh"), 0o755)
	require.NoError(t, err)

	err = copyFile(JoinPaths(tmpdir, "script"), JoinPaths(tmpdir, "copy"), false)
	require.NoError(t, err)

	info, err := os.Stat(JoinPaths(tmpdir, "copy"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), info.Mode().Perm())
}

func Test_CopyDir_and_ReplaceDirContents_existingFileMode(t *testing.T) {
	t.Parallel()

	f := func(copyDir func(from, to string) error, srcMode, dstMode, wantMode os.FileMode) {
		t.Helper()
		from := t.TempDir()
		to := t.TempDir()

		err := os.WriteFile(JoinPaths(from, "file"), []byte("new"), srcMode)
		require.NoError(t, err)
		err = os.Chmod(JoinPaths(from, "file"), srcMode)
		require.NoError(t, err)

		err = os.WriteFile(JoinPaths(to, "file"), []byte("old content that is longer"), dstMode)
		require.NoError(t, err)
		err = os.Chmod(JoinPaths(to, "file"), dstMode)
		require.NoError(t, err)

		err = copyDir(from, to)
		require.NoError(t, err)

		info, err := os.Stat(JoinPaths(to, "file"))
		require.NoError(t, err)
		assert.Equal(t, wantMode, info.Mode().Perm())

		content, err := os.ReadFile(JoinPaths(to, "file"))
		require.NoError(t, err)
		assert.Equal(t, "new", string(content))
	}

	copyDir := func(from, to string) error { return CopyDir(from, to, false) }

	// CopyDir keeps the mode of an existing file, so a restore never loosens it
	f(copyDir, 0o644, 0o600, 0o600)
	f(copyDir, 0o755, 0o644, 0o644)

	// ReplaceDirContents gives existing files the source mode
	f(ReplaceDirContents, 0o755, 0o644, 0o755)
	f(ReplaceDirContents, 0o644, 0o755, 0o644)
}
