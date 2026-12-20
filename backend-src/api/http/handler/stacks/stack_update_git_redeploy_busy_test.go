package stacks

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices/source"
	"github.com/portainer/portainer/api/datastore"
	"github.com/portainer/portainer/api/filesystem"
	gittypes "github.com/portainer/portainer/api/git/types"
	"github.com/portainer/portainer/api/http/security"
	"github.com/portainer/portainer/api/internal/testhelpers"
	"github.com/portainer/portainer/api/stacks/checkoutlock"
	"github.com/portainer/portainer/api/stacks/stackutils"

	"github.com/stretchr/testify/require"
)

const (
	busyOldCompose = "services:\n  web:\n    image: nginx:1.27\n"
	busyNewCompose = "services:\n  web:\n    image: nginx:1.28\n"
)

// composeCloningGitService writes a new Compose file and runs onClone while it clones,
// the way a rollback started meanwhile would change the stack.
type composeCloningGitService struct {
	portainer.GitService
	clones  *atomic.Int32
	onClone func()
}

func (g composeCloningGitService) CloneRepositoryWithCommit(_ context.Context, destination, _, _, _, _ string, _ bool) (string, error) {
	g.clones.Add(1)
	if err := os.MkdirAll(destination, 0o755); err != nil {
		return "", err
	}
	if g.onClone != nil {
		g.onClone()
	}

	return redeployClonedCommit, os.WriteFile(filesystem.JoinPaths(destination, "docker-compose.yml"), []byte(busyNewCompose), 0o600)
}

// A Git redeploy must not change the files of a stack another deployment, such as a
// rollback, is deploying: it is refused, and a checkout cloned meanwhile is put back.
func TestStackGitRedeployDoesNotChangeTheFilesOfADeployingStack(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		deployingBefore bool
		deployingDuring bool
		// waitForCheckout holds the checkout, as a GitOps fetch does, and marks the
		// stack as deploying before it lets go
		waitForCheckout bool
		// fetchHangs holds the checkout for longer than the request lasts
		fetchHangs bool
		wantClones int32
	}{
		"deployment already running":            {deployingBefore: true, wantClones: 0},
		"deployment started while cloning":      {deployingDuring: true, wantClones: 1},
		"deployment started while fetching too": {waitForCheckout: true, wantClones: 0},
		"a fetch that hangs":                    {fetchHangs: true, wantClones: 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, store := datastore.MustNewTestStore(t, true, false)
			require.NoError(t, store.User().Create(&portainer.User{ID: 1, Username: "admin", Role: portainer.AdministratorRole}))
			endpoint, err := mockCreateEndpoint(store)
			require.NoError(t, err)

			src := &portainer.Source{Type: portainer.SourceTypeGit, Git: &gittypes.GitSource{URL: "https://example.com/repo.git"}}
			require.NoError(t, store.Source().Create(source.InsecureNewAdminContext(), src))
			wf := &portainer.Workflow{Artifacts: []portainer.Artifact{{
				StackID: 1,
				Files:   []portainer.ArtifactFile{{SourceID: src.ID, Ref: "refs/heads/main", Path: "docker-compose.yml", Hash: redeployOldCommit}},
			}}}
			require.NoError(t, store.Workflow().Create(wf))

			projectPath := filesystem.JoinPaths(t.TempDir(), "1")
			require.NoError(t, os.MkdirAll(projectPath, 0o755))
			composePath := filesystem.JoinPaths(projectPath, "docker-compose.yml")
			require.NoError(t, os.WriteFile(composePath, []byte(busyOldCompose), 0o600))

			status := portainer.StackStatusActive
			if tc.deployingBefore {
				status = portainer.StackStatusDeploying
			}
			stack := &portainer.Stack{
				ID: 1, Name: "web", Type: portainer.DockerComposeStack, EndpointID: endpoint.ID,
				ProjectPath: projectPath, EntryPoint: "docker-compose.yml", WorkflowID: wf.ID,
				Status: status, GitCheckoutCommit: redeployOldCommit,
			}
			require.NoError(t, store.Stack().Create(stack))
			require.NoError(t, store.ResourceControl().Create(&portainer.ResourceControl{
				ID: 1, ResourceID: stackutils.ResourceControlID(endpoint.ID, stack.Name), Type: portainer.StackResourceControl,
			}))

			fileService, err := filesystem.NewService(t.TempDir(), "")
			require.NoError(t, err)

			clones := &atomic.Int32{}
			git := composeCloningGitService{clones: clones}
			if tc.deployingDuring {
				git.onClone = func() {
					stored, err := store.Stack().Read(1)
					require.NoError(t, err)
					stored.Status = portainer.StackStatusDeploying
					require.NoError(t, store.Stack().Update(1, stored))
				}
			}

			deployer := &pinCapturingDeployer{TestStackDeployer: testhelpers.NewTestStackDeployer(), inspector: &switchingInspector{}}
			handler := NewHandler(testhelpers.NewTestRequestBouncer(), nil)
			handler.DataStore = store
			handler.FileService = fileService
			handler.GitService = git
			handler.StackDeployer = deployer

			req := httptest.NewRequest(http.MethodPut, "/stacks/1/git/redeploy", bytes.NewBufferString("{}"))
			req = req.WithContext(security.StoreRestrictedRequestContext(req, &security.RestrictedRequestContext{
				IsAdmin: true, UserID: 1, User: &portainer.User{ID: 1, Role: portainer.AdministratorRole},
			}))

			rr := httptest.NewRecorder()
			if tc.waitForCheckout {
				// Stack 1 of this test's own store; the lock is shared, so other
				// subtests may wait briefly too
				unlock := checkoutlock.Lock(1)
				done := make(chan struct{})
				go func() {
					defer close(done)
					handler.ServeHTTP(rr, req)
				}()

				time.Sleep(200 * time.Millisecond)
				stored, err := store.Stack().Read(1)
				require.NoError(t, err)
				stored.Status = portainer.StackStatusDeploying
				require.NoError(t, store.Stack().Update(1, stored))
				unlock()
				<-done
			} else if tc.fetchHangs {
				unlock := checkoutlock.Lock(1)
				ctx, cancel := context.WithTimeout(req.Context(), 100*time.Millisecond)
				handler.ServeHTTP(rr, req.WithContext(ctx))
				cancel()
				unlock()
			} else {
				handler.ServeHTTP(rr, req)
			}

			require.Equal(t, http.StatusConflict, rr.Code, rr.Body.String())
			require.Equal(t, tc.wantClones, clones.Load())

			content, err := os.ReadFile(composePath)
			require.NoError(t, err)
			require.Equal(t, busyOldCompose, string(content), "the deploying stack keeps its files")
			require.NoDirExists(t, projectPath+"-old")

			stored, err := store.Stack().Read(1)
			require.NoError(t, err)
			require.Equal(t, redeployOldCommit, stored.GitCheckoutCommit)
			if !tc.fetchHangs {
				require.Equal(t, portainer.StackStatusDeploying, stored.Status, "the other deployment's status is left alone")
			}
			require.Zero(t, deployer.calls)
		})
	}
}
