package backup

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/archive"
	"github.com/portainer/portainer/api/database"
	"github.com/portainer/portainer/api/datastore"
	"github.com/portainer/portainer/api/filesystem"
	"github.com/portainer/portainer/api/http/offlinegate"
	"github.com/portainer/portainer/api/nativeextensions"

	"github.com/stretchr/testify/require"
)

// The token is plain ASCII so a JSON encoder writes it as it is.
const webhookToken = "T0KEN-in-a-webhook-url"

func webhookURL(i int) string {
	return "https://hooks.example.com/notify/" + webhookToken + string(rune('a'+i))
}

// storeWithWebhook returns a store with one image schedule whose webhook target
// changed several times, so earlier targets are left in freed database pages.
func storeWithWebhook(t *testing.T, secure bool) (*datastore.Store, int) {
	t.Helper()

	_, store := datastore.MustNewTestStore(t, true, secure)
	record := nativeextensions.Record{Revision: 1, Status: "approved", Manifest: nativeextensions.Manifest{ID: "org.example.images", Name: "Images", Version: "1", APIVersion: "v1"}}
	require.NoError(t, store.NativeExtension().Create(&record))

	for i := range 4 {
		record.SetImageSchedule(nativeextensions.ImageAutomation{Version: i + 1, Enabled: true, Mode: "monitor-only", IntervalMinutes: 5, EnvironmentID: 1, StackID: 2, NotifyConfigured: true})
		notification := record.ImageNotification(1, 2)
		notification.SetTarget(webhookURL(i))
		notification.Deliveries = append(notification.Deliveries, nativeextensions.ImageDelivery{Repository: "nginx", Digest: "sha256:a", State: nativeextensions.NotifyFailed, Attempts: 1, Event: []byte(`{"repository":"nginx"}`)})
		record.SetImageNotification(notification)
		require.NoError(t, store.NativeExtension().Update(record.ID, &record))
	}

	return store, record.ID
}

func requireNoToken(t *testing.T, dir string) {
	t.Helper()

	files := 0
	require.NoError(t, filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		files++
		content, err := os.ReadFile(path)
		require.NoError(t, err)
		require.NotContains(t, string(content), webhookToken, path)

		return nil
	}))
	require.NotZero(t, files)
}

// openRestored opens the data folder a restore wrote, as the next server start does.
func openRestored(t *testing.T, storePath string, key []byte) *datastore.Store {
	t.Helper()

	connection, err := database.NewDatabase("boltdb", storePath, key, false)
	require.NoError(t, err)
	fileService, err := filesystem.NewService(storePath, "")
	require.NoError(t, err)
	store := datastore.NewStore(&portainer.CLIFlags{}, fileService, connection)
	_, err = store.Open()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })

	return store
}

func requireNeedsConfiguration(t *testing.T, store *datastore.Store, id int) {
	t.Helper()

	record, err := store.NativeExtension().Read(id)
	require.NoError(t, err)
	require.Empty(t, record.ImageNotifications, "no target and no delivery state is restored")

	schedule := record.ImageSchedule(1, 2)
	require.NotNil(t, schedule)
	require.True(t, schedule.Enabled, "the schedule itself is restored")
	require.False(t, schedule.NotifyConfigured)
	require.True(t, schedule.NotifyNeedsConfiguration)
}

func TestBackupArchiveLeavesOutWebhookTargets(t *testing.T) {
	t.Parallel()

	store, id := storeWithWebhook(t, false)
	storePath := store.GetConnection().GetStorePath()

	// The live database still has the target and earlier ones in freed pages.
	live, err := os.ReadFile(filesystem.JoinPaths(storePath, "portainer.db"))
	require.NoError(t, err)
	require.Contains(t, string(live), webhookToken)

	gate := offlinegate.NewOfflineGate()
	archivePath, err := CreateBackupArchive("", gate, store, storePath)
	require.NoError(t, err)
	archiveData, err := os.ReadFile(archivePath)
	require.NoError(t, err)

	// Every file in the archive, the database copy and the JSON export included.
	extracted := t.TempDir()
	require.NoError(t, archive.ExtractTarGz(bytes.NewReader(archiveData), extracted))
	requireNoToken(t, extracted)
	exports := 0
	require.NoError(t, filepath.Walk(extracted, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if matched, _ := filepath.Match("export-*.json", info.Name()); matched {
			exports++
		}
		return nil
	}))
	require.Equal(t, 1, exports, "the JSON export is part of the check")

	// The live database keeps its target.
	record, err := store.NativeExtension().Read(id)
	require.NoError(t, err)
	require.Equal(t, webhookURL(3), record.ImageNotification(1, 2).WebhookURL)

	_, target := datastore.MustNewTestStore(t, true, false)
	targetPath := target.GetConnection().GetStorePath()
	ctx, cancel := context.WithCancel(t.Context())
	require.NoError(t, RestoreArchive(bytes.NewReader(archiveData), "", targetPath, gate, target, cancel))
	require.ErrorIs(t, ctx.Err(), context.Canceled)

	requireNeedsConfiguration(t, openRestored(t, targetPath, nil), id)
}

