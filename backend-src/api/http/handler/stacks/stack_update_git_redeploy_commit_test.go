package stacks

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices/source"
	"github.com/portainer/portainer/api/datastore"
	"github.com/portainer/portainer/api/filesystem"
	gittypes "github.com/portainer/portainer/api/git/types"
	"github.com/portainer/portainer/api/http/security"
	"github.com/portainer/portainer/api/internal/testhelpers"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	redeployOldCommit    = "1111111111111111111111111111111111111111"
	redeployClonedCommit = "2222222222222222222222222222222222222222"
	// The reference moved again after the clone
	redeployLatestCommit = "3333333333333333333333333333333333333333"
)

// cloningGitService writes a manifest and reports the commit it cloned; LatestCommitID would
// report a newer commit the checkout does not contain
type cloningGitService struct {
	portainer.GitService
}

func (cloningGitService) CloneRepositoryWithCommit(_ context.Context, destination, _, _, _, _ string, _ bool) (string, error) {
	if err := os.MkdirAll(destination, 0o755); err != nil {
		return "", err
	}

	manifest := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: test\n"

	return redeployClonedCommit, os.WriteFile(filesystem.JoinPaths(destination, "manifest.yml"), []byte(manifest), 0o600)
}

func (cloningGitService) LatestCommitID(context.Context, string, string, string, string, bool) (string, error) {
	return redeployLatestCommit, nil
}

func TestStackGitRedeployRecordsTheClonedCommit(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name               string
		deployErr          error
		wantDeployedCommit string
	}{
		{name: "deployed", wantDeployedCommit: redeployClonedCommit},
		// The deployment info goes back to the old commit; the checkout on disk does not
		{name: "deploy failed", deployErr: errors.New("apply failed"), wantDeployedCommit: redeployOldCommit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, store := datastore.MustNewTestStore(t, true, false)
			require.NoError(t, store.User().Create(&portainer.User{ID: 1, Username: "admin", Role: portainer.AdministratorRole}))
			require.NoError(t, store.Endpoint().Create(&portainer.Endpoint{ID: 1, Type: portainer.KubernetesLocalEnvironment}))

			src := &portainer.Source{Type: portainer.SourceTypeGit, Git: &gittypes.GitSource{URL: "https://example.com/repo.git"}}
			require.NoError(t, store.Source().Create(source.InsecureNewAdminContext(), src))

			wf := &portainer.Workflow{Artifacts: []portainer.Artifact{{
				StackID: 1,
				Files:   []portainer.ArtifactFile{{SourceID: src.ID, Ref: "refs/heads/main", Path: "manifest.yml", Hash: redeployOldCommit}},
			}}}
			require.NoError(t, store.Workflow().Create(wf))

			projectPath := filesystem.JoinPaths(t.TempDir(), "1")
			require.NoError(t, os.MkdirAll(projectPath, 0o755))

			require.NoError(t, store.Stack().Create(&portainer.Stack{
				ID:                    1,
				Name:                  "k8s-stack",
				Type:                  portainer.KubernetesStack,
				EndpointID:            1,
				Namespace:             "default",
				ProjectPath:           projectPath,
				EntryPoint:            "manifest.yml",
				WorkflowID:            wf.ID,
				Status:                portainer.StackStatusActive,
				GitCheckoutCommit:     redeployOldCommit,
				CurrentDeploymentInfo: &portainer.StackDeploymentInfo{ConfigHash: redeployOldCommit},
			}))

			fileService, err := filesystem.NewService(t.TempDir(), "")
			require.NoError(t, err)

			handler := NewHandler(testhelpers.NewTestRequestBouncer(), nil)
			handler.DataStore = store
			handler.FileService = fileService
			handler.GitService = cloningGitService{}
			handler.KubernetesDeployer = &stubKubernetesDeployer{deployErr: tc.deployErr}
			handler.stackCreationMutex = &sync.Mutex{}

			req := httptest.NewRequest(http.MethodPut, "/stacks/1/git/redeploy", bytes.NewBufferString("{}"))
			req = req.WithContext(security.StoreRestrictedRequestContext(req, &security.RestrictedRequestContext{
				IsAdmin: true,
				UserID:  1,
				User:    &portainer.User{ID: 1, Role: portainer.AdministratorRole},
			}))
			req = req.WithContext(security.StoreTokenData(req, &portainer.TokenData{ID: 1, Username: "admin", Role: portainer.AdministratorRole}))

			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)

			if tc.deployErr == nil {
				require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
			} else {
				require.Equal(t, http.StatusInternalServerError, rr.Code, rr.Body.String())
			}

			stored, err := store.Stack().Read(1)
			require.NoError(t, err)
			assert.Equal(t, redeployClonedCommit, stored.GitCheckoutCommit, "the commit of the checkout on disk")
			require.NotNil(t, stored.CurrentDeploymentInfo)
			assert.Equal(t, tc.wantDeployedCommit, stored.CurrentDeploymentInfo.ConfigHash)
		})
	}
}
