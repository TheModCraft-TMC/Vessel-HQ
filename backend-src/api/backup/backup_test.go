package backup

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/archive"
	"github.com/portainer/portainer/api/crypto"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/datastore"
	"github.com/portainer/portainer/api/filesystem"
	"github.com/portainer/portainer/api/http/offlinegate"
	"github.com/portainer/portainer/api/internal/testhelpers"
	"github.com/portainer/portainer/api/stacks/stackutils"
	"github.com/portainer/portainer/pkg/fips"

	"github.com/stretchr/testify/require"
)

type hangingDataStore struct {
	dataservices.DataStore
	block chan struct{}
}

func (d *hangingDataStore) BackupTo(w io.Writer) error {
	<-d.block
	return nil
}

func init() {
	fips.InitFIPS(false)
}

func TestGetRestoreSourcePath_DBAtRoot(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	err := os.WriteFile(filesystem.JoinPaths(dir, "portainer.db"), []byte("db"), 0o600)
	require.NoError(t, err)

	result, err := getRestoreSourcePath(dir)
	require.NoError(t, err)
	require.Equal(t, dir, result)
}

func TestGetRestoreSourcePath_EncryptedDBAtRoot(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	err := os.WriteFile(filesystem.JoinPaths(dir, "portainer.edb"), []byte("db"), 0o600)
	require.NoError(t, err)

	result, err := getRestoreSourcePath(dir)
	require.NoError(t, err)
	require.Equal(t, dir, result)
}

func TestGetRestoreSourcePath_DBInSubdirectory(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	sub := filesystem.JoinPaths(dir, "backup-2024-01-01")
	err := os.Mkdir(sub, 0o700)
	require.NoError(t, err)

	err = os.WriteFile(filesystem.JoinPaths(sub, "portainer.db"), []byte("db"), 0o600)
	require.NoError(t, err)

	result, err := getRestoreSourcePath(dir)
	require.NoError(t, err)
	require.Equal(t, sub, result)
}

func TestGetRestoreSourcePath_NoDBFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	err := os.WriteFile(filesystem.JoinPaths(dir, "other.file"), []byte("data"), 0o600)
	require.NoError(t, err)

	result, err := getRestoreSourcePath(dir)
	require.NoError(t, err)
	require.Equal(t, dir, result)
}

func TestGetRestoreSourcePath_EmptyDir(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	result, err := getRestoreSourcePath(dir)
	require.NoError(t, err)
	require.Equal(t, dir, result)
}

func TestEncryptDecrypt_RoundTrip(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	plaintext := []byte("sensitive portainer backup data")

	srcPath := filesystem.JoinPaths(dir, "archive.tar.gz")
	err := os.WriteFile(srcPath, plaintext, 0o600)
	require.NoError(t, err)

	encryptedPath, err := encrypt(srcPath, "mysecretpassword")
	require.NoError(t, err)
	require.Equal(t, srcPath+".encrypted", encryptedPath)

	encryptedData, err := os.ReadFile(encryptedPath)
	require.NoError(t, err)

	decryptedReader, err := crypto.AesDecrypt(bytes.NewReader(encryptedData), []byte("mysecretpassword"))
	require.NoError(t, err)

	decrypted, err := io.ReadAll(decryptedReader)
	require.NoError(t, err)
	require.Equal(t, plaintext, decrypted)
}

func TestEncryptDecrypt_WrongPassword(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	srcPath := filesystem.JoinPaths(dir, "archive.tar.gz")
	err := os.WriteFile(srcPath, []byte("data"), 0o600)
	require.NoError(t, err)

	encryptedPath, err := encrypt(srcPath, "correctpassword")
	require.NoError(t, err)

	encryptedData, err := os.ReadFile(encryptedPath)
	require.NoError(t, err)

	_, err = crypto.AesDecrypt(bytes.NewReader(encryptedData), []byte("wrongpassword"))
	require.Error(t, err)
}

