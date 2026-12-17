package sources

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/datastore"
	gittypes "github.com/portainer/portainer/api/git/types"

	"github.com/segmentio/encoding/json"
	"github.com/stretchr/testify/require"
)

func TestGitSourceUpdate_Success(t *testing.T) {
	t.Parallel()
	_, store := datastore.MustNewTestStore(t, false, true)

	var srcID portainer.SourceID
	require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		src := &portainer.Source{Name: "old-name", Type: portainer.SourceTypeGit, Git: &gittypes.GitSource{URL: "http://github.com/org/repo"}}
		err := tx.Source().Create(adminUserContext, src)
		require.NoError(t, err)
		srcID = src.ID

		return tx.User().Create(&portainer.User{ID: 1, Role: portainer.AdministratorRole})
	}))

	h := newTestHandler(t, store)

	body, err := json.Marshal(GitSourceUpdatePayload{
		URL:  new("https://github.com/org/new.git"),
		Name: new("new-name"),
	})
	require.NoError(t, err)

	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, buildUpdateReq(t, 1, int(srcID), body))

	require.Equal(t, http.StatusOK, rr.Code)

	var src portainer.Source
	err = json.NewDecoder(rr.Body).Decode(&src)
	require.NoError(t, err)
	require.Equal(t, "new-name", src.Name)
	require.NotNil(t, src.Git)
	require.Equal(t, "https://github.com/org/new", src.Git.URL)
}

func TestGitSourceUpdate_PreservesAuthWhenNotProvided(t *testing.T) {
	t.Parallel()
	_, store := datastore.MustNewTestStore(t, false, true)

	var srcID portainer.SourceID
	require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		src := &portainer.Source{
			Name: "auth-source",
			Type: portainer.SourceTypeGit,
			Git: &gittypes.GitSource{
				URL: "https://github.com/org/repo.git",
				Authentication: &gittypes.GitAuthentication{
					Username: "alice",
					Password: "secret",
				},
			},
		}
		err := tx.Source().Create(adminUserContext, src)
		require.NoError(t, err)
		srcID = src.ID

		return tx.User().Create(&portainer.User{ID: 1, Role: portainer.AdministratorRole})
	}))

	h := newTestHandler(t, store)

	body, err := json.Marshal(GitSourceUpdatePayload{
		URL:  new("https://github.com/org/repo.git"),
		Name: new("renamed"),
	})
	require.NoError(t, err)

	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, buildUpdateReq(t, 1, int(srcID), body))

	require.Equal(t, http.StatusOK, rr.Code)

	var stored *portainer.Source
	require.NoError(t, store.ViewTx(func(tx dataservices.DataStoreTx) error {
		var err error
		stored, err = tx.Source().Read(adminUserContext, srcID)
		return err
	}))
	require.NotNil(t, stored.Git)
	require.NotNil(t, stored.Git.Authentication)
	require.Equal(t, "alice", stored.Git.Authentication.Username)
	require.Equal(t, "secret", stored.Git.Authentication.Password)
}

func TestGitSourceUpdate_ClearsAuthWhenRequested(t *testing.T) {
	t.Parallel()
	_, store := datastore.MustNewTestStore(t, false, true)

	var srcID portainer.SourceID
	require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		src := &portainer.Source{
			Name: "auth-source",
			Type: portainer.SourceTypeGit,
			Git: &gittypes.GitSource{
				URL: "https://github.com/org/repo.git",
				Authentication: &gittypes.GitAuthentication{
					Username: "alice",
					Password: "secret",
				},
			},
		}
		err := tx.Source().Create(adminUserContext, src)
		require.NoError(t, err)
		srcID = src.ID

		return tx.User().Create(&portainer.User{ID: 1, Role: portainer.AdministratorRole})
	}))

	h := newTestHandler(t, store)

	body, err := json.Marshal(GitSourceUpdatePayload{
		URL:            new("https://github.com/org/repo.git"),
		Authentication: &GitAuthenticationUpdatePayload{},
	})
	require.NoError(t, err)

	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, buildUpdateReq(t, 1, int(srcID), body))

	require.Equal(t, http.StatusOK, rr.Code)

	var stored *portainer.Source
	require.NoError(t, store.ViewTx(func(tx dataservices.DataStoreTx) error {
		var err error
		stored, err = tx.Source().Read(adminUserContext, srcID)
		return err
	}))
	require.NotNil(t, stored.Git)
	require.Nil(t, stored.Git.Authentication)
}

