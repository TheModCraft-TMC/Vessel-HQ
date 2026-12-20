package stacks

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/datastore"
	"github.com/portainer/portainer/api/filesystem"
	"github.com/portainer/portainer/api/http/security"
	"github.com/portainer/portainer/api/internal/testhelpers"
	domain "github.com/portainer/portainer/api/nativeextensions"
	"github.com/portainer/portainer/api/stacks/stackutils"
	"github.com/portainer/portainer/api/stacks/updatehistory"
	"github.com/portainer/portainer/pkg/fips"

	"github.com/stretchr/testify/require"
)

const (
	rollbackDigestA = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	rollbackDigestB = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	rollbackDigestC = "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
)

// switchingInspector reports runningBefore until a deployment ran, then runningAfter.
type switchingInspector struct {
	mu            sync.Mutex
	deployed      bool
	runningBefore []updatehistory.Workload
	runningAfter  []updatehistory.Workload
	// onRead runs, once, when the workloads are first read: between the plan and its commit
	onRead func()
}

func (i *switchingInspector) Workloads(context.Context, *portainer.Endpoint, *portainer.Stack) ([]updatehistory.Workload, error) {
	i.mu.Lock()
	defer i.mu.Unlock()

	if i.onRead != nil {
		i.onRead()
		i.onRead = nil
	}

	if i.deployed {
		return i.runningAfter, nil
	}

	return i.runningBefore, nil
}

func (i *switchingInspector) markDeployed() {
	i.mu.Lock()
	defer i.mu.Unlock()

	i.deployed = true
}

// pinCapturingDeployer records the stack and service selection deployments get.
type pinCapturingDeployer struct {
	*testhelpers.TestStackDeployer
	inspector *switchingInspector
	fail      bool

	mu       sync.Mutex
	pins     map[string]portainer.StackImagePin
	services []string
	prune    bool
	pull     bool
	calls    int
}

func (d *pinCapturingDeployer) record(ctx context.Context, stack *portainer.Stack, prune, pull bool) error {
	d.mu.Lock()
	d.pins = stack.ImagePins
	d.services = stackutils.SelectedServices(ctx)
	d.prune, d.pull = prune, pull
	d.calls++
	d.mu.Unlock()

	if d.fail {
		return errors.New("manifest unknown")
	}
	d.inspector.markDeployed()

	return nil
}

func (d *pinCapturingDeployer) DeployComposeStack(ctx context.Context, stack *portainer.Stack, _ *portainer.Endpoint, _ []portainer.Registry, prune, forcePullImage, _ bool) error {
	return d.record(ctx, stack, prune, forcePullImage)
}

func (d *pinCapturingDeployer) DeploySwarmStack(ctx context.Context, stack *portainer.Stack, _ *portainer.Endpoint, _ []portainer.Registry, prune, pullImage bool) error {
	return d.record(ctx, stack, prune, pullImage)
}

type rollbackTestSetup struct {
	handler   *Handler
	store     *datastore.Store
	stack     *portainer.Stack
	deployer  *pinCapturingDeployer
	inspector *switchingInspector
}

func workloadName(stack *portainer.Stack, service string) string {
	if stack.Type == portainer.DockerSwarmStack {
		return stack.Name + "_" + service
	}

	return service
}

func rollbackWorkload(stack *portainer.Stack, service, digest string) updatehistory.Workload {
	name := workloadName(stack, service)
	kind := updatehistory.KindComposeService
	if stack.Type == portainer.DockerSwarmStack {
		kind = updatehistory.KindSwarmService
	}

	return updatehistory.Workload{Key: updatehistory.StackWorkloadKey(stack.EndpointID, stack.Name, name), Name: name, Kind: kind, Image: "nginx:1.27", Digest: digest, Converged: true}
}