func Test_backupDb_timesOutWhenBackupToHangs(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ds := &hangingDataStore{DataStore: testhelpers.NewDatastore(), block: make(chan struct{})}

		err := backupDb(t.TempDir(), ds)
		require.Error(t, err)

		close(ds.block)
	})
}

func TestCreateBackupArchive_NoPassword(t *testing.T) {
	t.Parallel()

	_, store := datastore.MustNewTestStore(t, true, false)
	storePath := store.GetConnection().GetStorePath()
	gate := offlinegate.NewOfflineGate()

	archivePath, err := CreateBackupArchive("", gate, store, storePath)
	require.NoError(t, err)

	f, err := os.Open(archivePath)
	require.NoError(t, err)
	t.Cleanup(func() {
		err := f.Close()
		require.NoError(t, err)
	})

	extractDir := t.TempDir()
	err = archive.ExtractTarGz(f, extractDir)
	require.NoError(t, err)

	dbFound := false
	err = filepath.Walk(extractDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.Name() == "portainer.db" {
			dbFound = true
		}

		return nil
	})
	require.NoError(t, err)
	require.True(t, dbFound, "archive should contain portainer.db")
}

func TestCreateBackupArchive_WithPassword(t *testing.T) {
	t.Parallel()

	_, store := datastore.MustNewTestStore(t, true, false)
	storePath := store.GetConnection().GetStorePath()
	gate := offlinegate.NewOfflineGate()

	archivePath, err := CreateBackupArchive("backup-secret", gate, store, storePath)
	require.NoError(t, err)
	require.Contains(t, archivePath, ".encrypted")

	encryptedData, err := os.ReadFile(archivePath)
	require.NoError(t, err)

	decryptedReader, err := crypto.AesDecrypt(bytes.NewReader(encryptedData), []byte("backup-secret"))
	require.NoError(t, err)

	extractDir := t.TempDir()
	err = archive.ExtractTarGz(decryptedReader, extractDir)
	require.NoError(t, err)

	dbFound := false
	err = filepath.Walk(extractDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.Name() == "portainer.db" {
			dbFound = true
		}

		return nil
	})
	require.NoError(t, err)
	require.True(t, dbFound, "decrypted archive should contain portainer.db")
}

func TestRestoreArchive_NoPassword(t *testing.T) {
	t.Parallel()

	_, store1 := datastore.MustNewTestStore(t, true, false)
	storePath1 := store1.GetConnection().GetStorePath()
	gate := offlinegate.NewOfflineGate()

	archivePath, err := CreateBackupArchive("", gate, store1, storePath1)
	require.NoError(t, err)

	archiveData, err := os.ReadFile(archivePath)
	require.NoError(t, err)

	_, store2 := datastore.MustNewTestStore(t, true, false)
	storePath2 := store2.GetConnection().GetStorePath()

	ctx, cancel := context.WithCancel(t.Context())
	err = RestoreArchive(bytes.NewReader(archiveData), "", storePath2, gate, store2, cancel)
	require.NoError(t, err)

	require.ErrorIs(t, ctx.Err(), context.Canceled)

	_, err = os.Stat(filesystem.JoinPaths(storePath2, "portainer.db"))
	require.NoError(t, err)
}

func TestRestoreArchive_WithPassword(t *testing.T) {
	t.Parallel()

	_, store1 := datastore.MustNewTestStore(t, true, false)
	storePath1 := store1.GetConnection().GetStorePath()
	gate := offlinegate.NewOfflineGate()

	archivePath, err := CreateBackupArchive("restore-secret", gate, store1, storePath1)
	require.NoError(t, err)

	archiveData, err := os.ReadFile(archivePath)
	require.NoError(t, err)

	_, store2 := datastore.MustNewTestStore(t, true, false)
	storePath2 := store2.GetConnection().GetStorePath()

	ctx, cancel := context.WithCancel(t.Context())
	err = RestoreArchive(bytes.NewReader(archiveData), "restore-secret", storePath2, gate, store2, cancel)
	require.NoError(t, err)

	require.ErrorIs(t, ctx.Err(), context.Canceled)

	_, err = os.Stat(filesystem.JoinPaths(storePath2, "portainer.db"))
	require.NoError(t, err)
}

