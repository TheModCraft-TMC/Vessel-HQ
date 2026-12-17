package backup

import (
	"fmt"
	"os"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/archive"
	"github.com/portainer/portainer/api/crypto"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/filesystem"
	"github.com/portainer/portainer/api/http/offlinegate"
	"github.com/portainer/portainer/api/logs"
	"github.com/portainer/portainer/api/stacks/stackutils"
	"github.com/portainer/portainer/pkg/fips"

	"github.com/pkg/errors"
	"github.com/rs/zerolog/log"
)

const rwxr__r__ os.FileMode = 0o744

var filesToBackup = []string{
	"certs",
	"chisel",
	"compose",
	"config.json",
	"custom_templates",
	"edge_jobs",
	"edge_stacks",
	"extensions",
	"portainer.key",
	"portainer.pub",
	"tls",
}

// Creates a tar.gz system archive and encrypts it if password is not empty. Returns a path to the archive file.
func CreateBackupArchive(password string, gate *offlinegate.OfflineGate, datastore dataservices.DataStore, filestorePath string) (string, error) {
	// Checked before anything is copied so the offline gate is not taken for a
	// backup that cannot be produced.
	if err := RequireEncryptionInFIPSMode(password, fips.FIPSMode()); err != nil {
		return "", err
	}

	backupDirPath, err := backupDatabaseAndFilesystem(gate, datastore, filestorePath)
	if err != nil {
		return "", err
	}

	archivePath, err := archive.TarGzDir(backupDirPath)
	if err != nil {
		removeIncompleteBackup(backupDirPath)
		return "", errors.Wrap(err, "Failed to make an archive")
	}

	if password != "" {
		archivePath, err = encrypt(archivePath, password)
		if err != nil {
			removeIncompleteBackup(backupDirPath)
			return "", errors.Wrap(err, "Failed to encrypt backup with the password")
		}
	}

	return archivePath, nil
}

// removeIncompleteBackup removes the folder of a failed backup, so no unencrypted copy of the
// database or the stack files stays behind. The archive is written inside that folder.
func removeIncompleteBackup(backupDirPath string) {
	if err := os.RemoveAll(backupDirPath); err != nil {
		log.Warn().Err(err).Msg("unable to remove the incomplete backup folder")
	}
}

func backupDatabaseAndFilesystem(gate *offlinegate.OfflineGate, datastore dataservices.DataStore, filestorePath string) (_ string, err error) {
	unlock := gate.Lock()
	defer unlock()

	backupsPath := filesystem.JoinPaths(filestorePath, "backup")
	if err := os.MkdirAll(backupsPath, rwxr__r__); err != nil {
		return "", errors.Wrap(err, "Failed to create backup dir")
	}

	// Each backup gets its own folder, so removing a failed one never touches another backup
	backupDirPath, err := os.MkdirTemp(backupsPath, time.Now().Format("2006-01-02_15-04-05")+"_")
	if err != nil {
		return "", errors.Wrap(err, "Failed to create backup dir")
	}

	// A failed backup leaves no copy of the database or the stack files behind
	defer func() {
		if err != nil {
			removeIncompleteBackup(backupDirPath)
		}
	}()

	// new export
	exportFilename := filesystem.JoinPaths(backupDirPath, fmt.Sprintf("export-%d.json", time.Now().Unix()))

	if err := datastore.Export(exportFilename); err != nil {
		log.Error().Err(err).Str("filename", exportFilename).Msg("failed to export")
	} else {
		log.Debug().Str("filename", exportFilename).Msg("file exported")
	}

	if err := backupDb(backupDirPath, datastore); err != nil {
		return "", errors.Wrap(err, "Failed to backup database")
	}

	for _, filename := range filesToBackup {
		if err := filesystem.CopyPath(filesystem.JoinPaths(filestorePath, filename), backupDirPath); err != nil {
			return "", errors.Wrap(err, "Failed to create backup file")
		}
	}

	// A stack.env Vessel wrote holds resolved values, Vault secrets included: a deployment
	// running now may have one, and older versions left them behind
	var stacks []portainer.Stack
	if err := datastore.ViewTx(func(tx dataservices.DataStoreTx) error {
		var err error
		stacks, err = tx.Stack().ReadAll()
		return err
	}); err != nil {
		return "", errors.Wrap(err, "Failed to read stacks")
	}

	if err := stackutils.RemoveGeneratedEnvFiles(stacks, backupDirPath, true); err != nil {
		return "", errors.Wrap(err, "Failed to leave stack env files out of the backup")
	}

	return backupDirPath, nil
}

func backupDb(backupDirPath string, datastore dataservices.DataStore) error {
	dbFileName := datastore.Connection().GetDatabaseFileName()

	f, err := os.Create(filesystem.JoinPaths(backupDirPath, dbFileName))
	if err != nil {
		return fmt.Errorf("failed to create database backup file: %w", err)
	}
	defer logs.CloseAndLogErr(f)

	return filesystem.RunWithTimeout(dbFileName, filesystem.BackupTimeout, func() error {
		return datastore.BackupTo(f)
	})
}

func encrypt(path string, passphrase string) (string, error) {
	in, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer logs.CloseAndLogErr(in)

	outFileName := path + ".encrypted"
	out, err := os.Create(outFileName)
	if err != nil {
		return "", err
	}

	return outFileName, crypto.AesEncrypt(in, out, []byte(passphrase))
}
