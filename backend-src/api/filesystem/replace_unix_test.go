//go:build !windows

package filesystem

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func writeReplaceSource(t *testing.T) string {
	t.Helper()

	from := t.TempDir()

	err := os.MkdirAll(JoinPaths(from, "sub"), 0o755)
	require.NoError(t, err)

	err = os.WriteFile(JoinPaths(from, "run.sh"), []byte("new"), 0o755)
	require.NoError(t, err)
	err = os.Chmod(JoinPaths(from, "run.sh"), 0o755)
	require.NoError(t, err)

	err = os.WriteFile(JoinPaths(from, "sub", "compose.yml"), []byte("services: {}"), 0o644)
	require.NoError(t, err)

	return from
}

func requireReplaced(t *testing.T, to string) {
	t.Helper()

	info, err := os.Lstat(JoinPaths(to, "run.sh"))
	require.NoError(t, err)
	require.True(t, info.Mode().IsRegular())
	require.Equal(t, os.FileMode(0o755), info.Mode().Perm())

	content, err := os.ReadFile(JoinPaths(to, "run.sh"))
	require.NoError(t, err)
	require.Equal(t, "new", string(content))

	info, err = os.Lstat(JoinPaths(to, "sub"))
	require.NoError(t, err)
	require.True(t, info.IsDir())

	content, err = os.ReadFile(JoinPaths(to, "sub", "compose.yml"))
	require.NoError(t, err)
	require.Equal(t, "services: {}", string(content))

	err = walkNames(to, func(name string) {
		require.NotContains(t, name, replaceTmpPrefix, "no temporary file may be left behind")
	})
	require.NoError(t, err)
}

func walkNames(dir string, fn func(string)) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}

	for _, e := range entries {
		fn(e.Name())

		if e.IsDir() {
			if err := walkNames(JoinPaths(dir, e.Name()), fn); err != nil {
				return err
			}
		}
	}

	return nil
}

func TestReplaceDirContents_ReplacesSymlinkedFileWithoutTouchingTarget(t *testing.T) {
	t.Parallel()

	from := writeReplaceSource(t)
	to := t.TempDir()
	outside := t.TempDir()

	target := JoinPaths(outside, "secret")
	err := os.WriteFile(target, []byte("untouched"), 0o600)
	require.NoError(t, err)

	err = os.Symlink(target, JoinPaths(to, "run.sh"))
	require.NoError(t, err)

	err = ReplaceDirContents(from, to)
	require.NoError(t, err)

	requireReplaced(t, to)

	content, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, "untouched", string(content))

	info, err := os.Stat(target)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestReplaceDirContents_ReplacesSymlinkedDirectoryWithoutWritingOutside(t *testing.T) {
	t.Parallel()

	from := writeReplaceSource(t)
	to := t.TempDir()
	outside := t.TempDir()

	err := os.Symlink(outside, JoinPaths(to, "sub"))
	require.NoError(t, err)

	err = ReplaceDirContents(from, to)
	require.NoError(t, err)

	requireReplaced(t, to)

	entries, err := os.ReadDir(outside)
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestReplaceDirContents_DoesNotBlockOnFIFO(t *testing.T) {
	t.Parallel()

	from := writeReplaceSource(t)
	to := t.TempDir()

	err := syscall.Mkfifo(JoinPaths(to, "run.sh"), 0o644)
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() {
		done <- ReplaceDirContents(from, to)
	}()

	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("ReplaceDirContents blocked on a FIFO in the destination")
	}

	requireReplaced(t, to)
}

func TestReplaceDirContents_ReplacesDirectoryAndFileInTheWay(t *testing.T) {
	t.Parallel()

	from := writeReplaceSource(t)
	to := t.TempDir()

	// a directory where a file goes, and a file where a directory goes
	err := os.MkdirAll(JoinPaths(to, "run.sh", "nested"), 0o755)
	require.NoError(t, err)

	err = os.WriteFile(JoinPaths(to, "sub"), []byte("not a dir"), 0o644)
	require.NoError(t, err)

	err = ReplaceDirContents(from, to)
	require.NoError(t, err)

	requireReplaced(t, to)
}

func TestReplaceFile_RejectsDestinationOutsideRoot(t *testing.T) {
	t.Parallel()

	from := writeReplaceSource(t)
	root := t.TempDir()

	escaped := JoinPaths(filepath.Dir(root), "escaped")

	err := replaceFile(root, JoinPaths(from, "run.sh"), escaped)
	require.ErrorContains(t, err, "outside")
	require.NoFileExists(t, escaped)
}

func TestReplaceDirContents_ReplacesReadOnlyFile(t *testing.T) {
	t.Parallel()

	from := writeReplaceSource(t)
	to := t.TempDir()

	err := os.WriteFile(JoinPaths(to, "run.sh"), []byte("old"), 0o444)
	require.NoError(t, err)
	err = os.Chmod(JoinPaths(to, "run.sh"), 0o444)
	require.NoError(t, err)

	err = ReplaceDirContents(from, to)
	require.NoError(t, err)

	requireReplaced(t, to)
}

// Not parallel: it changes the working directory to copy from "."
func TestCopyDirs_KeepDotfilesWhenCopyingFromCurrentDir(t *testing.T) {
	from := t.TempDir()

	err := os.MkdirAll(JoinPaths(from, "sub"), 0o755)
	require.NoError(t, err)
	err = os.WriteFile(JoinPaths(from, ".env"), []byte("env"), 0o644)
	require.NoError(t, err)
	err = os.WriteFile(JoinPaths(from, "sub", ".hidden"), []byte("hidden"), 0o644)
	require.NoError(t, err)

	t.Chdir(from)

	for _, fromDir := range []string{".", "./", "." + string(filepath.Separator)} {
		replaced := t.TempDir()
		err = ReplaceDirContents(fromDir, replaced)
		require.NoError(t, err)

		copied := t.TempDir()
		err = CopyDir(fromDir, copied, false)
		require.NoError(t, err)

		for _, to := range []string{replaced, copied} {
			require.FileExists(t, JoinPaths(to, ".env"))
			require.FileExists(t, JoinPaths(to, "sub", ".hidden"))
			require.NoFileExists(t, JoinPaths(to, "env"))
		}
	}
}

func TestReplaceDirContents_ReplacesLongFileName(t *testing.T) {
	t.Parallel()

	from := t.TempDir()
	to := t.TempDir()

	name := strings.Repeat("a", 250)

	err := os.WriteFile(JoinPaths(from, name), []byte("new"), 0o644)
	require.NoError(t, err)

	err = os.WriteFile(JoinPaths(to, name), []byte("old"), 0o644)
	require.NoError(t, err)

	err = ReplaceDirContents(from, to)
	require.NoError(t, err)

	content, err := os.ReadFile(JoinPaths(to, name))
	require.NoError(t, err)
	require.Equal(t, "new", string(content))

	entries, err := os.ReadDir(to)
	require.NoError(t, err)
	require.Len(t, entries, 1)
}
