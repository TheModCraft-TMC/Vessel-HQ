package sources

import (
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/dataservices/source"
	gittypes "github.com/portainer/portainer/api/git/types"
	gitopssources "github.com/portainer/portainer/api/gitops/sources"
	"github.com/portainer/portainer/api/http/security"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
	"github.com/portainer/portainer/pkg/libhttp/request"
	"github.com/portainer/portainer/pkg/libhttp/response"
	"github.com/portainer/portainer/pkg/validate"
	"github.com/segmentio/encoding/json"

	"github.com/rs/zerolog/log"
)

var (
	ErrNotGitSource          = errors.New("source is not a Git source")
	ErrUnsupportedSourceType = errors.New("unsupported source type")
	ErrInvalidSourceUpdate   = errors.New("invalid source update")
	// ErrSecretSourceAccess refuses a repository change for a stack whose Vault sources the user may not read
	ErrSecretSourceAccess = errors.New("a stack that uses this source maps Vault secrets you may not read")
)

// GitSourceUpdatePayload holds the parameters for updating a git-backed source
type GitSourceUpdatePayload struct {
	Name           *string                         `json:"name"`
	URL            *string                         `json:"url"`
	TLSSkipVerify  *bool                           `json:"tlsSkipVerify"`
	Authentication *GitAuthenticationUpdatePayload `json:"authentication"`
	Interval       *string                         `json:"interval"`
}

type GitAuthenticationUpdatePayload struct {
	Username *string `json:"username"`
	Password *string `json:"password"`
}

// Validate implements the portainer.Validatable interface
func (payload *GitSourceUpdatePayload) Validate(_ *http.Request) error {
	if payload.URL != nil && !validate.IsURL(*payload.URL) {
		return errors.New("invalid repository URL. Must correspond to a valid URL format")
	}

	if payload.Interval != nil {
		return validateInterval(*payload.Interval)
	}

	return nil
}

// @id GitOpsSourcesUpdateGit
// @summary Update a Git or Vault source
// @description Updates an existing Git or Vault source. The stored source type selects the applicable payload fields.
// @description **Access policy**: authenticated
// @tags gitops
// @security ApiKeyAuth
// @security jwt
// @accept json
// @produce json
// @param id path int true "Source identifier"
// @param body body SourceUpdatePayload true "Git source details"
// @success 200 {object} portainer.Source
// @failure 400 "Invalid request payload"
// @failure 403 "Access denied"
// @failure 404 "Source not found"
// @failure 409 "A source with this URL and credentials already exists"
// @failure 500 "Server error"
// @router /gitops/sources/{id} [put]
func (h *Handler) gitSourceUpdate(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	id, err := request.RetrieveNumericRouteVariableValue(r, "id")
	if err != nil {
		return httperror.BadRequest("Invalid source identifier route variable", err)
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		return httperror.BadRequest("Invalid request payload", err)
	}

	securityContext, err := security.RetrieveRestrictedRequestContext(r)
	if err != nil {
		return httperror.InternalServerError("Unable to retrieve info from request context", err)
	}

	sourceID := portainer.SourceID(id)
	userContext := source.NewUserContext(securityContext.User, securityContext.UserMemberships)

	var src *portainer.Source

	if err := h.dataStore.UpdateTx(func(tx dataservices.DataStoreTx) error {
		var err error

		if src, err = tx.Source().Read(userContext, sourceID); err != nil {
			return err
		}

		switch src.Type {
		case portainer.SourceTypeGit:
			var payload GitSourceUpdatePayload
			if err := json.Unmarshal(body, &payload); err != nil {
				return err
			}
			if err := payload.Validate(r); err != nil {
				return errors.Join(ErrInvalidSourceUpdate, err)
			}

			previousURL := ""
			if src.Git != nil {
				previousURL = src.Git.URL
			}
			if err := ApplyGitSourceChanges(src, payload); err != nil {
				return err
			}

			if src.Git.URL != previousURL {
				if err := checkStacksSecretAccess(tx, userContext, src.ID); err != nil {
					return err
				}
			}
		case portainer.SourceTypeVault:
			var payload VaultSourceUpdatePayload
			if err := json.Unmarshal(body, &payload); err != nil {
				return err
			}

			if err := ApplyVaultSourceChanges(src, payload); err != nil {
				return err
			}
		default:
			return ErrUnsupportedSourceType
		}

		src.Status = portainer.SourceStatusUnknown
		src.StatusError = ""

		return tx.Source().Update(userContext, src.ID, src)
	}); h.dataStore.IsErrObjectNotFound(err) {
		return httperror.NotFound("Unable to find a source with the specified identifier", err)
	} else if isJSONDecodeError(err) {
		return httperror.BadRequest("Invalid request payload", err)
	} else if errors.Is(err, ErrInvalidSourceUpdate) {
		return httperror.BadRequest("Invalid source update", err)
	} else if errors.Is(err, ErrNotGitSource) {
		return httperror.BadRequest("Source is not a Git source", err)
	} else if errors.Is(err, ErrNotVaultSource) {
		return httperror.BadRequest("Source is not a Vault source", err)
	} else if errors.Is(err, ErrUnsupportedSourceType) {
		return httperror.BadRequest("Unsupported source type", err)
	} else if errors.Is(err, ErrSecretSourceAccess) {
		return httperror.Forbidden("A stack that uses this source maps Vault secrets you may not read", err)
	} else if errors.Is(err, source.ErrNotEnoughPermission) {
		return httperror.Forbidden("Not enough permissions to update source", err)
	} else if errors.Is(err, source.ErrDuplicateSource) {
		return httperror.Conflict("A source with this URL and credentials already exists", err)
	} else if err != nil {
		return httperror.InternalServerError("Unable to update source", err)
	}

	if src, err = h.testAndSaveSourceConnection(r.Context(), userContext, src); err != nil {
		return httperror.InternalServerError("Unable to persist source status", err)
	}

	if err := h.sourceScheduler.Reconcile(src.ID); err != nil {
		log.Warn().Err(err).Int("source_id", int(src.ID)).Msg("source scheduler reconcile failed after source update")
	}

	src.Git = gittypes.SanitizeGitSource(src.Git)
	redactVaultSource(src)

	return response.JSON(w, src)
}