func TestRestoreStripsWebhookTargetsFromOlderBackups(t *testing.T) {
	t.Parallel()

	for _, secure := range []bool{false, true} {
		t.Run(map[bool]string{false: "plain", true: "encrypted"}[secure], func(t *testing.T) {
			t.Parallel()

			// A backup taken before targets were left out: the raw database file.
			source, id := storeWithWebhook(t, secure)
			dbFile := source.GetConnection().GetDatabaseFileName()
			require.NoError(t, source.Close())
			content, err := os.ReadFile(filesystem.JoinPaths(source.GetConnection().GetStorePath(), dbFile))
			require.NoError(t, err)
			require.NoError(t, source.GetConnection().Open(), "reopened for the test cleanup")

			old := filesystem.JoinPaths(t.TempDir(), "backup")
			require.NoError(t, os.MkdirAll(old, 0o700))
			require.NoError(t, os.WriteFile(filesystem.JoinPaths(old, dbFile), content, 0o600))
			archivePath, err := archive.TarGzDir(old)
			require.NoError(t, err)
			archiveData, err := os.ReadFile(archivePath)
			require.NoError(t, err)

			_, target := datastore.MustNewTestStore(t, true, secure)
			targetPath := target.GetConnection().GetStorePath()
			_, cancel := context.WithCancel(t.Context())
			require.NoError(t, RestoreArchive(bytes.NewReader(archiveData), "", targetPath, offlinegate.NewOfflineGate(), target, cancel))

			if !secure {
				restored, err := os.ReadFile(filesystem.JoinPaths(targetPath, dbFile))
				require.NoError(t, err)
				require.NotContains(t, string(restored), webhookToken, "the restored file is compacted, not only rewritten")
			}

			var key []byte
			if secure {
				key = []byte("apassphrasewhichneedstobe32bytes")
			}
			requireNeedsConfiguration(t, openRestored(t, targetPath, key), id)
		})
	}
}

func TestRestoreOfAnEncryptedBackupWithAnotherKeyKeepsTheServerRunning(t *testing.T) {
	t.Parallel()

	// No native extensions: the key is still checked.
	_, source := datastore.MustNewTestStore(t, true, true)
	gate := offlinegate.NewOfflineGate()
	archivePath, err := CreateBackupArchive("", gate, source, source.GetConnection().GetStorePath())
	require.NoError(t, err)
	archiveData, err := os.ReadFile(archivePath)
	require.NoError(t, err)

	targetPath := t.TempDir()
	connection, err := database.NewDatabase("boltdb", targetPath, []byte("another-passphrase-of-32-bytes!!"), false)
	require.NoError(t, err)
	fileService, err := filesystem.NewService(targetPath, "")
	require.NoError(t, err)
	target := datastore.NewStore(&portainer.CLIFlags{}, fileService, connection)
	_, err = target.Open()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, target.Close()) })

	ctx, cancel := context.WithCancel(t.Context())
	err = RestoreArchive(bytes.NewReader(archiveData), "", targetPath, gate, target, cancel)
	require.ErrorContains(t, err, "encrypted with a key this server does not have")
	require.NoError(t, ctx.Err(), "no shutdown")
	_, err = target.User().ReadAll()
	require.NoError(t, err, "the running database was not closed")
}

func TestRestoreOfAnEncryptedBackupWithoutTheKeyKeepsTheServerRunning(t *testing.T) {
	t.Parallel()

	source, _ := storeWithWebhook(t, true)
	gate := offlinegate.NewOfflineGate()
	archivePath, err := CreateBackupArchive("", gate, source, source.GetConnection().GetStorePath())
	require.NoError(t, err)
	archiveData, err := os.ReadFile(archivePath)
	require.NoError(t, err)

	_, target := datastore.MustNewTestStore(t, true, false)
	targetPath := target.GetConnection().GetStorePath()
	ctx, cancel := context.WithCancel(t.Context())
	err = RestoreArchive(bytes.NewReader(archiveData), "", targetPath, gate, target, cancel)
	require.ErrorContains(t, err, "encrypted with a key this server does not have")
	require.NoError(t, ctx.Err(), "no shutdown")

	// The running database was not closed.
	_, err = target.User().ReadAll()
	require.NoError(t, err)
	_, err = os.Stat(filesystem.JoinPaths(targetPath, "portainer.edb"))
	require.ErrorIs(t, err, os.ErrNotExist)
}