// setupRollback creates a stack whose service "web" was updated from digest A to B
// and now runs runningDigest. A rollback moves it to A.
func setupRollback(t *testing.T, stackType portainer.StackType, runningDigest string) *rollbackTestSetup {
	t.Helper()
	fips.InitFIPS(false)

	_, store := datastore.MustNewTestStore(t, false, true)
	fileService, err := filesystem.NewService(t.TempDir(), "")
	require.NoError(t, err)

	_, err = mockCreateUser(store)
	require.NoError(t, err)
	endpoint, err := mockCreateEndpoint(store)
	require.NoError(t, err)

	stack := &portainer.Stack{ID: 5, Name: "shop", Type: stackType, EndpointID: endpoint.ID, EntryPoint: "docker-compose.yml", Status: portainer.StackStatusActive}
	stack.ProjectPath, err = fileService.StoreStackFileFromBytes(strconv.Itoa(int(stack.ID)), stack.EntryPoint, []byte("version: '3.8'\nservices:\n  web:\n    image: nginx:1.27\n  db:\n    image: postgres:16\n"))
	require.NoError(t, err)
	require.NoError(t, store.Stack().Create(stack))
	require.NoError(t, store.ResourceControl().Create(&portainer.ResourceControl{
		ID:         1,
		ResourceID: stackutils.ResourceControlID(stack.EndpointID, stack.Name),
		Type:       portainer.StackResourceControl,
	}))

	web := workloadName(stack, "web")
	require.NoError(t, store.ImageUpdateHistory().Create(&portainer.ImageUpdateHistoryEntry{
		WorkloadKey:    updatehistory.StackWorkloadKey(stack.EndpointID, stack.Name, web),
		EnvironmentID:  stack.EndpointID,
		StackID:        stack.ID,
		StackName:      stack.Name,
		Workload:       web,
		Image:          "nginx:1.27",
		PreviousDigest: rollbackDigestA,
		DeployedDigest: rollbackDigestB,
		Trigger:        portainer.ImageUpdateTriggerSchedule,
		Outcome:        portainer.ImageUpdateOutcomeSuccess,
		StartedAt:      100,
	}))

	inspector := &switchingInspector{
		runningBefore: []updatehistory.Workload{rollbackWorkload(stack, "web", runningDigest), rollbackWorkload(stack, "db", rollbackDigestC)},
		runningAfter:  []updatehistory.Workload{rollbackWorkload(stack, "web", rollbackDigestA), rollbackWorkload(stack, "db", rollbackDigestC)},
	}
	deployer := &pinCapturingDeployer{TestStackDeployer: testhelpers.NewTestStackDeployer(), inspector: inspector}

	handler := NewHandler(testhelpers.NewTestRequestBouncer(), nil)
	handler.DataStore = store
	handler.FileService = fileService
	handler.StackDeployer = deployer
	handler.ComposeStackManager = testhelpers.NewComposeStackManager()
	handler.UpdateHistory = updatehistory.NewRecorder(store, inspector)

	return &rollbackTestSetup{handler: handler, store: store, stack: stack, deployer: deployer, inspector: inspector}
}

func (s *rollbackTestSetup) rollback(t *testing.T, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()

	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)

	return rec
}

func rollbackRequest(stackID portainer.StackID, body string) *http.Request {
	return mockCreateStackRequestWithSecurityContext(http.MethodPost, fmt.Sprintf("/stacks/%d/image_rollback", stackID), bytes.NewBufferString(body))
}

func (s *rollbackTestSetup) waitForDeployment(t *testing.T) *portainer.Stack {
	t.Helper()

	var stack *portainer.Stack
	require.Eventually(t, func() bool {
		var err error
		stack, err = s.store.Stack().Read(s.stack.ID)
		return err == nil && stack.Status != portainer.StackStatusDeploying
	}, 5*time.Second, 10*time.Millisecond)

	return stack
}