// checkStacksSecretAccess refuses a repository change unless the user may read the Vault sources
// of every stack the source deploys: the new repository decides what those stacks run.
func checkStacksSecretAccess(tx dataservices.DataStoreTx, userContext source.UserContext, sourceID portainer.SourceID) error {
	if userContext.IsAdmin() {
		return nil
	}

	workflows, err := tx.Workflow().ReadAll(func(wf portainer.Workflow) bool {
		return slices.ContainsFunc(wf.Artifacts, func(artifact portainer.Artifact) bool {
			return slices.ContainsFunc(artifact.Files, func(f portainer.ArtifactFile) bool { return f.SourceID == sourceID })
		})
	})
	if err != nil {
		return err
	}

	for _, wf := range workflows {
		for _, artifact := range wf.Artifacts {
			if artifact.StackID == 0 || !slices.ContainsFunc(artifact.Files, func(f portainer.ArtifactFile) bool { return f.SourceID == sourceID }) {
				continue
			}

			stack, err := tx.Stack().Read(artifact.StackID)
			if tx.IsErrObjectNotFound(err) {
				continue
			} else if err != nil {
				return err
			}

			if httpErr := gitopssources.ValidateSecretMappingsAccess(tx, userContext, stack.SecretMappings); httpErr != nil {
				return ErrSecretSourceAccess
			}
		}
	}

	return nil
}

func isJSONDecodeError(err error) bool {
	if _, ok := errors.AsType[*json.SyntaxError](err); ok {
		return true
	}

	_, ok := errors.AsType[*json.UnmarshalTypeError](err)
	return ok
}

// ApplyGitSourceChanges applies the payload changes to the source in place. A stored password is
// kept only when the URL is unchanged and TLS verification is not newly disabled; otherwise the
// payload must provide a password or clear the authentication.
func ApplyGitSourceChanges(src *portainer.Source, payload GitSourceUpdatePayload) error {
	var previous gittypes.GitSource
	if src != nil && src.Git != nil {
		previous = *src.Git
	}

	if err := ApplyBaseGitSourceChanges(src, payload); err != nil {
		return err
	}

	if payload.Authentication != nil {
		if *payload.Authentication == (GitAuthenticationUpdatePayload{}) {
			src.Git.Authentication = nil
			return nil
		}

		src.Git.Authentication = ApplyAuthChanges(src.Git.Authentication, *payload.Authentication)
	}

	passwordProvided := payload.Authentication != nil && payload.Authentication.Password != nil
	keepsStoredPassword := !passwordProvided && src.Git.Authentication != nil && src.Git.Authentication.Password != ""

	if keepsStoredPassword && !gittypes.CredentialsReusable(previous.URL, previous.TLSSkipVerify, src.Git.URL, src.Git.TLSSkipVerify) {
		return errors.Join(ErrInvalidSourceUpdate, gittypes.ErrPasswordRequired)
	}

	return nil
}

// ApplyBaseGitSourceChanges applies the non-authentication field changes (name,
// URL, reference, TLS) to the source in place, ensuring src.Git is set
func ApplyBaseGitSourceChanges(src *portainer.Source, payload GitSourceUpdatePayload) error {
	if src == nil {
		return ErrNotGitSource
	}

	if src.Type != portainer.SourceTypeGit {
		return ErrNotGitSource
	}

	if payload.Name != nil && strings.TrimSpace(*payload.Name) != "" {
		src.Name = *payload.Name
	}

	if src.Git == nil {
		src.Git = &gittypes.GitSource{}
	}

	if payload.URL != nil && !gittypes.SameRepository(src.Git.URL, *payload.URL) {
		src.Git.URL = *payload.URL
	}

	if payload.TLSSkipVerify != nil {
		src.Git.TLSSkipVerify = *payload.TLSSkipVerify
	}

	if payload.Interval != nil {
		src.Interval = *payload.Interval
	}

	return nil
}

// ApplyAuthChanges returns a copy of the existing authentication (or a fresh
// one) with the basic credential changes applied.
func ApplyAuthChanges(existing *gittypes.GitAuthentication, payload GitAuthenticationUpdatePayload) *gittypes.GitAuthentication {
	auth := &gittypes.GitAuthentication{}
	if existing != nil {
		copied := *existing
		auth = &copied
	}

	if payload.Username != nil {
		auth.Username = *payload.Username
	}

	if payload.Password != nil {
		auth.Password = *payload.Password
	}

	return auth
}
