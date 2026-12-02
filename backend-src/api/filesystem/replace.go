package filesystem

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/portainer/portainer/api/logs"

	"github.com/rs/zerolog/log"
)

// ReplaceDirContents copies the regular files of fromDir into toDir with the mode of their source,
// replacing what is already at each destination path. Every write stays inside toDir: symlinks,
// FIFOs, devices and other non-regular entries found in toDir are removed instead of followed or
// opened, and each file is written to a temporary file that is then renamed into place.
func ReplaceDirContents(fromDir, toDir string) error {
	root := filepath.Clean(toDir)
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}

	return copyDir(fromDir, root, false, func(src, dst string) error {
		return replaceFile(root, src, dst)
	})
}

// replaceTmpPrefix names the temporary files; it does not include the destination name so that
// names close to the file system limit can still be replaced
const replaceTmpPrefix = ".replace-tmp-"

func replaceFile(root, src, dst string) error {
	rel, err := filepath.Rel(root, dst)
	if err != nil {
		return err
	}

	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("destination %q is outside %q", dst, root)
	}

	if err := ensureDirInRoot(root, filepath.Dir(rel)); err != nil {
		return err
	}

	if err := removeNonRegular(dst); err != nil {
		return err
	}

	from, err := os.Open(src)
	if err != nil {
		return err
	}
	defer logs.CloseAndLogErr(from)

	info, err := from.Stat()
	if err != nil {
		return err
	}

	tmp, err := os.CreateTemp(filepath.Dir(dst), replaceTmpPrefix+"*")
	if err != nil {
		return err
	}

	if err := writeTmpFile(tmp, from, info.Mode().Perm()); err != nil {
		if removeErr := os.Remove(tmp.Name()); removeErr != nil {
			log.Warn().Err(removeErr).Str("file", tmp.Name()).Msg("failed to remove temporary file")
		}

		return err
	}

	if err := os.Rename(tmp.Name(), dst); err != nil {
		if removeErr := os.Remove(tmp.Name()); removeErr != nil {
			log.Warn().Err(removeErr).Str("file", tmp.Name()).Msg("failed to remove temporary file")
		}

		return err
	}

	return nil
}

func writeTmpFile(tmp *os.File, from io.Reader, perm os.FileMode) error {
	if err := tmp.Chmod(perm); err != nil {
		return errors.Join(err, tmp.Close())
	}

	if _, err := io.Copy(tmp, from); err != nil {
		return errors.Join(err, tmp.Close())
	}

	return tmp.Close()
}

// ensureDirInRoot makes every component of rel a real directory under root, replacing symlinks and
// other entries so that nothing below root resolves outside of it.
func ensureDirInRoot(root, rel string) error {
	if rel == "." {
		return nil
	}

	current := root
	for part := range strings.SplitSeq(rel, string(filepath.Separator)) {
		current = JoinPaths(current, part)

		info, err := os.Lstat(current)
		if err == nil && info.IsDir() {
			continue
		}

		if err == nil {
			if err := os.Remove(current); err != nil {
				return err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}

		if err := os.Mkdir(current, 0o755); err != nil {
			return err
		}
	}

	return nil
}

// removeNonRegular removes path unless it is missing or a regular file.
func removeNonRegular(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}

	if info.Mode().IsRegular() {
		return nil
	}

	if info.IsDir() {
		return os.RemoveAll(path)
	}

	return os.Remove(path)
}