func TestStackImageRollbackPinsThePreviousDigest(t *testing.T) {
	t.Parallel()

	for name, stackType := range map[string]portainer.StackType{"compose": portainer.DockerComposeStack, "swarm": portainer.DockerSwarmStack} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := setupRollback(t, stackType, rollbackDigestB)
			require.NoError(t, s.store.NativeExtension().Create(&domain.Record{ID: 1, ImageAutomations: []domain.ImageAutomation{
				{Version: 2, Enabled: true, Mode: "automatic", IntervalMinutes: 60, EnvironmentID: int(s.stack.EndpointID), StackID: int(s.stack.ID)},
			}}))

			rec := s.rollback(t, rollbackRequest(s.stack.ID, `{}`))
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

			var resp stackImageRollbackResponse
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
			require.Len(t, resp.Targets, 1)
			require.Equal(t, "web", resp.Targets[0].Service)
			require.Equal(t, rollbackDigestA, resp.Targets[0].ToDigest)
			require.True(t, resp.SchedulePaused)
			pinned := "nginx:1.27@" + rollbackDigestA
			require.Equal(t, pinned, resp.ImagePins["web"].Image)

			stack := s.waitForDeployment(t)
			require.Equal(t, portainer.StackStatusActive, stack.Status)
			require.Equal(t, pinned, stack.ImagePins["web"].Image)
			require.Equal(t, rollbackDigestA, stack.ImagePins["web"].Digest)
			require.Equal(t, "testuser", stack.ImagePins["web"].PinnedBy)

			// The stored files are deployed with the pin, without prune or pull
			s.deployer.mu.Lock()
			require.Equal(t, 1, s.deployer.calls)
			require.Equal(t, pinned, s.deployer.pins["web"].Image)
			require.False(t, s.deployer.prune)
			require.False(t, s.deployer.pull)
			if stackType == portainer.DockerComposeStack {
				require.Equal(t, []string{"web"}, s.deployer.services, "only the rolled back service is deployed")
			} else {
				require.Empty(t, s.deployer.services)
			}
			s.deployer.mu.Unlock()

			var entries []portainer.ImageUpdateHistoryEntry
			require.Eventually(t, func() bool {
				var err error
				entries, err = s.store.ImageUpdateHistory().ReadByStack(s.stack.ID)
				return err == nil && len(entries) == 2 && entries[0].Outcome != portainer.ImageUpdateOutcomePending
			}, 5*time.Second, 10*time.Millisecond)
			require.Equal(t, portainer.ImageUpdateTriggerRollback, entries[0].Trigger)
			require.Equal(t, portainer.ImageUpdateOutcomeSuccess, entries[0].Outcome)
			require.Equal(t, rollbackDigestB, entries[0].PreviousDigest)
			require.Equal(t, rollbackDigestA, entries[0].DeployedDigest)

			record, err := s.store.NativeExtension().Read(1)
			require.NoError(t, err)
			require.Equal(t, "monitor-only", record.ImageSchedule(int(s.stack.EndpointID), int(s.stack.ID)).Mode)

			actions := map[string]bool{}
			require.Eventually(t, func() bool {
				logs, err := s.store.ActivityLog().ReadAll()
				require.NoError(t, err)
				for _, entry := range logs {
					actions[entry.Action] = true
				}
				return actions["image.update.success"]
			}, 5*time.Second, 10*time.Millisecond)
			require.True(t, actions["image.rollback.requested"])

			// A second rollback is refused: the service already runs the restored digest
			rec = s.rollback(t, rollbackRequest(s.stack.ID, `{"services":["web"]}`))
			require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), updatehistory.ReasonAlreadyRolled)
		})
	}
}

