package stacks

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices/source"
	"github.com/portainer/portainer/api/datastore"
	gittypes "github.com/portainer/portainer/api/git/types"

	"github.com/segmentio/encoding/json"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	storedGitRepoURL = "https://git.example.com/team/stack.git"
	// storedGitEffectiveURL is storedGitRepoURL as the source stores it and Git receives it.
	storedGitEffectiveURL = "https://git.example.com/team/stack"
	storedGitUsername     = "deploy"
	storedGitPassword     = "stored-secret"
)

type gitCredentialCall struct {
	URL           string
	Password      string
	TLSSkipVerify bool
}

type recordingGitService struct {
	portainer.GitService

	mu    sync.Mutex
	calls []gitCredentialCall
}

func (g *recordingGitService) LatestCommitID(_ context.Context, repositoryURL, _, _, password string, tlsSkipVerify bool) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.calls = append(g.calls, gitCredentialCall{URL: repositoryURL, Password: password, TLSSkipVerify: tlsSkipVerify})

	return "commit", nil
}

func (g *recordingGitService) recordedCalls() []gitCredentialCall {
	g.mu.Lock()
	defer g.mu.Unlock()

	return append([]gitCredentialCall(nil), g.calls...)
}

func createAuthenticatedGitWorkflow(t *testing.T, store *datastore.Store, stackID portainer.StackID, path string, tlsSkipVerify bool) *portainer.Workflow {
	t.Helper()

	src := &portainer.Source{
		Type: portainer.SourceTypeGit,
		Git: &gittypes.GitSource{
			URL:           storedGitRepoURL,
			TLSSkipVerify: tlsSkipVerify,
			Authentication: &gittypes.GitAuthentication{
				Username: storedGitUsername,
				Password: storedGitPassword,
			},
		},
	}
	require.NoError(t, store.Source().Create(source.InsecureNewAdminContext(), src))

	wf := &portainer.Workflow{Artifacts: []portainer.Artifact{{
		StackID: stackID,
		Files: []portainer.ArtifactFile{{
			SourceID: src.ID,
			Path:     path,
			Ref:      "refs/heads/main",
		}},
	}}}
	require.NoError(t, store.Workflow().Create(wf))

	return wf
}

func TestStackUpdateGit_StoredPasswordReuse(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		url          string
		storedTLS    bool
		tls          bool
		password     string
		wantStatus   int
		wantURL      string
		wantPassword string
	}{
		{name: "unchanged repository reuses stored password", url: storedGitRepoURL, wantStatus: http.StatusOK, wantURL: storedGitEffectiveURL, wantPassword: storedGitPassword},
		{name: "omitted repository URL reuses stored password", wantStatus: http.StatusOK, wantURL: storedGitEffectiveURL, wantPassword: storedGitPassword},
		{name: "equivalent repository URL sends the stored password to the stored URL", url: storedGitRepoURL + "/", wantStatus: http.StatusOK, wantURL: storedGitEffectiveURL, wantPassword: storedGitPassword},
		{name: "changed repository URL requires a new password", url: "https://attacker.example.com/stack.git", wantStatus: http.StatusBadRequest},
		{name: "disabled TLS verification requires a new password", url: storedGitRepoURL, tls: true, wantStatus: http.StatusBadRequest},
		{name: "enabled TLS verification reuses stored password", url: storedGitRepoURL, storedTLS: true, wantStatus: http.StatusOK, wantURL: storedGitEffectiveURL, wantPassword: storedGitPassword},
		{name: "kept disabled TLS verification reuses stored password", url: storedGitRepoURL, storedTLS: true, tls: true, wantStatus: http.StatusOK, wantURL: storedGitEffectiveURL, wantPassword: storedGitPassword},
		{name: "changed repository URL uses the provided password", url: "https://other.example.com/stack.git", password: "new-secret", wantStatus: http.StatusOK, wantURL: "https://other.example.com/stack.git", wantPassword: "new-secret"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			handler, store, stack, endpoint, user := setupStackUpdateGitRelativePathTest(t)
			stack.WorkflowID = createAuthenticatedGitWorkflow(t, store, stack.ID, "docker-compose.yml", tc.storedTLS).ID
			require.NoError(t, store.Stack().Update(stack.ID, stack))

			gitService := &recordingGitService{}
			handler.GitService = gitService

			payload := map[string]any{
				"ConfigFilePath":           "docker-compose.yml",
				"RepositoryReferenceName":  "refs/heads/main",
				"RepositoryURL":            tc.url,
				"RepositoryAuthentication": true,
				"RepositoryUsername":       storedGitUsername,
				"RepositoryPassword":       tc.password,
				"TLSSkipVerify":            tc.tls,
				"env":                      []portainer.Pair{},
			}

			rr := serveStackUpdateGit(t, handler, stack, endpoint, user, payload)

			require.Equal(t, tc.wantStatus, rr.Code, rr.Body.String())

			calls := gitService.recordedCalls()
			if tc.wantStatus != http.StatusOK {
				assert.Empty(t, calls, "stored credentials must not be sent when the repository changes")
				return
			}

			require.Len(t, calls, 1)
			assert.Equal(t, tc.wantURL, calls[0].URL)
			assert.Equal(t, tc.wantPassword, calls[0].Password)
		})
	}
}

func TestStackUpdateKubernetesGit_StoredPasswordReuse(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		storedTLS  bool
		tls        bool
		wantStatus int
	}{
		{name: "unchanged TLS setting reuses stored password", wantStatus: http.StatusOK},
		{name: "disabled TLS verification requires a new password", tls: true, wantStatus: http.StatusBadRequest},
		{name: "enabled TLS verification reuses stored password", storedTLS: true, wantStatus: http.StatusOK},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			handler, stack, endpoint := setupStackUpdateKubernetesTest(t, nil)
			store, ok := handler.DataStore.(*datastore.Store)
			require.True(t, ok)

			stack.WorkflowID = createAuthenticatedGitWorkflow(t, store, stack.ID, stack.EntryPoint, tc.storedTLS).ID
			require.NoError(t, store.Stack().Update(stack.ID, stack))

			gitService := &recordingGitService{}
			handler.GitService = gitService

			jsonPayload, err := json.Marshal(kubernetesGitStackUpdatePayload{
				RepositoryReferenceName:  "refs/heads/main",
				RepositoryAuthentication: true,
				RepositoryUsername:       storedGitUsername,
				TLSSkipVerify:            tc.tls,
			})
			require.NoError(t, err)

			req := mockUpdateKubernetesStackFileContentRequest(stack.ID, endpoint.ID, jsonPayload)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			require.Equal(t, tc.wantStatus, rec.Code, rec.Body.String())

			calls := gitService.recordedCalls()
			if tc.wantStatus != http.StatusOK {
				assert.Empty(t, calls, "stored credentials must not be sent without TLS verification")
				return
			}

			require.Len(t, calls, 1)
			assert.Equal(t, storedGitPassword, calls[0].Password)
		})
	}
}
