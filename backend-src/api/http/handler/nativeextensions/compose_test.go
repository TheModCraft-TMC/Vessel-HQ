package nativeextensions

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/apikey"
	"github.com/portainer/portainer/api/datastore"
	"github.com/portainer/portainer/api/http/handler/stacks"
	"github.com/portainer/portainer/api/http/security"
	"github.com/portainer/portainer/api/jwt"
	domain "github.com/portainer/portainer/api/nativeextensions"
	"github.com/portainer/portainer/api/nativeextensions/delivery"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
	"github.com/stretchr/testify/require"
)

type fakeComposeStacks struct {
	stored    []portainer.Pair
	version   string
	deployed  []stacks.ExtensionComposeRequest
	conflict  bool
	volumeErr bool
	creates   []bool
}

func (f *fakeComposeStacks) ResolveExtensionComposeTarget(_ context.Context, env, stack int, name string, owner portainer.StackExtensionOwner) (stacks.ExtensionComposeTarget, *httperror.HandlerError) {
	if stack == 0 {
		if f.conflict {
			return stacks.ExtensionComposeTarget{}, httperror.Conflict("A stack with this name already exists in the environment", nil)
		}
		return stacks.ExtensionComposeTarget{EnvironmentID: env, ProjectName: name}, nil
	}
	return stacks.ExtensionComposeTarget{EnvironmentID: env, StackID: stack, ProjectName: "shop", Version: f.version, StoredEnv: f.stored}, nil
}

func (f *fakeComposeStacks) CheckExtensionResources(_ context.Context, _, stackID int, _ string, _, _ []string) *httperror.HandlerError {
	create := stackID == 0
	f.creates = append(f.creates, create)
	if f.volumeErr {
		return httperror.Conflict("Volume belongs to another project", nil)
	}
	return nil
}

func (f *fakeComposeStacks) DeployComposeFromExtension(r *http.Request, req stacks.ExtensionComposeRequest) (int, *httperror.HandlerError) {
	binding, ok := delivery.AuthorizationFrom(r.Context())
	if !ok || binding.Capability != domain.ComposeDeployCapability {
		return 0, httperror.Forbidden("missing binding", nil)
	}
	f.deployed = append(f.deployed, req)
	if req.Target.StackID == 0 {
		return 7, nil
	}
	return req.Target.StackID, nil
}

const composeFile = `services:
  web:
    image: ghcr.io/example/web@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
    expose:
      - '3000'
    environment:
      SESSION_SECRET: '${SESSION_SECRET:?required}'
    labels:
      example.release.version: '1.0.0'
`