func TestStackImageRollbackRefusals(t *testing.T) {
	t.Parallel()

	t.Run("running digest does not match the recorded one", func(t *testing.T) {
		t.Parallel()

		s := setupRollback(t, portainer.DockerComposeStack, rollbackDigestC)
		rec := s.rollback(t, rollbackRequest(s.stack.ID, `{"services":["web"]}`))
		require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), updatehistory.ReasonMismatch)
	})

	t.Run("no previous digest", func(t *testing.T) {
		t.Parallel()

		s := setupRollback(t, portainer.DockerComposeStack, rollbackDigestB)
		rec := s.rollback(t, rollbackRequest(s.stack.ID, `{"services":["db"]}`))
		require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), updatehistory.ReasonNoPrevious)
	})

	t.Run("deployment in progress", func(t *testing.T) {
		t.Parallel()

		s := setupRollback(t, portainer.DockerComposeStack, rollbackDigestB)
		s.stack.Status = portainer.StackStatusDeploying
		require.NoError(t, s.store.Stack().Update(s.stack.ID, s.stack))

		rec := s.rollback(t, rollbackRequest(s.stack.ID, `{}`))
		require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	})

	for name, status := range map[string]portainer.StackStatus{"stopped stack": portainer.StackStatusInactive, "stack in error": portainer.StackStatusError} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := setupRollback(t, portainer.DockerComposeStack, rollbackDigestB)
			s.stack.Status = status
			require.NoError(t, s.store.Stack().Update(s.stack.ID, s.stack))

			rec := s.rollback(t, rollbackRequest(s.stack.ID, `{}`))
			require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), "start or redeploy the stack first")
			require.Zero(t, s.deployer.calls)
		})
	}

	t.Run("relative path stack", func(t *testing.T) {
		t.Parallel()

		s := setupRollback(t, portainer.DockerComposeStack, rollbackDigestB)
		s.stack.WorkflowID = 3
		s.stack.SupportRelativePath = true
		s.stack.FilesystemPath = "/mnt"
		require.NoError(t, s.store.Stack().Update(s.stack.ID, s.stack))

		rec := s.rollback(t, rollbackRequest(s.stack.ID, `{}`))
		require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	})

	t.Run("no update history", func(t *testing.T) {
		t.Parallel()

		s := setupRollback(t, portainer.DockerComposeStack, rollbackDigestB)
		s.handler.UpdateHistory = nil
		rec := s.rollback(t, rollbackRequest(s.stack.ID, `{}`))
		require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
	})

	t.Run("nothing was deployed or pinned", func(t *testing.T) {
		t.Parallel()

		s := setupRollback(t, portainer.DockerComposeStack, rollbackDigestC)
		s.rollback(t, rollbackRequest(s.stack.ID, `{}`))

		stack, err := s.store.Stack().Read(s.stack.ID)
		require.NoError(t, err)
		require.Empty(t, stack.ImagePins)
		require.Equal(t, portainer.StackStatusActive, stack.Status)
		require.Zero(t, s.deployer.calls)
	})
}

// A user who can only read the stack may neither roll it back nor unpin it.
func TestStackImageRollbackRequiresStackUpdateAccess(t *testing.T) {
	t.Parallel()

	s := setupRollback(t, portainer.DockerComposeStack, rollbackDigestB)
	reader := &portainer.User{ID: 2, Username: "reader", Role: portainer.StandardUserRole}
	require.NoError(t, s.store.User().Create(reader))

	resourceControl, err := s.store.ResourceControl().Read(1)
	require.NoError(t, err)
	resourceControl.UserAccesses = []portainer.UserResourceAccess{{UserID: reader.ID, AccessLevel: portainer.ReadOnlyAccessLevel}}
	require.NoError(t, s.store.ResourceControl().Update(resourceControl.ID, resourceControl))

	s.stack.ImagePins = map[string]portainer.StackImagePin{"web": {Image: "nginx:1.27@" + rollbackDigestA, Digest: rollbackDigestA}}
	require.NoError(t, s.store.Stack().Update(s.stack.ID, s.stack))

	asReader := func(method, target, body string) *http.Request {
		req := httptest.NewRequest(method, target, bytes.NewBufferString(body))
		return req.WithContext(security.StoreRestrictedRequestContext(req, &security.RestrictedRequestContext{UserID: reader.ID, User: reader}))
	}

	rec := s.rollback(t, asReader(http.MethodPost, fmt.Sprintf("/stacks/%d/image_rollback", s.stack.ID), `{}`))
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())

	rec = s.rollback(t, asReader(http.MethodDelete, fmt.Sprintf("/stacks/%d/image_pins", s.stack.ID), ""))
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())

	stack, err := s.store.Stack().Read(s.stack.ID)
	require.NoError(t, err)
	require.Len(t, stack.ImagePins, 1)
	require.Zero(t, s.deployer.calls)
}

func (s *rollbackTestSetup) withAutomaticSchedule(t *testing.T) {
	t.Helper()

	require.NoError(t, s.store.NativeExtension().Create(&domain.Record{ID: 1, ImageAutomations: []domain.ImageAutomation{
		{Version: 2, Enabled: true, Mode: "automatic", IntervalMinutes: 60, EnvironmentID: int(s.stack.EndpointID), StackID: int(s.stack.ID)},
	}}))
}

