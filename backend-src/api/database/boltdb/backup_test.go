package boltdb

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/filesystem"

	"github.com/stretchr/testify/require"
	bolt "go.etcd.io/bbolt"
)

const (
	rewriteBucketName = "records"
	otherBucketName   = "other"
	secretPrefix      = "s3cret-token-"
)

var testKey = []byte("apassphrasewhichneedstobe32bytes")

type tokenRecord struct {
	ID    int    `json:"id"`
	Token string `json:"token"`
}

var removeTokens = portainer.BackupRewrites{
	rewriteBucketName: func(value []byte) ([]byte, bool, error) {
		if !bytes.Contains(value, []byte(secretPrefix)) {
			return value, false, nil
		}

		return []byte(`{"id":1,"token":"removed"}`), true, nil
	},
}

func openTestConnection(t *testing.T, dir string, key []byte) *DbConnection {
	t.Helper()

	connection := &DbConnection{Path: dir, EncryptionKey: key}
	require.NoError(t, connection.SetEncrypted(key != nil))
	require.NoError(t, connection.Open())

	return connection
}

// seed stores a record whose token changes several times, so the file keeps
// earlier versions in freed pages, plus a bucket the rewrite does not touch.
func seed(t *testing.T, connection *DbConnection) {
	t.Helper()

	require.NoError(t, connection.UpdateTx(func(tx portainer.Transaction) error {
		require.NoError(t, tx.SetServiceName(rewriteBucketName))
		require.NoError(t, tx.SetServiceName(otherBucketName))

		return tx.CreateObjectWithId(otherBucketName, 3, tokenRecord{ID: 3, Token: "kept"})
	}))
	for i := range 5 {
		require.NoError(t, connection.UpdateTx(func(tx portainer.Transaction) error {
			return tx.UpdateObject(rewriteBucketName, connection.ConvertToKey(1), tokenRecord{ID: 1, Token: secretPrefix + strings.Repeat("x", 512) + string(rune('a'+i))})
		}))
	}
	require.NoError(t, connection.Update(func(tx *bolt.Tx) error {
		bucket := tx.Bucket([]byte(otherBucketName))
		if _, err := bucket.CreateBucket([]byte("nested")); err != nil {
			return err
		}

		return bucket.SetSequence(42)
	}))
}

func writeBackup(t *testing.T, connection *DbConnection) string {
	t.Helper()

	var backup bytes.Buffer
	require.NoError(t, connection.BackupTo(&backup, removeTokens))

	path := filesystem.JoinPaths(t.TempDir(), connection.GetDatabaseFileName())
	require.NoError(t, os.WriteFile(path, backup.Bytes(), 0o600))

	return path
}

func readToken(t *testing.T, path string, key []byte, bucket string, id int) string {
	t.Helper()

	connection := openTestConnection(t, filepath.Dir(path), key)
	defer func() { require.NoError(t, connection.Close()) }()

	var record tokenRecord
	require.NoError(t, connection.GetObject(bucket, connection.ConvertToKey(id), &record))

	return record.Token
}

func TestBackupToRewritesAndLeavesNoStalePages(t *testing.T) {
	t.Parallel()

	connection := openTestConnection(t, t.TempDir(), nil)
	seed(t, connection)

	// A raw copy of the live file still holds earlier versions of the record.
	var raw bytes.Buffer
	require.NoError(t, connection.View(func(tx *bolt.Tx) error {
		_, err := tx.WriteTo(&raw)
		return err
	}))
	require.Greater(t, bytes.Count(raw.Bytes(), []byte(secretPrefix)), 1, "the test needs stale pages")

	path := writeBackup(t, connection)

	content, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NotContains(t, string(content), secretPrefix)

	require.Equal(t, "removed", readToken(t, path, nil, rewriteBucketName, 1))
	require.Equal(t, "kept", readToken(t, path, nil, otherBucketName, 3))

	db, err := bolt.Open(path, 0o600, &bolt.Options{ReadOnly: true})
	require.NoError(t, err)
	require.NoError(t, db.View(func(tx *bolt.Tx) error {
		bucket := tx.Bucket([]byte(otherBucketName))
		require.Equal(t, uint64(42), bucket.Sequence(), "sequences keep new IDs unique after a restore")
		require.NotNil(t, bucket.Bucket([]byte("nested")))
		return nil
	}))
	require.NoError(t, db.Close())

	// The live database is not rewritten and no working copy is left behind.
	var live tokenRecord
	require.NoError(t, connection.GetObject(rewriteBucketName, connection.ConvertToKey(1), &live))
	require.True(t, strings.HasPrefix(live.Token, secretPrefix))
	entries, err := os.ReadDir(connection.Path)
	require.NoError(t, err)
	for _, entry := range entries {
		require.False(t, strings.HasPrefix(entry.Name(), backupDirPrefix), entry.Name())
	}
	require.NoError(t, connection.Close())
}

