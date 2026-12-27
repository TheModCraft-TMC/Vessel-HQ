package discovery

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices/source"
	"github.com/portainer/portainer/api/datastore"
	"github.com/portainer/portainer/api/filesystem"
	gittypes "github.com/portainer/portainer/api/git/types"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeRepository serves one commit of files at a time
type fakeRepository struct {
	portainer.GitService

	mu     sync.Mutex
	commit string
	files  map[string]string
	clones int
}

func (r *fakeRepository) push(commit string, files map[string]string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.commit = commit
	r.files = files
}

func (r *fakeRepository) LatestCommitID(context.Context, string, string, string, string, bool) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.commit, nil
}

func (r *fakeRepository) CloneRepositoryWithCommit(_ context.Context, destination, _, _, _, _ string, _ bool) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.clones++
	writeFiles(destination, r.files)

	return r.commit, nil
}

func writeFiles(root string, files map[string]string) {
	for name, content := range files {
		file := filesystem.JoinPaths(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			panic(err)
		}
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			panic(err)
		}
	}
}

type fakeCreator struct {
	requests []StackRequest
	nextID   portainer.StackID
}

func (c *fakeCreator) CreateDiscoveredStack(_ context.Context, request StackRequest) (portainer.StackID, error) {
	c.requests = append(c.requests, request)
	c.nextID++

	return c.nextID, nil
}

func TestScan(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeFiles(root, map[string]string{
		"portainer.yml":                    "version: 1\n",
		"apps/web/portainer.yml":           "version: 2\n",
		"apps/web/nested/portainer.yml":    "version: 2\n",
		"apps/api/portainer.yaml":          "version: 2\n",
		".github/portainer.yml":            "version: 2\n",
		"docs/readme.md":                   "",
		"a/b/c/d/e/portainer.yml":          "version: 2\n",
		"infra/cluster/pods/portainer.yml": "version: 2\n",
	})

	folders, err := Scan(root)
	require.NoError(t, err)
	assert.Equal(t, []string{"apps/api", "apps/web", "infra/cluster/pods"}, folders,
		"not the root, hidden folders, folders inside a found folder or folders too deep")
}

func TestPlan(t *testing.T) {
	t.Parallel()

	const branch = "refs/heads/main"
	state := &portainer.GitOpsDiscovery{
		ReferenceName: branch,
		Commit:        "c1",
		KnownPaths:    []string{"apps/old", "apps/web"},
		Deployments: []portainer.GitOpsDiscoveredDeployment{
			{Path: "apps/web", ReferenceName: branch, Status: portainer.GitOpsDiscoveryDeployed},
			{Path: "apps/bad", ReferenceName: branch, Status: portainer.GitOpsDiscoveryInvalid},
			{Path: "apps/other-branch", ReferenceName: "refs/heads/dev", Status: portainer.GitOpsDiscoveryDeployed},
		},
	}

	candidates := Plan(state, []string{"apps/bad", "apps/new", "apps/old", "apps/other-branch"})
	assert.Equal(t, []string{"apps/bad", "apps/new", "apps/other-branch"}, candidates,
		"new folders and folders that failed; a folder known before is not new")
	assert.Equal(t, portainer.GitOpsDiscoveryOrphaned, state.Deployments[0].Status, "apps/web is gone")
	assert.Equal(t, portainer.GitOpsDiscoveryDeployed, state.Deployments[2].Status, "another branch is not touched")

	assert.Empty(t, Plan(&portainer.GitOpsDiscovery{ReferenceName: branch}, []string{"apps/new"}), "the first check deploys nothing")
}

func TestStackName(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "apps-web", StackName("apps/web"))
	assert.Equal(t, "my-app-v2", StackName("My_App.v2"))
}

func TestManifestNamespace(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeFiles(root, map[string]string{
		"pod/namespace.yaml": "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: shop\n",
		"pod/pod.yaml":       "apiVersion: v1\nkind: Pod\nmetadata:\n  name: web\n  namespace: shop\n---\napiVersion: v1\nkind: Pod\nmetadata:\n  name: worker\n",
		"mixed/a.yaml":       "kind: Pod\nmetadata:\n  namespace: a\n",
		"mixed/b.yaml":       "kind: Pod\nmetadata:\n  namespace: b\n",
	})

	namespace, err := manifestNamespace(root, []string{"pod/namespace.yaml", "pod/pod.yaml"})
	require.NoError(t, err)
	assert.Equal(t, "shop", namespace)

	_, err = manifestNamespace(root, []string{"mixed/a.yaml", "mixed/b.yaml"})
	require.ErrorContains(t, err, "several namespaces (a, b)")

	files, err := manifestFiles(root, "pod", nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"pod/namespace.yaml", "pod/pod.yaml"}, files)
}