func (s *rollbackTestSetup) scheduleMode(t *testing.T) string {
	t.Helper()

	record, err := s.store.NativeExtension().Read(1)
	require.NoError(t, err)

	return record.ImageSchedule(int(s.stack.EndpointID), int(s.stack.ID)).Mode
}

func (s *rollbackTestSetup) finishedActivity(t *testing.T) imagePinActivity {
	t.Helper()

	logs, err := s.store.ActivityLog().ReadAll()
	require.NoError(t, err)
	for _, entry := range logs {
		if entry.Action == "image.rollback.finished" {
			payload, err := base64.StdEncoding.DecodeString(entry.Payload)
			require.NoError(t, err)
			var activity imagePinActivity
			require.NoError(t, json.Unmarshal(payload, &activity))
			return activity
		}
	}
	require.Fail(t, "no image.rollback.finished activity entry")

	return imagePinActivity{}
}

// A failed rollback deployment puts the previous pins back and resumes the
// schedule it paused: nothing was rolled back.
func TestFailedStackImageRollbackRestoresThePins(t *testing.T) {
	t.Parallel()

	s := setupRollback(t, portainer.DockerComposeStack, rollbackDigestB)
	s.withAutomaticSchedule(t)
	s.deployer.fail = true

	rec := s.rollback(t, rollbackRequest(s.stack.ID, `{"services":["web"]}`))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	stack := s.waitForDeployment(t)
	require.Equal(t, portainer.StackStatusError, stack.Status)
	require.Empty(t, stack.ImagePins, "nothing was rolled back, so nothing stays pinned")
	require.Equal(t, "automatic", s.scheduleMode(t))

	activity := s.finishedActivity(t)
	require.Equal(t, []string{"web"}, activity.Restored)
	require.False(t, activity.SchedulePaused)

	require.Eventually(t, func() bool {
		entries, err := s.store.ImageUpdateHistory().ReadByStack(s.stack.ID)
		return err == nil && len(entries) == 2 && entries[0].Outcome == portainer.ImageUpdateOutcomeFailed
	}, 5*time.Second, 10*time.Millisecond)
}

// A deployment that succeeded but left the service on another digest is a failed
// rollback: the stack shows the error and the pin goes.
func TestStackImageRollbackThatMissesTheDigestFails(t *testing.T) {
	t.Parallel()

	s := setupRollback(t, portainer.DockerComposeStack, rollbackDigestB)
	s.withAutomaticSchedule(t)
	s.inspector.runningAfter[0].Digest = rollbackDigestC

	rec := s.rollback(t, rollbackRequest(s.stack.ID, `{"services":["web"]}`))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	stack := s.waitForDeployment(t)
	require.Equal(t, portainer.StackStatusError, stack.Status)
	require.Contains(t, stack.DeploymentStatus[len(stack.DeploymentStatus)-1].Message, "did not bring web to the previous digest")
	require.Empty(t, stack.ImagePins)
	require.Equal(t, "automatic", s.scheduleMode(t))
}

// Services that reached their digest stay pinned when others did not; the
// schedule stays monitor-only for them.
func TestPartialStackImageRollbackKeepsThePinsOfServicesThatReachedTheirDigest(t *testing.T) {
	t.Parallel()

	s := setupRollback(t, portainer.DockerComposeStack, rollbackDigestB)
	s.withAutomaticSchedule(t)
	require.NoError(t, s.store.ImageUpdateHistory().Create(&portainer.ImageUpdateHistoryEntry{
		WorkloadKey: updatehistory.StackWorkloadKey(s.stack.EndpointID, s.stack.Name, "db"), EnvironmentID: s.stack.EndpointID, StackID: s.stack.ID,
		Workload: "db", Image: "nginx:1.27", PreviousDigest: rollbackDigestB, DeployedDigest: rollbackDigestC,
		Trigger: portainer.ImageUpdateTriggerManual, Outcome: portainer.ImageUpdateOutcomeSuccess, StartedAt: 100,
	}))
	// db stays on C after the deployment
	s.inspector.runningAfter[1].Digest = rollbackDigestC

	rec := s.rollback(t, rollbackRequest(s.stack.ID, `{"services":["web","db"]}`))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	stack := s.waitForDeployment(t)
	require.Equal(t, portainer.StackStatusError, stack.Status)
	require.Equal(t, []string{"web"}, slices.Collect(maps.Keys(stack.ImagePins)))
	require.Equal(t, "monitor-only", s.scheduleMode(t))

	activity := s.finishedActivity(t)
	require.Equal(t, []string{"web"}, activity.Services)
	require.Equal(t, []string{"db"}, activity.Restored)
	require.True(t, activity.SchedulePaused)
}