func TestRestoreArchive_WrongPassword(t *testing.T) {
	t.Parallel()

	_, store1 := datastore.MustNewTestStore(t, true, false)
	storePath1 := store1.GetConnection().GetStorePath()
	gate := offlinegate.NewOfflineGate()

	archivePath, err := CreateBackupArchive("correct-password", gate, store1, storePath1)
	require.NoError(t, err)

	archiveData, err := os.ReadFile(archivePath)
	require.NoError(t, err)

	_, store2 := datastore.MustNewTestStore(t, true, false)
	storePath2 := store2.GetConnection().GetStorePath()

	_, cancel := context.WithCancel(t.Context())
	err = RestoreArchive(bytes.NewReader(archiveData), "wrong-password", storePath2, gate, store2, cancel)
	require.Error(t, err)
}

// A backup leaves out the stack.env files Vessel wrote, which hold resolved values, and the ones
// it cannot tell from an older version's (a Git stack with no variables). It keeps a stack.env
// Vessel never writes, such as a Swarm stack's
func TestCreateBackupArchive_LeavesOutGeneratedStackEnv(t *testing.T) {
	t.Parallel()

	_, store := datastore.MustNewTestStore(t, true, false)
	storePath := store.GetConnection().GetStorePath()

	writeProject := func(stack *portainer.Stack, envContent string) {
		stack.ProjectPath = filesystem.JoinPaths(storePath, "compose", strconv.Itoa(int(stack.ID)))
		envContent = strings.ReplaceAll(envContent, "MARK\n", stackutils.GeneratedEnvFileMarker)
		require.NoError(t, os.MkdirAll(stack.ProjectPath, 0o700))
		require.NoError(t, os.WriteFile(filesystem.JoinPaths(stack.ProjectPath, "docker-compose.yml"), []byte("services: {}\n"), 0o600))
		require.NoError(t, os.WriteFile(filesystem.JoinPaths(stack.ProjectPath, "stack.env"), []byte(envContent), 0o600))
		require.NoError(t, store.Stack().Create(stack))
	}

	editor := &portainer.Stack{ID: 1, Name: "editor", Type: portainer.DockerComposeStack, Env: []portainer.Pair{{Name: "TOKEN", Value: "x"}}}
	writeProject(editor, "MARK\nTOKEN=fake-resolved-value\n")
	repo := &portainer.Stack{ID: 2, Name: "repo", Type: portainer.DockerComposeStack, WorkflowID: 1}
	writeProject(repo, "FROM_REPO_OR_OLDER_VERSION=1\n")
	swarm := &portainer.Stack{ID: 3, Name: "swarm", Type: portainer.DockerSwarmStack, WorkflowID: 1}
	writeProject(swarm, "FROM_REPO=1\n")

	archivePath, err := CreateBackupArchive("", offlinegate.NewOfflineGate(), store, storePath)
	require.NoError(t, err)

	f, err := os.Open(archivePath)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, f.Close()) })

	extractDir := t.TempDir()
	require.NoError(t, archive.ExtractTarGz(f, extractDir))

	var envFiles, composeFiles []string
	require.NoError(t, filepath.Walk(extractDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		content, _ := os.ReadFile(path)
		require.NotContains(t, string(content), "fake-resolved-value", path)

		switch info.Name() {
		case "stack.env":
			envFiles = append(envFiles, string(content))
		case "docker-compose.yml":
			composeFiles = append(composeFiles, path)
		}

		return nil
	}))

	require.Len(t, composeFiles, 3)
	require.Equal(t, []string{"FROM_REPO=1\n"}, envFiles)

	// The live files are left alone: the deployment that wrote one removes it, and an unclear
	// one is kept on disk
	require.FileExists(t, filesystem.JoinPaths(editor.ProjectPath, "stack.env"))
	require.FileExists(t, filesystem.JoinPaths(repo.ProjectPath, "stack.env"))
}