func composeHarness(t *testing.T, permissions []domain.Permission) (*Handler, *fakeComposeStacks, func(string, invokePayload) *httptest.ResponseRecorder, string, string, domain.Record) {
	t.Helper()
	_, store := datastore.MustNewTestStore(t, true, false)
	admin := &portainer.User{Username: "admin", Role: portainer.AdministratorRole}
	reader := &portainer.User{Username: "reader", Role: portainer.StandardUserRole}
	require.NoError(t, store.User().Create(admin))
	require.NoError(t, store.User().Create(reader))
	auth, err := jwt.NewService("1h", store)
	require.NoError(t, err)
	token, _, err := auth.GenerateToken(&portainer.TokenData{ID: admin.ID, Role: admin.Role})
	require.NoError(t, err)
	readerToken, _, err := auth.GenerateToken(&portainer.TokenData{ID: reader.ID, Role: reader.Role})
	require.NoError(t, err)
	record := domain.Record{Revision: 1, Status: "approved", TrustedNativeUI: true, Grants: permissions, Manifest: domain.Manifest{ID: "org.example.release", Name: "Release", Version: "1", APIVersion: "v1", PackageDigest: "sha256:" + strings.Repeat("b", 64), Permissions: permissions}}
	require.NoError(t, store.NativeExtension().Create(&record))
	h := NewHandler(security.NewRequestBouncer(t.Context(), store, auth, apikey.NewAPIKeyService(nil, nil)))
	h.DataStore = store
	fake := &fakeComposeStacks{version: "review"}
	h.ComposeStacks = fake
	h.AuthorizeEnvironment = func(_ context.Context, _ int, env int) error {
		if env != 1 {
			return domain.ErrDenied
		}
		return nil
	}
	h.AuthorizeUser = func(context.Context, int, int, int) error { return nil }
	call := func(token string, p invokePayload) *httptest.ResponseRecorder {
		body, _ := json.Marshal(p)
		r := httptest.NewRequest("POST", "/native-extensions/1/invoke", bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	return h, fake, call, token, readerToken, record
}

func strptr(value string) *string { return &value }

func TestComposeDeployCreatesAndUpdatesOwnedStacks(t *testing.T) {
	permissions := []domain.Permission{{Capability: "ui.native"}, {Capability: domain.ComposeDeployCapability, EnvironmentIDs: []int{1}, LabelPrefixes: []string{"example."}}}
	h, fake, call, token, readerToken, record := composeHarness(t, permissions)
	base := invokePayload{Revision: 1, PackageDigest: record.Manifest.PackageDigest, EnvironmentID: 1, Operation: "stacks.compose.validate", Compose: &composeInput{Name: "shop", StackFileContent: composeFile, Env: []composeEnv{{Name: "SESSION_SECRET"}}}}

	require.Equal(t, 403, call(readerToken, base).Code, "standard users cannot use Compose operations")

	dry := call(token, base)
	require.Equal(t, 200, dry.Code, dry.Body.String())
	var plan composePlan
	require.NoError(t, json.Unmarshal(dry.Body.Bytes(), &plan))
	require.Equal(t, "create", plan.Mode)
	require.Equal(t, []string{"SESSION_SECRET"}, plan.Missing)
	require.Len(t, plan.Summary.Services, 1)
	require.Empty(t, fake.deployed, "a dry run never deploys")

	deploy := base
	deploy.Operation = domain.ComposeDeployCapability
	require.Equal(t, 400, call(token, deploy).Code, "missing values block deployment")

	deploy.Compose = &composeInput{Name: "shop", StackFileContent: composeFile, Env: []composeEnv{{Name: "SESSION_SECRET", Value: strptr("Zq9secret")}}}
	created := call(token, deploy)
	require.Equal(t, 200, created.Code, created.Body.String())
	require.Contains(t, created.Body.String(), `"stackId":7`)
	require.NotContains(t, created.Body.String(), "Zq9secret")
	require.Len(t, fake.deployed, 1)
	require.Equal(t, portainer.StackExtensionOwner{RegistrationID: record.ID, ExtensionID: record.Manifest.ID}, fake.deployed[0].Owner)
	require.Equal(t, []portainer.Pair{{Name: "SESSION_SECRET", Value: "Zq9secret"}}, fake.deployed[0].Env)

	// An update keeps the stored value when none is sent, and needs the review version.
	fake.stored = []portainer.Pair{{Name: "SESSION_SECRET", Value: "kept"}}
	update := base
	update.Operation = domain.ComposeDeployCapability
	update.StackID = 7
	update.Version = "stale"
	require.Equal(t, 409, call(token, update).Code)
	update.Version = "review"
	updated := call(token, update)
	require.Equal(t, 200, updated.Code, updated.Body.String())
	require.Equal(t, []portainer.Pair{{Name: "SESSION_SECRET", Value: "kept"}}, fake.deployed[1].Env)
	require.True(t, fake.creates[0], "a new stack refuses every existing volume")
	require.False(t, fake.creates[len(fake.creates)-1], "an update may reuse its own volumes")

	// A stored empty value is missing, not kept.
	fake.stored = []portainer.Pair{{Name: "SESSION_SECRET", Value: ""}}
	dryUpdate := update
	dryUpdate.Operation = "stacks.compose.validate"
	emptyPlan := call(token, dryUpdate)
	require.Equal(t, 200, emptyPlan.Code, emptyPlan.Body.String())
	require.Contains(t, emptyPlan.Body.String(), `"missing":["SESSION_SECRET"]`)

	// A stored value that does not fit stack.env is never written back.
	fake.stored = []portainer.Pair{{Name: "SESSION_SECRET", Value: "a\nCOMPOSE_FILE=/etc/x"}}
	require.Equal(t, 400, call(token, update).Code)
	require.Len(t, fake.deployed, 2)

	logs, err := h.DataStore.ActivityLog().ReadAll()
	require.NoError(t, err)
	found := false
	for _, entry := range logs {
		payload, _ := base64.StdEncoding.DecodeString(entry.Payload)
		require.NotContains(t, string(payload), "Zq9secret")
		require.NotContains(t, string(payload), "kept")
		if entry.Action == "extension.compose.accepted" {
			found = true
		}
	}
	require.True(t, found, "accepted writes are audited")
}

func TestComposeOptionalVariablesStayUnset(t *testing.T) {
	permissions := []domain.Permission{{Capability: "ui.native"}, {Capability: domain.ComposeDeployCapability, EnvironmentIDs: []int{1}, LabelPrefixes: []string{"example."}}}
	_, fake, call, token, _, record := composeHarness(t, permissions)
	file := strings.Replace(composeFile, "    labels:", "      LOG_LEVEL: '${LOG_LEVEL:-info}'\n    labels:", 1)
	p := invokePayload{Revision: 1, PackageDigest: record.Manifest.PackageDigest, EnvironmentID: 1, Operation: "stacks.compose.validate", Compose: &composeInput{Name: "shop", StackFileContent: file, Env: []composeEnv{{Name: "SESSION_SECRET"}, {Name: "LOG_LEVEL"}}}}

	dry := call(token, p)
	require.Equal(t, 200, dry.Code, dry.Body.String())
	var plan composePlan
	require.NoError(t, json.Unmarshal(dry.Body.Bytes(), &plan))
	require.Equal(t, []string{"SESSION_SECRET"}, plan.Missing, "a variable with a default is not missing")
	require.Equal(t, []string{"SESSION_SECRET"}, plan.Summary.Required)

	p.Operation = domain.ComposeDeployCapability
	refused := call(token, p)
	require.Equal(t, 400, refused.Code)
	require.Contains(t, refused.Body.String(), "SESSION_SECRET", "the refusal names the missing variable")

	p.Compose.Env = []composeEnv{{Name: "SESSION_SECRET", Value: strptr("Zq9secret")}, {Name: "LOG_LEVEL"}}
	created := call(token, p)
	require.Equal(t, 200, created.Code, created.Body.String())
	require.Equal(t, []portainer.Pair{{Name: "SESSION_SECRET", Value: "Zq9secret"}}, fake.deployed[0].Env, "an unset optional variable is left out of stack.env")
}

func TestComposeDeployRefusals(t *testing.T) {
	permissions := []domain.Permission{{Capability: "ui.native"}, {Capability: domain.ComposeDeployCapability, EnvironmentIDs: []int{1}, LabelPrefixes: []string{"example."}}}
	_, fake, call, token, _, record := composeHarness(t, permissions)
	payload := func(content string, env ...composeEnv) invokePayload {
		return invokePayload{Revision: 1, PackageDigest: record.Manifest.PackageDigest, EnvironmentID: 1, Operation: domain.ComposeDeployCapability, Compose: &composeInput{Name: "shop", StackFileContent: content, Env: env}}
	}
	secret := composeEnv{Name: "SESSION_SECRET", Value: strptr("Zq9secret")}

	privileged := strings.Replace(composeFile, "    expose:", "    privileged: true\n    expose:", 1)
	require.Equal(t, 400, call(token, payload(privileged, secret)).Code)

	other := payload(composeFile, secret)
	other.EnvironmentID = 2
	require.Equal(t, 403, call(token, other).Code, "environment outside the grant")

	require.Equal(t, 400, call(token, payload(composeFile, composeEnv{Name: "COMPOSE_PROFILES", Value: strptr("x")}, secret)).Code)
	require.Equal(t, 400, call(token, payload(composeFile, composeEnv{Name: "SESSION_SECRET", Value: strptr("a\nCOMPOSE_FILE=/etc/x")})).Code)

	fake.conflict = true
	require.Equal(t, 409, call(token, payload(composeFile, secret)).Code, "name collisions never replace a stack")
	fake.conflict = false
	fake.volumeErr = true
	require.Equal(t, 409, call(token, payload(composeFile, secret)).Code, "foreign volumes are refused")
	require.Empty(t, fake.deployed)
}

func TestComposeRefusalsCountAgainstTheWriteBudget(t *testing.T) {
	permissions := []domain.Permission{{Capability: "ui.native"}, {Capability: domain.ComposeDeployCapability, EnvironmentIDs: []int{1}, LabelPrefixes: []string{"example."}}}
	h, _, call, token, _, record := composeHarness(t, permissions)
	privileged := strings.Replace(composeFile, "    expose:", "    privileged: true\n    expose:", 1)
	p := invokePayload{Revision: 1, PackageDigest: record.Manifest.PackageDigest, EnvironmentID: 1, Operation: domain.ComposeDeployCapability, Compose: &composeInput{Name: "shop", StackFileContent: privileged, Env: []composeEnv{{Name: "SESSION_SECRET", Value: strptr("Zq9secret")}}}}
	for range 6 {
		require.Equal(t, 400, call(token, p).Code)
	}
	limited := call(token, p)
	require.Equal(t, 429, limited.Code)
	require.Equal(t, "60", limited.Header().Get("Retry-After"))

	logs, err := h.DataStore.ActivityLog().ReadAll()
	require.NoError(t, err)
	refused := 0
	for _, entry := range logs {
		if entry.Action == "extension.compose.refused" {
			refused++
		}
	}
	require.Equal(t, 6, refused, "calls over the budget are not logged")
}

func TestComposeDeployUsesTheCurrentGrant(t *testing.T) {
	permissions := []domain.Permission{{Capability: "ui.native"}, {Capability: domain.ComposeDeployCapability, EnvironmentIDs: []int{1}, LabelPrefixes: []string{"example."}}}
	h, fake, call, token, _, record := composeHarness(t, permissions)
	// Approval narrowed without a new revision: label prefixes removed.
	stored, err := h.DataStore.NativeExtension().Read(record.ID)
	require.NoError(t, err)
	stored.Grants = []domain.Permission{{Capability: "ui.native"}, {Capability: domain.ComposeDeployCapability, EnvironmentIDs: []int{1}}}
	require.NoError(t, h.DataStore.NativeExtension().Update(stored.ID, stored))
	p := invokePayload{Revision: 1, PackageDigest: record.Manifest.PackageDigest, EnvironmentID: 1, Operation: domain.ComposeDeployCapability, Compose: &composeInput{Name: "shop", StackFileContent: composeFile, Env: []composeEnv{{Name: "SESSION_SECRET", Value: strptr("Zq9secret")}}}}
	require.Equal(t, 400, call(token, p).Code, "labels outside the current grant are refused")
	require.Empty(t, fake.deployed)
}

func TestComposeDeployRequiresGrant(t *testing.T) {
	permissions := []domain.Permission{{Capability: "ui.native"}, {Capability: "stacks.delivery.read", EnvironmentIDs: []int{1}, StackIDs: []int{2}}}
	_, fake, call, token, _, record := composeHarness(t, permissions)
	p := invokePayload{Revision: 1, PackageDigest: record.Manifest.PackageDigest, EnvironmentID: 1, Operation: domain.ComposeDeployCapability, Compose: &composeInput{Name: "shop", StackFileContent: composeFile}}
	require.Equal(t, 403, call(token, p).Code)
	p.Operation = "stacks.compose.owned"
	require.Equal(t, 403, call(token, p).Code)
	require.Empty(t, fake.deployed)
}

func TestOwnedStackReads(t *testing.T) {
	permissions := []domain.Permission{{Capability: "ui.native"}, {Capability: domain.ComposeDeployCapability, EnvironmentIDs: []int{1}}, {Capability: domain.LabelsReadCapability, EnvironmentIDs: []int{1}, OwnedStacks: true, LabelPrefixes: []string{"example."}}}
	h, _, call, token, _, record := composeHarness(t, permissions)
	require.NoError(t, h.DataStore.Stack().Create(&portainer.Stack{ID: 7, Name: "shop", EndpointID: 1, Type: portainer.DockerComposeStack, ExtensionOwner: &portainer.StackExtensionOwner{RegistrationID: record.ID, ExtensionID: record.Manifest.ID}}))
	require.NoError(t, h.DataStore.Stack().Create(&portainer.Stack{ID: 8, Name: "other", EndpointID: 1, Type: portainer.DockerComposeStack}))
	var prefixes []string
	h.LabelsRead = func(_ context.Context, env, stack int, p []string) (delivery.LabelSnapshot, error) {
		prefixes = p
		return delivery.LabelSnapshot{EnvironmentID: env, StackID: stack, Workloads: []delivery.WorkloadLabels{}}, nil
	}
	p := invokePayload{Revision: 1, PackageDigest: record.Manifest.PackageDigest, EnvironmentID: 1, StackID: 7, Operation: domain.LabelsReadCapability}
	require.Equal(t, 200, call(token, p).Code)
	require.Equal(t, []string{"example."}, prefixes)
	p.StackID = 8
	require.Equal(t, 403, call(token, p).Code, "stacks the extension did not create stay out of scope")

	list := call(token, invokePayload{Revision: 1, PackageDigest: record.Manifest.PackageDigest, Operation: "stacks.compose.owned"})
	require.Equal(t, 200, list.Code, list.Body.String())
	require.Contains(t, list.Body.String(), `"name":"shop"`)
	require.NotContains(t, list.Body.String(), `"name":"other"`)
}

func TestOwnedStacksWithAnyEnvironmentRequest(t *testing.T) {
	permissions := []domain.Permission{{Capability: "ui.native"}, {Capability: domain.ComposeDeployCapability, EnvironmentIDs: []int{1}}}
	h, _, call, token, _, record := composeHarness(t, permissions)
	stored, err := h.DataStore.NativeExtension().Read(record.ID)
	require.NoError(t, err)
	// The manifest leaves the environments to the administrator, who approved 1.
	stored.Manifest.Permissions = []domain.Permission{{Capability: "ui.native"}, {Capability: domain.ComposeDeployCapability, AnyEnvironment: true}}
	require.NoError(t, h.DataStore.NativeExtension().Update(stored.ID, stored))
	require.NoError(t, h.DataStore.Endpoint().Create(&portainer.Endpoint{ID: 1, Name: "builders"}))

	list := call(token, invokePayload{Revision: 1, PackageDigest: record.Manifest.PackageDigest, Operation: "stacks.compose.owned"})
	require.Equal(t, 200, list.Code, list.Body.String())
	require.Contains(t, list.Body.String(), `"environmentIds":[1]`)
	require.Contains(t, list.Body.String(), `"environments":[{"id":1,"name":"builders"}]`)
}