// Swarm still replacing tasks: the outcome is unknown, the pinned image was
// deployed, so the pin stays and the stack is not in error.
func TestSwarmStackImageRollbackStillConvergingKeepsThePin(t *testing.T) {
	t.Parallel()

	s := setupRollback(t, portainer.DockerSwarmStack, rollbackDigestB)
	s.inspector.runningAfter[0].Converged = false
	s.inspector.runningAfter[0].Digest = ""

	rec := s.rollback(t, rollbackRequest(s.stack.ID, `{"services":["web"]}`))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	stack := s.waitForDeployment(t)
	require.Equal(t, portainer.StackStatusActive, stack.Status)
	require.Contains(t, stack.ImagePins, "web")

	require.Eventually(t, func() bool {
		entries, err := s.store.ImageUpdateHistory().ReadByStack(s.stack.ID)
		return err == nil && len(entries) == 2 && entries[0].Outcome == portainer.ImageUpdateOutcomeUnknown
	}, 5*time.Second, 10*time.Millisecond)
}

func TestStackImagePinsClear(t *testing.T) {
	t.Parallel()

	s := setupRollback(t, portainer.DockerComposeStack, rollbackDigestB)
	s.stack.ImagePins = map[string]portainer.StackImagePin{
		"web": {Image: "nginx:1.27@" + rollbackDigestA, Digest: rollbackDigestA},
		"db":  {Image: "postgres:16@" + rollbackDigestC, Digest: rollbackDigestC},
	}
	require.NoError(t, s.store.Stack().Update(s.stack.ID, s.stack))

	unpin := func(query string) *httptest.ResponseRecorder {
		return s.rollback(t, mockCreateStackRequestWithSecurityContext(http.MethodDelete, fmt.Sprintf("/stacks/%d/image_pins%s", s.stack.ID, query), nil))
	}

	rec := unpin("?service=missing")
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())

	rec = unpin("?service=web")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp stackImagePinsResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.ImagePins, 1)
	require.Contains(t, resp.ImagePins, "db")

	rec = unpin("")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	stack, err := s.store.Stack().Read(s.stack.ID)
	require.NoError(t, err)
	require.Nil(t, stack.ImagePins)
	require.Zero(t, s.deployer.calls, "unpinning does not redeploy")

	logs, err := s.store.ActivityLog().ReadAll()
	require.NoError(t, err)
	cleared := 0
	for _, entry := range logs {
		if entry.Action == "image.pin.cleared" {
			cleared++
		}
	}
	require.Equal(t, 2, cleared)
}

// A later redeploy from the editor, with a pull, still deploys the pinned image
// and keeps the pin.
func TestRedeployOfAPinnedStackKeepsThePin(t *testing.T) {
	t.Parallel()

	s := setupRollback(t, portainer.DockerComposeStack, rollbackDigestB)
	pins := map[string]portainer.StackImagePin{"web": {Image: "nginx:1.27@" + rollbackDigestA, Digest: rollbackDigestA}}
	s.stack.ImagePins = pins
	require.NoError(t, s.store.Stack().Update(s.stack.ID, s.stack))

	body, err := json.Marshal(updateComposeStackPayload{StackFileContent: "services:\n  web:\n    image: nginx:1.28\n", RepullImageAndRedeploy: true})
	require.NoError(t, err)
	rec := s.rollback(t, mockCreateStackRequestWithSecurityContext(http.MethodPut, fmt.Sprintf("/stacks/%d", s.stack.ID), bytes.NewBuffer(body)))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	stack := s.waitForDeployment(t)
	require.Equal(t, pins, stack.ImagePins)

	s.deployer.mu.Lock()
	defer s.deployer.mu.Unlock()
	require.Equal(t, 1, s.deployer.calls)
	require.True(t, s.deployer.pull)
	require.Equal(t, pins, s.deployer.pins)
}

