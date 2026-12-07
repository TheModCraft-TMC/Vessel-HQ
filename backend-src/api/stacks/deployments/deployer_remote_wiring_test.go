package deployments

import (
	"archive/tar"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/datastore"
	dockerclient "github.com/portainer/portainer/api/docker/client"
	"github.com/portainer/portainer/api/filesystem"
	gittypes "github.com/portainer/portainer/api/git/types"
	"github.com/portainer/portainer/api/stacks/stackutils"
	"github.com/portainer/portainer/pkg/fips"

	"github.com/segmentio/encoding/json"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	wiringCheckoutCommit = "4444444444444444444444444444444444444444"
	wiringArtifactCommit = "5555555555555555555555555555555555555555"
	wiringSecret         = "wiring-secret-value"
)

// fakeDockerAPI records the unpacker container's lifecycle
type fakeDockerAPI struct {
	mu      sync.Mutex
	events  []string
	cmd     []string
	files   map[string]string
	removed string
	onStart func()
}

func (f *fakeDockerAPI) record(event string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, event)
}

var dockerAPIVersionPrefix = regexp.MustCompile(`^/v[0-9.]+`)

func (f *fakeDockerAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := dockerAPIVersionPrefix.ReplaceAllString(r.URL.Path, "")
	w.Header().Set("Api-Version", "1.51")
	w.Header().Set("Ostype", "linux")
	w.Header().Set("Content-Type", "application/json")

	switch {
	case path == "/_ping":
		_, _ = w.Write([]byte("OK"))
	case path == "/images/create":
		_, _ = w.Write([]byte(`{"status":"pulled"}`))
	case path == "/info":
		_, _ = w.Write([]byte(`{"OSType":"linux","Swarm":{"LocalNodeState":"inactive"}}`))
	case path == "/containers/create":
		var body struct{ Cmd []string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.cmd = body.Cmd
		f.mu.Unlock()
		f.record("create")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"Id":"unpacker","Warnings":[]}`))
	case path == "/containers/unpacker/archive" && r.Method == http.MethodPut:
		files := map[string]string{}
		tr := tar.NewReader(r.Body)
		for {
			header, err := tr.Next()
			if err != nil {
				break
			}
			content, _ := io.ReadAll(tr)
			files["/"+header.Name] = string(content)
		}
		f.mu.Lock()
		f.files = files
		f.mu.Unlock()
		f.record("copy")
	case path == "/containers/unpacker/start":
		f.record("start")
		if f.onStart != nil {
			f.onStart()
		}
		w.WriteHeader(http.StatusNoContent)
	case path == "/containers/unpacker/wait":
		_, _ = w.Write([]byte(`{"StatusCode":0}`))
	case path == "/containers/unpacker/logs":
		w.Header().Set("Content-Type", "application/vnd.docker.raw-stream")
	case path == "/containers/unpacker/json":
		_, _ = w.Write([]byte(`{"Id":"unpacker","State":{"ExitCode":0},"Config":{}}`))
	case path == "/containers/unpacker" && r.Method == http.MethodDelete:
		f.mu.Lock()
		f.removed = r.URL.Query().Get("force")
		f.mu.Unlock()
		f.record("remove")
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "unexpected request "+r.Method+" "+path, http.StatusNotFound)
	}
}

func setupRemoteWiring(t *testing.T, supportRelativePath bool) (*stackDeployer, *portainer.Stack, *portainer.Endpoint, *fakeDockerAPI) {
	t.Helper()
	fips.InitFIPS(false)

	api := &fakeDockerAPI{}
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)

	_, store := datastore.MustNewTestStore(t, false, true)
	require.NoError(t, store.User().Create(&portainer.User{ID: 1, Username: "admin", Role: portainer.AdministratorRole}))

	src := &portainer.Source{Type: portainer.SourceTypeGit, Git: &gittypes.GitSource{URL: "https://example.com/repo.git"}}
	require.NoError(t, store.Source().Create(adminUserContext, src))

	wf := &portainer.Workflow{Artifacts: []portainer.Artifact{{
		StackID: 9,
		Files:   []portainer.ArtifactFile{{SourceID: src.ID, Ref: "refs/heads/main", Path: "docker-compose.yml", Hash: wiringArtifactCommit}},
	}}}
	require.NoError(t, store.Workflow().Create(wf))

	projectPath := t.TempDir()
	require.NoError(t, os.WriteFile(filesystem.JoinPaths(projectPath, stackutils.PortainerStackConfigFile), []byte("version: 1\n"), 0o600))

	stack := &portainer.Stack{
		ID:                  9,
		Name:                "wiring",
		Type:                portainer.DockerComposeStack,
		EntryPoint:          "docker-compose.yml",
		ProjectPath:         projectPath,
		WorkflowID:          wf.ID,
		SupportRelativePath: supportRelativePath,
		FilesystemPath:      "/mnt/wiring",
		GitCheckoutCommit:   wiringCheckoutCommit,
		Env:                 []portainer.Pair{{Name: "DB_PASSWORD", Value: wiringSecret}},
	}

	endpoint := &portainer.Endpoint{ID: 1, Type: portainer.DockerEnvironment, URL: "tcp://" + strings.TrimPrefix(server.URL, "http://")}
	deployer := NewStackDeployer(nil, nil, nil, dockerclient.NewClientFactory(nil, nil), store)

	return deployer, stack, endpoint, api
}

func TestRemoteStackCopiesInputBeforeStartAndPinsTheCheckout(t *testing.T) {
	t.Parallel()

	deployer, stack, endpoint, api := setupRemoteWiring(t, true)

	require.NoError(t, deployer.DeployRemoteComposeStack(t.Context(), 1, stack, endpoint, nil, false, false, false))

	assert.Equal(t, []string{"create", "copy", "start", "remove"}, api.events, "the input is in place before the unpacker starts")
	assert.Equal(t, "1", api.removed, "the container is force-removed")
	assert.Contains(t, api.cmd, "--git-commit="+wiringCheckoutCommit, "the commit of the checkout on disk, not the artifact's")
	assert.NotContains(t, strings.Join(api.cmd, " "), wiringSecret)

	var inputFile string
	for _, arg := range api.cmd {
		if value, ok := strings.CutPrefix(arg, "--input-file="); ok {
			inputFile = value
		}
	}
	require.True(t, strings.HasPrefix(inputFile, unpackerInputDirPrefix), inputFile)
	require.Contains(t, api.files, inputFile)

	var input unpackerInput
	require.NoError(t, json.Unmarshal([]byte(api.files[inputFile]), &input))
	assert.Equal(t, []string{"DB_PASSWORD=" + wiringSecret}, input.Env)
}

func TestRemoteStackPinsOnlyRelativePathStacks(t *testing.T) {
	t.Parallel()

	deployer, stack, endpoint, api := setupRemoteWiring(t, false)

	require.NoError(t, deployer.DeployRemoteComposeStack(t.Context(), 1, stack, endpoint, nil, false, false, false))

	assert.NotContains(t, strings.Join(api.cmd, " "), "--git-commit")
	assert.NotContains(t, strings.Join(api.cmd, " "), wiringSecret)
}

func TestRemoteStackRemovesTheContainerWhenCanceled(t *testing.T) {
	t.Parallel()

	deployer, stack, endpoint, api := setupRemoteWiring(t, true)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	api.onStart = cancel

	err := deployer.DeployRemoteComposeStack(ctx, 1, stack, endpoint, nil, false, false, false)
	require.Error(t, err)

	assert.Contains(t, api.events, "copy")
	assert.Equal(t, "remove", api.events[len(api.events)-1], "the container with the input file is removed after the cancel")
	assert.Equal(t, "1", api.removed)
}
