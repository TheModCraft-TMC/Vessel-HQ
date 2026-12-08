package git

import (
	"context"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/filesystem"
	gittypes "github.com/portainer/portainer/api/git/types"

	"github.com/pkg/errors"
	"github.com/rs/zerolog/log"
)

var (
	ErrInvalidGitCredential = errors.New("Invalid git credential")
)

type CloneOptions struct {
	ProjectPath   string
	URL           string
	ReferenceName string
	Username      string
	Password      string
	// TLSSkipVerify skips SSL verification when cloning the Git repository
	TLSSkipVerify bool `example:"false"`
}

func CloneWithBackup(ctx context.Context, gitService portainer.GitService, fileService portainer.FileService, options CloneOptions) (clean func(), err error) {
	_, clean, err = cloneWithBackup(fileService, options, func() (string, error) {
		return "", gitService.CloneRepository(
			ctx,
			options.ProjectPath,
			options.URL,
			options.ReferenceName,
			options.Username,
			options.Password,
			options.TLSSkipVerify,
		)
	})

	return clean, err
}

// CloneWithBackupAndCommit is CloneWithBackup that also returns the commit it checked out
func CloneWithBackupAndCommit(ctx context.Context, gitService portainer.GitService, fileService portainer.FileService, options CloneOptions) (commit string, clean func(), err error) {
	return cloneWithBackup(fileService, options, func() (string, error) {
		commit, err := gitService.CloneRepositoryWithCommit(
			ctx,
			options.ProjectPath,
			options.URL,
			options.ReferenceName,
			options.Username,
			options.Password,
			options.TLSSkipVerify,
		)
		if err == nil && commit == "" {
			// Fail here so the backup is restored: the checkout's commit must be known
			err = errors.New("unable to determine the cloned commit")
		}

		return commit, err
	})
}

// RestoreBackup puts back the checkout CloneWithBackup or CloneWithBackupAndCommit
// moved aside, replacing a clone that must not be used after all. Call it before
// their clean function.
func RestoreBackup(projectPath string) error {
	return filesystem.MoveDirectory(projectPath+"-old", projectPath, true)
}

func cloneWithBackup(fileService portainer.FileService, options CloneOptions, clone func() (string, error)) (string, func(), error) {
	backupProjectPath := options.ProjectPath + "-old"
	cleanUp := false
	cleanFn := func() {
		if !cleanUp {
			return
		}

		if err := fileService.RemoveDirectory(backupProjectPath); err != nil {
			log.Warn().Err(err).Msg("unable to remove git repository directory")
		}
	}

	if err := filesystem.MoveDirectory(options.ProjectPath, backupProjectPath, true); err != nil {
		return "", cleanFn, errors.WithMessage(err, "Unable to move git repository directory")
	}

	cleanUp = true

	commit, err := clone()
	if err != nil {
		cleanUp = false
		// Replace whatever the failed clone wrote with the previous checkout
		if err := filesystem.MoveDirectory(backupProjectPath, options.ProjectPath, true); err != nil {
			log.Warn().Err(err).Msg("failed restoring backup folder")
		}

		if errors.Is(err, gittypes.ErrAuthenticationFailure) {
			return "", cleanFn, errors.WithMessage(err, ErrInvalidGitCredential.Error())
		}

		return "", cleanFn, errors.WithMessage(err, "Unable to clone git repository")
	}

	return commit, cleanFn, nil
}
