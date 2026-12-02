package update

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pkg/errors"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/filesystem"
	"github.com/portainer/portainer/api/git"
	gittypes "github.com/portainer/portainer/api/git/types"
	"github.com/rs/zerolog/log"
)

// UpdateGitObject updates a git object based on its config
func UpdateGitObject(ctx context.Context, gitService portainer.GitService, objId string, gitConfig *gittypes.RepoConfig, enableVersionFolder bool, projectPath string) (bool, string, error) {
	if gitConfig == nil {
		return false, "", nil
	}

	log.Debug().
		Str("url", gitConfig.URL).
		Str("ref", gitConfig.ReferenceName).
		Str("object", objId).
		Msg("the object has a git config, try to poll from git repository")

	username, password := git.GetCredentials(gitConfig.Authentication)

	tmpClones := TmpClonesFromContext(ctx)
	repoRequest := RepoRequest{
		URL:            gitConfig.URL,
		ReferenceName:  gitConfig.ReferenceName,
		Authentication: gitConfig.Authentication,
		TLSSkipVerify:  gitConfig.TLSSkipVerify,
	}

	newHash, err := tmpClones.CommitID(repoRequest, func() (string, error) {
		fetchCtx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()

		hash, err := gitService.LatestCommitID(
			fetchCtx,
			gitConfig.URL,
			gitConfig.ReferenceName,
			username,
			password,
			gitConfig.TLSSkipVerify,
		)
		if err != nil && fetchCtx.Err() == context.DeadlineExceeded {
			log.Error().Str("object", objId).Msg("git fetch timed out after 1 minute")
		}

		return hash, err
	})
	if err != nil {
		return false, "", errors.WithMessagef(err, "failed to fetch latest commit id of %v", objId)
	}

	hashChanged := !strings.EqualFold(newHash, gitConfig.ConfigHash)

	if !hashChanged {
		log.Debug().
			Str("hash", newHash).
			Str("url", gitConfig.URL).
			Str("ref", gitConfig.ReferenceName).
			Str("object", objId).
			Msg("git repo is up to date")

		return false, newHash, nil
	}

	toDir := projectPath
	if enableVersionFolder {
		toDir = filesystem.JoinPaths(projectPath, newHash)
	}

	cloneParams := cloneRepositoryParameters{
		url:           gitConfig.URL,
		ref:           gitConfig.ReferenceName,
		tlsSkipVerify: gitConfig.TLSSkipVerify,
	}
	if gitConfig.Authentication != nil {
		cloneParams.auth = &gitAuth{
			username: username,
			password: password,
		}
	}

	clonedHash, err := tmpClones.Clone(repoRequest, newHash, filepath.Dir(projectPath), toDir, func(dst string) (string, error) {
		cloneParams.toDir = dst

		return cloneGitRepository(ctx, gitService, &cloneParams)
	})
	if err == nil && clonedHash == "" {
		err = errors.New("unable to determine the cloned commit")
	}
	if err == nil && enableVersionFolder && !strings.EqualFold(clonedHash, newHash) {
		err = errors.Errorf("the reference moved from %s to %s while cloning", newHash, clonedHash)
	}
	if err != nil {
		if enableVersionFolder {
			if removeErr := os.RemoveAll(toDir); removeErr != nil {
				log.Warn().Err(removeErr).Str("dir", toDir).Msg("failed to remove partial clone directory")
			}
		}
		return false, "", errors.WithMessagef(err, "failed to do a fresh clone of %v", objId)
	}

	if !strings.EqualFold(clonedHash, newHash) {
		log.Debug().
			Str("expected_hash", newHash).
			Str("cloned_hash", clonedHash).
			Str("object", objId).
			Msg("the reference moved after the commit lookup, recording the cloned commit")

		newHash = clonedHash
	}

	log.Debug().
		Str("hash", newHash).
		Str("url", gitConfig.URL).
		Str("ref", gitConfig.ReferenceName).
		Str("object", objId).
		Msg("git repo cloned updated")

	return true, newHash, nil
}

type cloneRepositoryParameters struct {
	url   string
	ref   string
	toDir string
	auth  *gitAuth
	// tlsSkipVerify skips SSL verification when cloning the Git repository
	tlsSkipVerify bool `example:"false"`
}

type gitAuth struct {
	username string
	password string
}

// cloneGitRepository clones the repository and returns the commit it checked out
func cloneGitRepository(ctx context.Context, gitService portainer.GitService, cloneParams *cloneRepositoryParameters) (string, error) {
	username, password := "", ""
	if cloneParams.auth != nil {
		username = cloneParams.auth.username
		password = cloneParams.auth.password
	}

	return gitService.CloneRepositoryWithCommit(
		ctx,
		cloneParams.toDir,
		cloneParams.url,
		cloneParams.ref,
		username,
		password,
		cloneParams.tlsSkipVerify,
	)
}