// What the plan was made from must not change before it is committed.
func TestStackImageRollbackRevalidatesItsPlanWhenCommitting(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(s *rollbackTestSetup){
		"an update was recorded": func(s *rollbackTestSetup) {
			require.NoError(t, s.store.ImageUpdateHistory().Create(&portainer.ImageUpdateHistoryEntry{
				WorkloadKey: updatehistory.StackWorkloadKey(s.stack.EndpointID, s.stack.Name, "web"), EnvironmentID: s.stack.EndpointID, StackID: s.stack.ID,
				Workload: "web", PreviousDigest: rollbackDigestB, DeployedDigest: rollbackDigestC, Trigger: portainer.ImageUpdateTriggerWebhook,
				Outcome: portainer.ImageUpdateOutcomeSuccess, StartedAt: 200,
			}))
		},
		"a pin was set": func(s *rollbackTestSetup) {
			stack, err := s.store.Stack().Read(s.stack.ID)
			require.NoError(t, err)
			stack.ImagePins = map[string]portainer.StackImagePin{"db": {Image: "postgres@" + rollbackDigestC, Digest: rollbackDigestC}}
			require.NoError(t, s.store.Stack().Update(stack.ID, stack))
		},
		"the stack was updated": func(s *rollbackTestSetup) {
			stack, err := s.store.Stack().Read(s.stack.ID)
			require.NoError(t, err)
			stack.UpdateDate = 300
			require.NoError(t, s.store.Stack().Update(stack.ID, stack))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := setupRollback(t, portainer.DockerComposeStack, rollbackDigestB)
			s.inspector.onRead = func() { change(s) }

			rec := s.rollback(t, rollbackRequest(s.stack.ID, `{"services":["web"]}`))
			require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), "refresh and try again")
			require.Zero(t, s.deployer.calls)
		})
	}
}

func TestStackImagePinsClearIsRefusedWhileDeploying(t *testing.T) {
	t.Parallel()

	s := setupRollback(t, portainer.DockerComposeStack, rollbackDigestB)
	s.stack.Status = portainer.StackStatusDeploying
	s.stack.ImagePins = map[string]portainer.StackImagePin{"web": {Image: "nginx:1.27@" + rollbackDigestA, Digest: rollbackDigestA}}
	require.NoError(t, s.store.Stack().Update(s.stack.ID, s.stack))

	rec := s.rollback(t, mockCreateStackRequestWithSecurityContext(http.MethodDelete, fmt.Sprintf("/stacks/%d/image_pins", s.stack.ID), nil))
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())

	stack, err := s.store.Stack().Read(s.stack.ID)
	require.NoError(t, err)
	require.Len(t, stack.ImagePins, 1)
}

// The confirmed digests must still be the ones the rollback moves between.
func TestStackImageRollbackChecksTheConfirmedDigests(t *testing.T) {
	t.Parallel()

	s := setupRollback(t, portainer.DockerComposeStack, rollbackDigestB)

	for _, body := range []string{
		fmt.Sprintf(`{"services":["web"],"expected":[{"service":"web","fromDigest":%q,"toDigest":%q}]}`, rollbackDigestC, rollbackDigestA),
		fmt.Sprintf(`{"services":["web"],"expected":[{"service":"web","toDigest":%q}]}`, rollbackDigestC),
		fmt.Sprintf(`{"services":["web"],"expected":[{"service":"db","toDigest":%q}]}`, rollbackDigestA),
	} {
		rec := s.rollback(t, rollbackRequest(s.stack.ID, body))
		require.Equal(t, http.StatusConflict, rec.Code, body)
		require.Contains(t, rec.Body.String(), "changed since the rollback was confirmed")
	}
	require.Zero(t, s.deployer.calls)

	rec := s.rollback(t, rollbackRequest(s.stack.ID, fmt.Sprintf(`{"services":["web"],"expected":[{"service":"web","fromDigest":%q,"toDigest":%q}]}`, rollbackDigestB, rollbackDigestA)))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	s.waitForDeployment(t)
}
