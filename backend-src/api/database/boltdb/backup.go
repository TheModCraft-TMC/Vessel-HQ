package boltdb

import (
	"crypto/aes"
	"crypto/cipher"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/filesystem"
	"github.com/portainer/portainer/api/logs"

	"github.com/rs/zerolog/log"
	bolt "go.etcd.io/bbolt"
)

// backupDirPrefix names the working folders of BackupTo in the data folder.
const backupDirPrefix = ".vessel-db-backup-"

// ErrNoEncryptionKey is returned when an encrypted database copy must be
// rewritten but this server has no encryption key.
var ErrNoEncryptionKey = errors.New("the database is encrypted, but this server has no encryption key")

// BackupTo writes a compacted copy of the database to w, with rewrites applied.
// It copies the live file in one read transaction, so other reads and writes
// are not blocked. Only the compacted copy is written to w: pages the live file
// freed, which can still hold earlier versions of rewritten records, are left
// behind.
func (connection *DbConnection) BackupTo(w io.Writer, rewrites portainer.BackupRewrites) error {
	// The working copies stay next to the live database, never in a folder
	// that is archived.
	dir, err := os.MkdirTemp(connection.Path, backupDirPrefix)
	if err != nil {
		return fmt.Errorf("failed to create the database backup folder: %w", err)
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			log.Warn().Err(err).Msg("failed to remove the database backup folder")
		}
	}()

	snapshot := filesystem.JoinPaths(dir, "snapshot.db")
	if err := connection.snapshotTo(snapshot); err != nil {
		return err
	}

	compacted := filesystem.JoinPaths(dir, "compacted.db")
	if err := rewriteAndCompact(snapshot, compacted, connection.gcm, rewrites); err != nil {
		return err
	}

	f, err := os.Open(compacted)
	if err != nil {
		return fmt.Errorf("failed to open the compacted database copy: %w", err)
	}
	defer logs.CloseAndLogErr(f)

	if _, err := io.Copy(w, f); err != nil {
		return fmt.Errorf("failed to write the database backup: %w", err)
	}

	return nil
}

// RewriteDatabaseFile applies rewrites to the closed database file at path and
// replaces it with a compacted copy. The file name selects the codec:
// portainer.edb is decrypted and encrypted again with this server's key,
// portainer.db is plain.
func (connection *DbConnection) RewriteDatabaseFile(path string, rewrites portainer.BackupRewrites) error {
	var gcm cipher.AEAD
	if filepath.Base(path) == EncryptedDatabaseFileName {
		if connection.EncryptionKey == nil {
			return ErrNoEncryptionKey
		}

		block, err := aes.NewCipher(connection.EncryptionKey)
		if err != nil {
			return fmt.Errorf("creating AES cipher for database encryption: %w", err)
		}

		if gcm, err = cipher.NewGCMWithRandomNonce(block); err != nil {
			return fmt.Errorf("creating GCM cipher for database encryption: %w", err)
		}
	}

	rewritten := path + ".rewritten"
	if err := removeIfExists(rewritten); err != nil {
		return fmt.Errorf("failed to remove an earlier rewritten database: %w", err)
	}

	if err := rewriteAndCompact(path, rewritten, gcm, rewrites); err != nil {
		return errors.Join(err, removeIfExists(rewritten))
	}

	if err := os.Rename(rewritten, path); err != nil {
		return fmt.Errorf("failed to replace the database file: %w", errors.Join(err, removeIfExists(rewritten)))
	}

	return nil
}

// removeBackupLeftovers removes the working folders of backups that did not
// finish, for example because the server stopped. They hold a full database
// copy.
func (connection *DbConnection) removeBackupLeftovers() {
	entries, err := os.ReadDir(connection.Path)
	if err != nil {
		return
	}

	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), backupDirPrefix) {
			if err := os.RemoveAll(filesystem.JoinPaths(connection.Path, entry.Name())); err != nil {
				log.Warn().Err(err).Str("folder", entry.Name()).Msg("failed to remove an unfinished database backup")
			}
		}
	}
}

