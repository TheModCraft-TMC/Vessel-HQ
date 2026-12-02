package sources

import (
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

// Updating a source's URL or disabling TLS verification must not keep the stored password, so it is
// never sent to the new URL by the connection check that follows the update.
func TestGitSourceUpdate_StoredPasswordReuse(t *testing.T) {
	t.Parallel()

	const storedURL = "https://github.com/org/repo"

	tests := []struct {
		name         string
		storedTLS    bool
		payload      GitSourceUpdatePayload
		wantStatus   int
		wantURL      string
		wantPassword string
	}{
		{
			name:       "changed URL requires a new password",
			payload:    GitSourceUpdatePayload{URL: new("https://attacker.example.com/repo.git")},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "changed URL with a partial authentication requires a new password",
			payload:    GitSourceUpdatePayload{URL: new("https://attacker.example.com/repo.git"), Authentication: &GitAuthenticationUpdatePayload{Username: new("alice")}},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "disabled TLS verification requires a new password",
			payload:    GitSourceUpdatePayload{TLSSkipVerify: new(true)},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:         "enabled TLS verification keeps the stored password",
			storedTLS:    true,
			payload:      GitSourceUpdatePayload{TLSSkipVerify: new(false)},
			wantStatus:   http.StatusOK,
			wantURL:      storedURL,
			wantPassword: "secret",
		},
		{
			name:         "variant of the stored URL keeps the stored URL and password",
			payload:      GitSourceUpdatePayload{URL: new(storedURL + ".git/")},
			wantStatus:   http.StatusOK,
			wantURL:      storedURL,
			wantPassword: "secret",
		},
		{
			name:         "changed URL with a new password uses it",
			payload:      GitSourceUpdatePayload{URL: new("https://github.com/org/other.git"), Authentication: &GitAuthenticationUpdatePayload{Password: new("new-secret")}},
			wantStatus:   http.StatusOK,
			wantURL:      "https://github.com/org/other",
			wantPassword: "new-secret",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, store := datastore.MustNewTestStore(t, false, true)

			var srcID portainer.SourceID
			require.NoError(t, store.UpdateTx(func(tx dataservices.DataStoreTx) error {
				src := &portainer.Source{
					Name: "auth-source",
					Type: portainer.SourceTypeGit,
					Git: &gittypes.GitSource{
						URL:            storedURL,
						TLSSkipVerify:  tc.storedTLS,
						Authentication: &gittypes.GitAuthentication{Username: "alice", Password: "secret"},
					},
				}
				if err := tx.Source().Create(adminUserContext, src); err != nil {
					return err
				}
				srcID = src.ID

				return tx.User().Create(&portainer.User{ID: 1, Role: portainer.AdministratorRole})
			}))

			git := &recordingGitService{}
			h := newTestHandlerWithGit(t, store, git)

			body, err := json.Marshal(tc.payload)
			require.NoError(t, err)

			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, buildUpdateReq(t, 1, int(srcID), body))

			require.Equal(t, tc.wantStatus, rr.Code, rr.Body.String())

			var stored *portainer.Source
			require.NoError(t, store.ViewTx(func(tx dataservices.DataStoreTx) error {
				var err error
				stored, err = tx.Source().Read(adminUserContext, srcID)
				return err
			}))

			if tc.wantStatus != http.StatusOK {
				require.Empty(t, git.lastURL, "the stored password must not be sent")
				require.Equal(t, storedURL, stored.Git.URL)
				require.Equal(t, tc.storedTLS, stored.Git.TLSSkipVerify)

				return
			}

			require.Equal(t, tc.wantURL, git.lastURL)
			require.Equal(t, tc.wantPassword, git.lastAuth.Password)
			require.Equal(t, tc.wantURL, stored.Git.URL)
			require.Equal(t, tc.wantPassword, stored.Git.Authentication.Password)
		})
	}
}