func TestBackupToRewritesEncryptedValues(t *testing.T) {
	t.Parallel()

	connection := openTestConnection(t, t.TempDir(), testKey)
	seed(t, connection)
	path := writeBackup(t, connection)
	require.NoError(t, connection.Close())

	require.Equal(t, EncryptedDatabaseFileName, filepath.Base(path))
	require.Equal(t, "removed", readToken(t, path, testKey, rewriteBucketName, 1), "the rewritten value is encrypted again with the same key")
	require.Equal(t, "kept", readToken(t, path, testKey, otherBucketName, 3))
}

func TestRewriteDatabaseFile(t *testing.T) {
	t.Parallel()

	copyOf := func(t *testing.T, key []byte) string {
		source := openTestConnection(t, t.TempDir(), key)
		seed(t, source)
		require.NoError(t, source.Close())

		path := filesystem.JoinPaths(t.TempDir(), source.GetDatabaseFileName())
		content, err := os.ReadFile(source.GetDatabaseFilePath())
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, content, 0o600))

		return path
	}

	t.Run("plain", func(t *testing.T) {
		t.Parallel()
		path := copyOf(t, nil)

		// The server's key does not matter for a plain file.
		require.NoError(t, (&DbConnection{EncryptionKey: testKey}).RewriteDatabaseFile(path, removeTokens))

		content, err := os.ReadFile(path)
		require.NoError(t, err)
		require.NotContains(t, string(content), secretPrefix)
		require.Equal(t, "removed", readToken(t, path, nil, rewriteBucketName, 1))
		_, err = os.Stat(path + ".rewritten")
		require.ErrorIs(t, err, os.ErrNotExist)
	})

	t.Run("plain with a stray rewritten file", func(t *testing.T) {
		t.Parallel()
		path := copyOf(t, nil)
		require.NoError(t, os.WriteFile(path+".rewritten", []byte("stray"), 0o600))

		require.NoError(t, (&DbConnection{}).RewriteDatabaseFile(path, removeTokens))
		require.Equal(t, "removed", readToken(t, path, nil, rewriteBucketName, 1))
	})

	t.Run("encrypted", func(t *testing.T) {
		t.Parallel()
		path := copyOf(t, testKey)

		require.NoError(t, (&DbConnection{EncryptionKey: testKey}).RewriteDatabaseFile(path, removeTokens))
		require.Equal(t, "removed", readToken(t, path, testKey, rewriteBucketName, 1))
	})

	t.Run("encrypted without a key", func(t *testing.T) {
		t.Parallel()
		path := copyOf(t, testKey)
		before, err := os.ReadFile(path)
		require.NoError(t, err)

		require.ErrorIs(t, (&DbConnection{}).RewriteDatabaseFile(path, removeTokens), ErrNoEncryptionKey)

		after, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, before, after)
	})

	t.Run("encrypted with another key and nothing to rewrite", func(t *testing.T) {
		t.Parallel()
		path := copyOf(t, testKey)

		err := (&DbConnection{EncryptionKey: []byte("another-passphrase-of-32-bytes!!")}).RewriteDatabaseFile(path, portainer.BackupRewrites{"missing": removeTokens[rewriteBucketName]})
		require.ErrorIs(t, err, ErrDecryptionFailed, "the key is checked even when no record is rewritten")
	})

	t.Run("encrypted with another key", func(t *testing.T) {
		t.Parallel()
		path := copyOf(t, testKey)
		before, err := os.ReadFile(path)
		require.NoError(t, err)

		err = (&DbConnection{EncryptionKey: []byte("another-passphrase-of-32-bytes!!")}).RewriteDatabaseFile(path, removeTokens)
		require.ErrorIs(t, err, ErrDecryptionFailed)

		after, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, before, after, "a failed rewrite leaves the file as it was")
		_, err = os.Stat(path + ".rewritten")
		require.ErrorIs(t, err, os.ErrNotExist)
	})
}

func TestOpenRemovesUnfinishedBackups(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	leftover := filesystem.JoinPaths(dir, backupDirPrefix+"123")
	require.NoError(t, os.MkdirAll(leftover, 0o700))
	require.NoError(t, os.WriteFile(filesystem.JoinPaths(leftover, "snapshot.db"), []byte(secretPrefix), 0o600))
	other := filesystem.JoinPaths(dir, ".backup-made-by-hand")
	require.NoError(t, os.MkdirAll(other, 0o700))

	connection := openTestConnection(t, dir, nil)
	defer func() { require.NoError(t, connection.Close()) }()

	_, err := os.Stat(leftover)
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = os.Stat(other)
	require.NoError(t, err, "other folders are kept")
}