func TestGitSourceUpdate_ReplacesAuthWhenProvided(t *testing.T) {
	t.Parallel()
	_, store := datastore.MustNewTestStore(t, false, true)

	var srcID portainer.SourceID
	require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		src := &portainer.Source{
			Name: "auth-source",
			Type: portainer.SourceTypeGit,
			Git: &gittypes.GitSource{
				URL: "https://github.com/org/repo.git",
				Authentication: &gittypes.GitAuthentication{
					Username: "alice",
					Password: "secret",
				},
			},
		}
		err := tx.Source().Create(adminUserContext, src)
		require.NoError(t, err)
		srcID = src.ID

		return tx.User().Create(&portainer.User{ID: 1, Role: portainer.AdministratorRole})
	}))

	h := newTestHandler(t, store)

	body, err := json.Marshal(GitSourceUpdatePayload{
		URL: new("https://github.com/org/repo.git"),
		Authentication: &GitAuthenticationUpdatePayload{
			Username: new("bob"),
			Password: new("new-secret"),
		},
	})
	require.NoError(t, err)

	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, buildUpdateReq(t, 1, int(srcID), body))

	require.Equal(t, http.StatusOK, rr.Code)

	var stored *portainer.Source
	require.NoError(t, store.ViewTx(func(tx dataservices.DataStoreTx) error {
		var err error
		stored, err = tx.Source().Read(adminUserContext, srcID)
		return err
	}))
	require.NotNil(t, stored.Git)
	require.NotNil(t, stored.Git.Authentication)
	require.Equal(t, "bob", stored.Git.Authentication.Username)
	require.Equal(t, "new-secret", stored.Git.Authentication.Password)
}

func TestGitSourceUpdate_NotFound(t *testing.T) {
	t.Parallel()
	_, store := datastore.MustNewTestStore(t, false, true)

	require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		return tx.User().Create(&portainer.User{ID: 1, Role: portainer.AdministratorRole})
	}))

	h := newTestHandler(t, store)

	body, err := json.Marshal(GitSourceUpdatePayload{URL: new("https://github.com/org/repo.git")})
	require.NoError(t, err)

	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, buildUpdateReq(t, 1, 99, body))

	require.Equal(t, http.StatusNotFound, rr.Code)
}

func TestGitSourceUpdate_ConflictOnDuplicateURL(t *testing.T) {
	t.Parallel()
	_, store := datastore.MustNewTestStore(t, false, true)

	var srcID portainer.SourceID
	require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		existing := &portainer.Source{
			Name: "existing",
			Type: portainer.SourceTypeGit,
			Git: &gittypes.GitSource{
				URL: "https://github.com/org/existing.git",
			},
		}
		err := tx.Source().Create(adminUserContext, existing)
		require.NoError(t, err)

		src := &portainer.Source{Name: "other", Type: portainer.SourceTypeGit, Git: &gittypes.GitSource{URL: "http://github.com/org/repo"}}
		err = tx.Source().Create(adminUserContext, src)
		require.NoError(t, err)
		srcID = src.ID

		return tx.User().Create(&portainer.User{ID: 1, Role: portainer.AdministratorRole})
	}))

	h := newTestHandler(t, store)

	body, err := json.Marshal(GitSourceUpdatePayload{
		URL: new("https://github.com/org/existing.git"),
	})
	require.NoError(t, err)

	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, buildUpdateReq(t, 1, int(srcID), body))

	require.Equal(t, http.StatusConflict, rr.Code)
}

func TestGitSourceUpdate_MalformedJSON(t *testing.T) {
	t.Parallel()
	_, store := datastore.MustNewTestStore(t, false, true)

	var srcID portainer.SourceID
	require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		src := &portainer.Source{Name: "src", Type: portainer.SourceTypeGit, Git: &gittypes.GitSource{URL: "http://github.com/org/repo"}}
		err := tx.Source().Create(adminUserContext, src)
		require.NoError(t, err)
		srcID = src.ID

		return tx.User().Create(&portainer.User{ID: 1, Role: portainer.AdministratorRole})
	}))

	h := newTestHandler(t, store)

	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, buildUpdateReq(t, 1, int(srcID), []byte("not-valid-json{")))

	require.Equal(t, http.StatusBadRequest, rr.Code)
}

func TestGitSourceUpdate_ConflictWhenAuthChangesMatchAnotherSource(t *testing.T) {
	t.Parallel()
	_, store := datastore.MustNewTestStore(t, false, true)

	var srcID portainer.SourceID
	require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		existing := &portainer.Source{
			Name: "existing",
			Type: portainer.SourceTypeGit,
			Git: &gittypes.GitSource{
				URL: "https://github.com/org/repo.git",
				Authentication: &gittypes.GitAuthentication{
					Username: "alice",
					Password: "secret",
				},
			},
		}
		if err := tx.Source().Create(adminUserContext, existing); err != nil {
			return err
		}

		other := &portainer.Source{
			Name: "other",
			Type: portainer.SourceTypeGit,
			Git:  &gittypes.GitSource{URL: "https://github.com/org/repo.git"},
		}
		if err := tx.Source().Create(adminUserContext, other); err != nil {
			return err
		}
		srcID = other.ID

		return tx.User().Create(&portainer.User{ID: 1, Role: portainer.AdministratorRole})
	}))

	h := newTestHandler(t, store)

	alice := "alice"
	secret := "secret"
	body, err := json.Marshal(GitSourceUpdatePayload{
		Authentication: &GitAuthenticationUpdatePayload{
			Username: &alice,
			Password: &secret,
		},
	})
	require.NoError(t, err)

	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, buildUpdateReq(t, 1, int(srcID), body))
	require.Equal(t, http.StatusConflict, rr.Code)
}

