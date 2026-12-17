package sources

import (
	"errors"
	"fmt"
	"slices"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/dataservices/source"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
)

// gitSourceStore is the minimal intersection of CE and EE DataStoreTx that these functions need.
// Both EE and CE DataStoreTx satisfy it, even though they are incompatible as full interface types.
type gitSourceStore interface {
	Source() dataservices.SourceService
	IsErrObjectNotFound(err error) bool
}

// ValidateGitSourceAccess checks that the given Source exists and is a git Source, and returns it.
func ValidateGitSourceAccess(tx gitSourceStore, userContext source.UserContext, sourceID portainer.SourceID) (*portainer.Source, *httperror.HandlerError) {
	src, err := tx.Source().Read(userContext, sourceID)
	if err != nil {
		if tx.IsErrObjectNotFound(err) {
			return nil, httperror.NotFound("Source not found", err)
		}
		return nil, httperror.InternalServerError("Unable to read source", err)
	}

	if src.Type != portainer.SourceTypeGit {
		return nil, httperror.BadRequest(fmt.Sprintf("source %d is not a git source", sourceID), nil)
	}

	if src.Git == nil {
		return nil, httperror.BadRequest("Source has no git configuration", nil)
	}

	return src, nil
}

// ValidateSecretMappingsAccess checks that the user may read the Vault source of every secret
// mapping that is not already stored on the stack. A stored mapping (same source, path and key)
// is kept without a new check: the stack already receives its value, so a user who edits a stack
// an administrator set up does not lose its mappings.
//
// A missing source and a source the user may not read give the same answer, so the check does not
// tell which sources exist.
func ValidateSecretMappingsAccess(tx gitSourceStore, userContext source.UserContext, mappings, stored []portainer.StackSecretMapping) *httperror.HandlerError {
	for _, mapping := range mappings {
		if slices.ContainsFunc(stored, func(s portainer.StackSecretMapping) bool { return sameSecret(s, mapping) }) {
			continue
		}

		src, err := tx.Source().Read(userContext, mapping.SourceID)
		if err != nil {
			if tx.IsErrObjectNotFound(err) || errors.Is(err, source.ErrNotEnoughPermission) {
				msg := fmt.Sprintf("You cannot use secret source %d", mapping.SourceID)
				return httperror.Forbidden(msg, errors.New(msg))
			}

			return httperror.InternalServerError("Unable to read secret source", err)
		}

		if src.Type != portainer.SourceTypeVault || src.Vault == nil {
			msg := fmt.Sprintf("Secret source %d is not a Vault source", mapping.SourceID)
			return httperror.BadRequest(msg, errors.New(msg))
		}
	}

	return nil
}

// sameSecret reports whether two mappings read the same Vault value. The variable name does not
// matter: renaming a stored mapping exposes nothing new.
func sameSecret(a, b portainer.StackSecretMapping) bool {
	return a.SourceID == b.SourceID && a.Path == b.Path && a.Key == b.Key
}