func (connection *DbConnection) snapshotTo(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("failed to create the database snapshot: %w", err)
	}

	err = connection.View(func(tx *bolt.Tx) error {
		_, err := tx.WriteTo(f)

		return err
	})

	if err := errors.Join(err, f.Close()); err != nil {
		return fmt.Errorf("failed to write the database snapshot: %w", err)
	}

	return nil
}

// rewriteAndCompact applies rewrites to the database file src in one
// transaction, then compacts it into the new file dst. gcm is nil for a plain
// database.
func rewriteAndCompact(src, dst string, gcm cipher.AEAD, rewrites portainer.BackupRewrites) error {
	srcDB, err := bolt.Open(src, 0o600, &bolt.Options{Timeout: time.Second, FreelistType: bolt.FreelistMapType, NoFreelistSync: true, NoStatistics: true})
	if err != nil {
		return fmt.Errorf("failed to open the database copy: %w", err)
	}
	defer logs.CloseAndLogErr(srcDB)

	if err := srcDB.Update(func(tx *bolt.Tx) error {
		if err := checkKey(tx, gcm); err != nil {
			return err
		}

		for bucket, rewrite := range rewrites {
			if err := rewriteBucket(tx.Bucket([]byte(bucket)), gcm, rewrite); err != nil {
				return fmt.Errorf("failed to rewrite bucket %s: %w", bucket, err)
			}
		}

		return nil
	}); err != nil {
		return err
	}

	dstDB, err := bolt.Open(dst, 0o600, &bolt.Options{Timeout: time.Second, FreelistType: bolt.FreelistMapType, NoFreelistSync: true, NoStatistics: true, NoSync: true})
	if err != nil {
		return fmt.Errorf("failed to create the compacted database copy: %w", err)
	}

	if err := bolt.Compact(dstDB, srcDB, txMaxSize); err != nil {
		return fmt.Errorf("failed to compact the database copy: %w", errors.Join(err, dstDB.Close()))
	}

	if err := errors.Join(dstDB.Sync(), dstDB.Close()); err != nil {
		return fmt.Errorf("failed to write the compacted database copy: %w", err)
	}

	return nil
}

// checkKey decrypts the first stored value, so a copy encrypted with another
// key is refused even when no rewritten bucket holds a record.
func checkKey(tx *bolt.Tx, gcm cipher.AEAD) error {
	if gcm == nil {
		return nil
	}

	errFound := errors.New("found")
	err := tx.ForEach(func(_ []byte, bucket *bolt.Bucket) error {
		return bucket.ForEach(func(_, v []byte) error {
			if v == nil || string(v) == "false" {
				return nil
			}
			if _, err := decrypt(v, gcm); err != nil {
				if errors.Is(err, ErrDecryptionFailed) {
					return err
				}

				return fmt.Errorf("%w: %w", ErrDecryptionFailed, err)
			}

			return errFound
		})
	})
	if errors.Is(err, errFound) {
		return nil
	}

	return err
}

func rewriteBucket(bucket *bolt.Bucket, gcm cipher.AEAD, rewrite portainer.BackupRewrite) error {
	if bucket == nil {
		return nil
	}

	type change struct{ key, value []byte }
	var changes []change

	if err := bucket.ForEach(func(k, v []byte) error {
		if v == nil {
			// A nested bucket; the stores this applies to have none.
			return nil
		}

		plain := v
		if gcm != nil {
			var err error
			if plain, err = decrypt(v, gcm); err != nil {
				return err
			}
		}

		value, changed, err := rewrite(plain)
		if err != nil || !changed {
			return err
		}

		if gcm != nil {
			value = encrypt(value, gcm)
		}
		changes = append(changes, change{key: append([]byte(nil), k...), value: value})

		return nil
	}); err != nil {
		return err
	}

	for _, c := range changes {
		if err := bucket.Put(c.key, c.value); err != nil {
			return err
		}
	}

	return nil
}

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}

	return nil
}