func TestApplyBaseGitSourceChanges_NilSource(t *testing.T) {
	t.Parallel()

	err := ApplyBaseGitSourceChanges(nil, GitSourceUpdatePayload{})
	require.ErrorIs(t, err, ErrNotGitSource)
}

func TestGitSourceUpdate_NonNumericID(t *testing.T) {
	t.Parallel()
	_, store := datastore.MustNewTestStore(t, false, true)

	require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
		return tx.User().Create(&portainer.User{ID: 1, Role: portainer.AdministratorRole})
	}))

	h := newTestHandler(t, store)

	body, err := json.Marshal(GitSourceUpdatePayload{URL: new("https://github.com/org/repo.git")})
	require.NoError(t, err)

	req := buildUpdateReqWithRawID(t, 1, "not-a-number", body)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)

	require.Equal(t, http.StatusBadRequest, rr.Code)
}

func TestGitSourceUpdateValidatesIntervalBeforeSaving(t *testing.T) {
	for _, interval := range []string{"not-a-duration", "-1m", "0s", "1s", "59s", "1m", ""} {
		t.Run(interval, func(t *testing.T) {
			_, store := datastore.MustNewTestStore(t, false, true)
			src := &portainer.Source{Name: "original", Type: portainer.SourceTypeGit, Interval: "5m", Git: &gittypes.GitSource{URL: "https://github.com/org/repo"}}
			require.NoError(t, store.Source().Create(adminUserContext, src))
			require.NoError(t, store.User().Create(&portainer.User{ID: 1, Role: portainer.AdministratorRole}))
			body, err := json.Marshal(GitSourceUpdatePayload{Interval: &interval, Name: new("changed")})
			require.NoError(t, err)
			rr := httptest.NewRecorder()
			newTestHandler(t, store).ServeHTTP(rr, buildUpdateReq(t, 1, int(src.ID), body))
			stored, err := store.Source().Read(adminUserContext, src.ID)
			require.NoError(t, err)
			if interval == "1m" || interval == "" {
				require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
				require.Equal(t, interval, stored.Interval)
			} else {
				require.Equal(t, http.StatusBadRequest, rr.Code, rr.Body.String())
				require.Equal(t, "5m", stored.Interval)
				require.Equal(t, "original", stored.Name)
			}
		})
	}
}

// A source owner who is not an administrator may not repoint the repository of a stack that maps
// a Vault source they may not read: the new repository would receive the mapped values
func TestGitSourceUpdate_URLChangeNeedsSecretSourceAccess(t *testing.T) {
	t.Parallel()

	for _, mapped := range []bool{true, false} {
		t.Run(fmt.Sprintf("stack maps an unreadable Vault source: %v", mapped), func(t *testing.T) {
			t.Parallel()
			_, store := datastore.MustNewTestStore(t, false, true)

			const ownerID = portainer.UserID(2)
			var gitID portainer.SourceID
			require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
				require.NoError(t, tx.User().Create(&portainer.User{ID: ownerID, Role: portainer.StandardUserRole}))

				vault := &portainer.Source{Name: "vault", Type: portainer.SourceTypeVault, AdministratorsOnly: true,
					Vault: &portainer.VaultConfig{Address: "https://vault.example.test", KVVersion: 2}}
				require.NoError(t, tx.Source().Create(adminUserContext, vault))

				git := &portainer.Source{Name: "repo", Type: portainer.SourceTypeGit, OwnerID: ownerID, UserAccesses: []portainer.UserID{ownerID},
					Git: &gittypes.GitSource{URL: "https://example.test/org/repo.git"}}
				require.NoError(t, tx.Source().Create(adminUserContext, git))
				gitID = git.ID

				stack := &portainer.Stack{ID: 1, Name: "app", Type: portainer.DockerComposeStack}
				require.NoError(t, tx.Workflow().Create(&portainer.Workflow{Artifacts: []portainer.Artifact{{
					StackID: stack.ID, Files: []portainer.ArtifactFile{{SourceID: git.ID}},
				}}}))
				stack.WorkflowID = 1
				if mapped {
					stack.SecretMappings = []portainer.StackSecretMapping{{Name: "TOKEN", SourceID: vault.ID, Path: "kv/app", Key: "token"}}
				}

				return tx.Stack().Create(stack)
			}))

			body, err := json.Marshal(GitSourceUpdatePayload{URL: new("https://example.test/other/repo.git")})
			require.NoError(t, err)

			req := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/gitops/sources/%d", gitID), bytes.NewReader(body))
			req = withRoleSecurityContext(req, ownerID, portainer.StandardUserRole)

			rr := httptest.NewRecorder()
			newTestHandler(t, store).ServeHTTP(rr, req)

			src, err := store.Source().Read(adminUserContext, gitID)
			require.NoError(t, err)

			if mapped {
				require.Equal(t, http.StatusForbidden, rr.Code, rr.Body.String())
				require.Equal(t, "https://example.test/org/repo", src.Git.URL)
				return
			}

			require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
			require.Equal(t, "https://example.test/other/repo", src.Git.URL)
		})
	}
}