func TestRun(t *testing.T) {
	t.Parallel()

	_, store := datastore.MustNewTestStore(t, true, false)
	admin := source.InsecureNewAdminContext()

	require.NoError(t, store.Endpoint().Create(&portainer.Endpoint{ID: 4, Name: "node4", Type: portainer.AgentOnDockerEnvironment}))
	require.NoError(t, store.Endpoint().Create(&portainer.Endpoint{ID: 7, Name: "cluster", Type: portainer.AgentOnKubernetesEnvironment}))

	src := &portainer.Source{
		Name: "infra",
		Type: portainer.SourceTypeGit,
		Git:  &gittypes.GitSource{URL: "https://github.com/org/infra"},
		Targets: []portainer.GitOpsTarget{
			{Name: "node4", EnvironmentID: 4},
			{Name: "cluster", EnvironmentID: 7},
		},
		DefaultTarget: "node4",
		Discovery:     &portainer.GitOpsDiscovery{Enabled: true, ReferenceName: "refs/heads/main"},
	}
	require.NoError(t, store.Source().Create(admin, src))

	files := map[string]string{
		"apps/existing/portainer.yml":      "version: 2\n",
		"apps/existing/docker-compose.yml": "services: {}\n",
	}
	repository := &fakeRepository{}
	repository.push("c1", files)
	creator := &fakeCreator{}
	service := NewService(store, repository, creator)

	read := func() *portainer.GitOpsDiscovery {
		stored, err := store.Source().Read(admin, src.ID)
		require.NoError(t, err)

		return stored.Discovery
	}

	// The first check only records the folders
	require.NoError(t, service.Run(t.Context(), src.ID, portainer.StackDeploymentTriggerGitOps))
	assert.Empty(t, creator.requests)
	assert.Equal(t, "c1", read().Commit)
	assert.Equal(t, []string{"apps/existing"}, read().KnownPaths)

	// One push adds a Compose stack on the default target, Kubernetes manifests on the cluster
	// and a folder that names an unknown environment
	files["apps/web/portainer.yml"] = "version: 2\ncompose:\n  files:\n    - compose.yaml\n    - compose.prod.yaml\n"
	files["apps/web/compose.yaml"] = "services: {}\n"
	files["apps/web/compose.prod.yaml"] = "services: {}\n"
	files["k8s/shop/portainer.yml"] = "version: 2\ndeploy:\n  environment: cluster\n"
	files["k8s/shop/namespace.yaml"] = "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: shop\n"
	files["k8s/shop/pod.yaml"] = "apiVersion: v1\nkind: Pod\nmetadata:\n  name: web\n  namespace: shop\n"
	files["apps/bad/portainer.yml"] = "version: 2\ndeploy:\n  environment: node9\n"
	files["apps/bad/docker-compose.yml"] = "services: {}\n"
	repository.push("c2", files)

	require.NoError(t, service.Run(t.Context(), src.ID, portainer.StackDeploymentTriggerWebhook))
	require.Len(t, creator.requests, 2)

	web := creator.requests[0]
	assert.Equal(t, "apps-web", web.Name)
	assert.Equal(t, WorkloadDocker, web.Workload)
	assert.Equal(t, portainer.EndpointID(4), web.Endpoint.ID)
	assert.Equal(t, "apps/web/compose.yaml", web.EntryPoint)
	assert.Equal(t, []string{"apps/web/compose.prod.yaml"}, web.AdditionalFiles)
	assert.Equal(t, "refs/heads/main", web.ReferenceName)
	assert.Equal(t, portainer.StackDeploymentTriggerWebhook, web.Trigger)

	shop := creator.requests[1]
	assert.Equal(t, WorkloadKubernetes, shop.Workload)
	assert.Equal(t, portainer.EndpointID(7), shop.Endpoint.ID)
	assert.Equal(t, "shop", shop.Namespace)
	assert.Equal(t, "k8s/shop/namespace.yaml", shop.EntryPoint)
	assert.Equal(t, []string{"k8s/shop/pod.yaml"}, shop.AdditionalFiles)

	state := read()
	records := map[string]portainer.GitOpsDiscoveredDeployment{}
	for _, record := range state.Deployments {
		records[record.Path] = record
	}
	assert.Equal(t, portainer.GitOpsDiscoveryDeployed, records["apps/web"].Status)
	assert.Equal(t, "c2", records["apps/web"].Commit)
	assert.NotZero(t, records["apps/web"].StackID)
	assert.Equal(t, portainer.GitOpsDiscoveryInvalid, records["apps/bad"].Status)
	assert.Contains(t, records["apps/bad"].Error, `"node9" is not a deployment target`)
	assert.NotContains(t, records, "apps/existing", "a folder that was there before is not deployed")

	// A repeated webhook delivery for the same commit creates nothing
	clones := repository.clones
	require.NoError(t, service.Run(t.Context(), src.ID, portainer.StackDeploymentTriggerWebhook))
	assert.Len(t, creator.requests, 2)
	assert.Equal(t, clones, repository.clones, "an unchanged branch is not cloned")

	// The next commit fixes the invalid folder and removes apps/web
	files["apps/bad/portainer.yml"] = "version: 2\ndeploy:\n  environment: node4\n"
	for name := range files {
		if filepath.Dir(name) == "apps/web" {
			delete(files, name)
		}
	}
	repository.push("c3", files)

	require.NoError(t, service.Run(t.Context(), src.ID, portainer.StackDeploymentTriggerGitOps))
	require.Len(t, creator.requests, 3, "only the fixed folder is deployed; the created stacks are not created again")
	assert.Equal(t, "apps-bad", creator.requests[2].Name)

	state = read()
	for _, record := range state.Deployments {
		records[record.Path] = record
	}
	assert.Equal(t, portainer.GitOpsDiscoveryDeployed, records["apps/bad"].Status)
	assert.Equal(t, portainer.GitOpsDiscoveryOrphaned, records["apps/web"].Status, "the stack is kept")
}

func TestRunTurnedOff(t *testing.T) {
	t.Parallel()

	_, store := datastore.MustNewTestStore(t, true, false)
	src := &portainer.Source{Name: "infra", Type: portainer.SourceTypeGit, Git: &gittypes.GitSource{URL: "https://github.com/org/infra"}}
	require.NoError(t, store.Source().Create(source.InsecureNewAdminContext(), src))

	repository := &fakeRepository{}
	repository.push("c1", map[string]string{})
	service := NewService(store, repository, &fakeCreator{})

	require.NoError(t, service.Run(context.Background(), src.ID, portainer.StackDeploymentTriggerGitOps))
	assert.Zero(t, repository.clones)
}
