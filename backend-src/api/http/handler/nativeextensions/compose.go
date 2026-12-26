package nativeextensions

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"sync"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/http/handler/stacks"
	"github.com/portainer/portainer/api/http/security"
	domain "github.com/portainer/portainer/api/nativeextensions"
	"github.com/portainer/portainer/api/nativeextensions/composepolicy"
	"github.com/portainer/portainer/api/nativeextensions/delivery"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
	"github.com/portainer/portainer/pkg/libhttp/request"
	"github.com/portainer/portainer/pkg/libhttp/response"
)

// ComposeStacks is the stack handler surface extension Compose writes use.
type ComposeStacks interface {
	ResolveExtensionComposeTarget(ctx context.Context, environmentID, stackID int, name string, owner portainer.StackExtensionOwner) (stacks.ExtensionComposeTarget, *httperror.HandlerError)
	CheckExtensionResources(ctx context.Context, environmentID, stackID int, projectName string, volumes, networks []string) *httperror.HandlerError
	DeployComposeFromExtension(r *http.Request, req stacks.ExtensionComposeRequest) (int, *httperror.HandlerError)
}

type composeEnv struct {
	Name string `json:"name"`
	// Value is write-only. Omit it to keep a stored value.
	Value *string `json:"value,omitempty"`
}

type composeInput struct {
	Name             string       `json:"name"`
	StackFileContent string       `json:"stackFileContent"`
	Env              []composeEnv `json:"env"`
}

type composeVariable struct {
	Name       string `json:"name"`
	Referenced bool   `json:"referenced"`
	Stored     bool   `json:"stored"`
	Provided   bool   `json:"provided"`
}

// composePlan is the host-authored review of a Compose write. It never contains values.
type composePlan struct {
	Mode          string                `json:"mode"`
	EnvironmentID int                   `json:"environmentId"`
	StackID       int                   `json:"stackId"`
	StackName     string                `json:"stackName"`
	Version       string                `json:"version,omitempty"`
	FileDigest    string                `json:"fileDigest"`
	Summary       composepolicy.Summary `json:"summary"`
	Variables     []composeVariable     `json:"variables"`
	Missing       []string              `json:"missing"`
}

type ownedStack struct {
	ID            int    `json:"id"`
	Name          string `json:"name"`
	EnvironmentID int    `json:"environmentId"`
	Status        int    `json:"status"`
	UpdatedAt     int64  `json:"updatedAt"`
}

type ownedEnvironment struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

const (
	composeWritesPerMinute   = 6
	composeDryRunPlaceholder = "placeholder"
)

// composeWriteBudget limits Compose writes per registration, well below the
// general runtime budget, so a looping page cannot redeploy continuously.
type composeWriteBudget struct {
	mu     sync.Mutex
	writes map[int][]time.Time
}

func (b *composeWriteBudget) allow(id int, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.writes == nil {
		b.writes = map[int][]time.Time{}
	}
	recent := b.writes[id][:0]
	for _, at := range b.writes[id] {
		if now.Sub(at) < time.Minute {
			recent = append(recent, at)
		}
	}
	if len(recent) >= composeWritesPerMinute {
		b.writes[id] = recent
		return false
	}
	b.writes[id] = append(recent, now)
	return true
}

func owner(record domain.Record) portainer.StackExtensionOwner {
	return portainer.StackExtensionOwner{RegistrationID: record.ID, ExtensionID: record.Manifest.ID}
}

// ownsStack reports whether record created the stack, which must still be in environmentID.
func (h *Handler) ownsStack(record domain.Record, environmentID, stackID int) bool {
	if stackID <= 0 {
		return false
	}
	stack, err := h.DataStore.Stack().Read(portainer.StackID(stackID))
	return err == nil && int(stack.EndpointID) == environmentID && stack.ExtensionOwner != nil && *stack.ExtensionOwner == owner(record)
}

// authorizeStack accepts an explicit stack grant, or an owned-stack grant for a
// stack this registration created.
func (h *Handler) authorizeStack(record domain.Record, capability string, environmentID, stackID int) error {
	if domain.AuthorizeStackCapability(record, capability, environmentID, stackID) == nil {
		return nil
	}
	return domain.AuthorizeOwnedStack(record, capability, environmentID, h.ownsStack(record, environmentID, stackID))
}

func (h *Handler) invokeCompose(w http.ResponseWriter, r *http.Request, p invokePayload) *httperror.HandlerError {
	w.Header().Set("Cache-Control", "no-store")
	user, err := security.RetrieveRestrictedRequestContext(r)
	if err != nil || !user.IsAdmin || user.User == nil {
		return httperror.Forbidden("Administrator required", nil)
	}
	persisted, err := h.DataStore.User().Read(user.UserID)
	if err != nil || persisted.Role != portainer.AdministratorRole {
		return httperror.Forbidden("Current administrator required", nil)
	}
	id, err := request.RetrieveNumericRouteVariableValue(r, "id")
	if err != nil || id <= 0 || p.Revision <= 0 || p.PackageDigest == "" {
		return httperror.BadRequest("Invalid operation binding", nil)
	}
	record, err := h.DataStore.NativeExtension().Read(id)
	if err != nil {
		return httperror.NotFound("Extension unavailable", nil)
	}
	if record.Revision != p.Revision || record.Manifest.PackageDigest != p.PackageDigest {
		return httperror.Conflict("Extension changed; reload before continuing", nil)
	}
	if domain.Authorize(*record, "ui.native", 0) != nil {
		return httperror.Forbidden("Extension access denied", nil)
	}
	switch p.Operation {
	case "stacks.compose.owned":
		return h.listOwned(w, r, *record, int(user.UserID))
	case domain.LabelsReadCapability:
		return h.readLabels(w, r, *record, int(user.UserID), p)
	}

	if p.EnvironmentID <= 0 || p.StackID < 0 || p.Compose == nil {
		return httperror.BadRequest("Environment and Compose input required", nil)
	}
	dryRun := p.Operation == "stacks.compose.validate"
	if !dryRun {
		// Writes are planned under the lock from the approval as it is now, so
		// name, version and grant checks cannot go stale before the deployment.
		if !h.deploymentMutex.TryLock() {
			return httperror.Conflict("Another extension deployment is in progress", nil)
		}
		defer h.deploymentMutex.Unlock()
		current, err := h.DataStore.NativeExtension().Read(id)
		if err != nil || current.Revision != record.Revision || current.Manifest.PackageDigest != record.Manifest.PackageDigest || domain.Authorize(*current, "ui.native", 0) != nil {
			return httperror.Forbidden("Extension approval changed", nil)
		}
		record = current
	}
	grant := domain.Grant(*record, domain.ComposeDeployCapability, p.EnvironmentID)
	if grant == nil || domain.Authorize(*record, domain.ComposeDeployCapability, p.EnvironmentID) != nil || h.AuthorizeEnvironment == nil || h.AuthorizeEnvironment(r.Context(), int(user.UserID), p.EnvironmentID) != nil {
		return httperror.Forbidden("Extension or environment access denied", nil)
	}
	if p.StackID > 0 && (h.AuthorizeUser == nil || h.AuthorizeUser(r.Context(), int(user.UserID), p.EnvironmentID, p.StackID) != nil) {
		return httperror.Forbidden("Stack access denied", nil)
	}
	if h.ComposeStacks == nil {
		return httperror.NewError(503, "Stack adapter unavailable", nil)
	}
	// Refused writes count too, so a looping page cannot fill the Activity log.
	if !dryRun && !h.composeWrites.allow(record.ID, time.Now()) {
		w.Header().Set("Retry-After", "60")
		return httperror.NewError(http.StatusTooManyRequests, "Too many Compose deployments; wait a minute", nil)
	}
	plan, env, content, httpErr := h.planCompose(r.Context(), *record, *grant, p, dryRun)
	if httpErr != nil {
		if !dryRun {
			_ = h.auditCompose(r, *record, user.User.Username, p, plan, "refused")
		}
		return httpErr
	}
	if dryRun {
		return response.JSON(w, plan)
	}
	if len(plan.Missing) > 0 {
		return httperror.BadRequest("Values are required for: "+joinNames(plan.Missing), nil)
	}
	if p.StackID > 0 && p.Version != plan.Version {
		return httperror.Conflict("Stack changed; refresh before deploying", nil)
	}
	if err := h.auditCompose(r, *record, user.User.Username, p, plan, "requested"); err != nil {
		return httperror.InternalServerError("Cannot audit deployment request", nil)
	}
	binding := delivery.Authorization{RegistrationID: record.ID, Revision: record.Revision, PackageDigest: record.Manifest.PackageDigest, Capability: domain.ComposeDeployCapability, EnvironmentID: p.EnvironmentID, StackID: p.StackID, UserID: int(user.UserID)}
	r = r.WithContext(delivery.WithAuthorization(r.Context(), binding))
	target := stacks.ExtensionComposeTarget{EnvironmentID: p.EnvironmentID, StackID: p.StackID, ProjectName: plan.StackName, Version: plan.Version}
	stackID, httpErr := h.ComposeStacks.DeployComposeFromExtension(r, stacks.ExtensionComposeRequest{Target: target, Content: content, Env: env, Owner: owner(*record), Volumes: plan.Summary.Volumes, Networks: plan.Summary.Networks})
	plan.StackID = stackID
	if httpErr != nil {
		_ = h.auditCompose(r, *record, user.User.Username, p, plan, "failed")
		return httpErr
	}
	if err := h.auditCompose(r, *record, user.User.Username, p, plan, "accepted"); err != nil {
		return httperror.InternalServerError("Deployment accepted but outcome audit failed; refresh before retrying", nil)
	}
	return response.JSON(w, map[string]any{"accepted": true, "mode": plan.Mode, "environmentId": p.EnvironmentID, "stackId": stackID})
}

// planCompose checks the request against the extension Compose profile and the
// target stack. It returns the env set to deploy, with kept values filled in.
func (h *Handler) planCompose(ctx context.Context, record domain.Record, grant domain.Permission, p invokePayload, dryRun bool) (composePlan, []portainer.Pair, []byte, *httperror.HandlerError) {
	plan := composePlan{Mode: "create", EnvironmentID: p.EnvironmentID, StackID: p.StackID, Variables: []composeVariable{}, Missing: []string{}}
	if p.StackID > 0 {
		plan.Mode = "update"
	}
	input := p.Compose
	content := []byte(input.StackFileContent)
	digest := sha256.Sum256(content)
	plan.FileDigest = "sha256:" + hex.EncodeToString(digest[:])
	if len(input.Env) > composepolicy.MaxEnv {
		return plan, nil, nil, httperror.BadRequest("Too many variables", nil)
	}
	target, httpErr := h.ComposeStacks.ResolveExtensionComposeTarget(ctx, p.EnvironmentID, p.StackID, input.Name, owner(record))
	if httpErr != nil {
		return plan, nil, nil, httpErr
	}
	plan.StackName = target.ProjectName
	plan.Version = target.Version
	stored := map[string]string{}
	for _, pair := range target.StoredEnv {
		stored[pair.Name] = pair.Value
	}
	declared := map[string]bool{}
	values := map[string]string{}
	interpolation := map[string]string{}
	unset := []string{}
	for _, entry := range input.Env {
		if declared[entry.Name] {
			return plan, nil, nil, httperror.BadRequest("Duplicate variable "+entry.Name, nil)
		}
		declared[entry.Name] = true
		if err := composepolicy.ValidateEnvName(entry.Name); err != nil {
			return plan, nil, nil, httperror.BadRequest(err.Error(), nil)
		}
		variable := composeVariable{Name: entry.Name}
		// A stored empty value counts as unset, so the dialog asks for it.
		if stored[entry.Name] != "" {
			variable.Stored = true
		}
		switch {
		case entry.Value != nil && *entry.Value != "":
			if err := composepolicy.ValidateEnvValue(*entry.Value); err != nil {
				return plan, nil, nil, httperror.BadRequest(entry.Name+": "+err.Error(), nil)
			}
			variable.Provided = true
			values[entry.Name] = *entry.Value
		case variable.Stored:
			// A value saved through the ordinary stack editor may not fit the
			// unquoted stack.env this profile relies on.
			if err := composepolicy.ValidateEnvValue(stored[entry.Name]); err != nil {
				return plan, nil, nil, httperror.BadRequest("The stored value of "+entry.Name+" is not allowed here; send a new value", nil)
			}
			values[entry.Name] = stored[entry.Name]
		case dryRun:
			// The plan reports below which of these the file requires.
			interpolation[entry.Name] = composeDryRunPlaceholder
			unset = append(unset, entry.Name)
		default:
			// Left out of stack.env, so the file's own default applies.
			unset = append(unset, entry.Name)
		}
		if value, ok := values[entry.Name]; ok {
			interpolation[entry.Name] = value
		}
		plan.Variables = append(plan.Variables, variable)
	}
	summary, err := composepolicy.Check(ctx, content, interpolation, composepolicy.Options{ProjectName: target.ProjectName, LabelPrefixes: grant.LabelPrefixes, PublishPorts: grant.PublishPorts, Unset: unsetFor(dryRun, unset)})
	if err != nil {
		if errors.Is(err, composepolicy.ErrPolicy) {
			return plan, nil, nil, httperror.BadRequest(err.Error(), nil)
		}
		return plan, nil, nil, httperror.BadRequest("The Compose file was refused", nil)
	}
	plan.Summary = summary
	for i := range plan.Variables {
		plan.Variables[i].Referenced = slices.Contains(summary.Variables, plan.Variables[i].Name)
	}
	for _, name := range unset {
		if slices.Contains(summary.Required, name) {
			plan.Missing = append(plan.Missing, name)
		}
	}
	if httpErr := h.ComposeStacks.CheckExtensionResources(ctx, p.EnvironmentID, p.StackID, target.ProjectName, summary.Volumes, summary.Networks); httpErr != nil {
		return plan, nil, nil, httpErr
	}
	env := make([]portainer.Pair, 0, len(values))
	for _, entry := range input.Env {
		if value, ok := values[entry.Name]; ok {
			env = append(env, portainer.Pair{Name: entry.Name, Value: value})
		}
	}
	return plan, env, content, nil
}

// unsetFor leaves dry runs to the placeholder values, so a plan can list what
// is missing instead of refusing.
func unsetFor(dryRun bool, unset []string) []string {
	if dryRun {
		return nil
	}
	return unset
}

func (h *Handler) listOwned(w http.ResponseWriter, r *http.Request, record domain.Record, userID int) *httperror.HandlerError {
	environments := []int{}
	for _, grant := range record.Grants {
		if grant.Capability != domain.ComposeDeployCapability {
			continue
		}
		for _, environmentID := range grant.EnvironmentIDs {
			if domain.Authorize(record, domain.ComposeDeployCapability, environmentID) == nil && h.AuthorizeEnvironment != nil && h.AuthorizeEnvironment(r.Context(), userID, environmentID) == nil {
				environments = append(environments, environmentID)
			}
		}
	}
	if len(environments) == 0 {
		return httperror.Forbidden("Extension has no Compose deployment grant", nil)
	}
	sort.Ints(environments)
	all, err := h.DataStore.Stack().ReadAll()
	if err != nil {
		return httperror.InternalServerError("Cannot list stacks", nil)
	}
	owned := []ownedStack{}
	for _, stack := range all {
		if stack.ExtensionOwner == nil || *stack.ExtensionOwner != owner(record) || !slices.Contains(environments, int(stack.EndpointID)) {
			continue
		}
		owned = append(owned, ownedStack{ID: int(stack.ID), Name: stack.Name, EnvironmentID: int(stack.EndpointID), Status: int(stack.Status), UpdatedAt: stack.UpdateDate})
	}
	sort.Slice(owned, func(i, j int) bool { return owned[i].ID < owned[j].ID })
	// Names of the environments the user can already see, so pages can show
	// them instead of IDs. A missing environment keeps an empty name.
	named := make([]ownedEnvironment, 0, len(environments))
	for _, environmentID := range environments {
		entry := ownedEnvironment{ID: environmentID}
		if endpoint, err := h.DataStore.Endpoint().Endpoint(portainer.EndpointID(environmentID)); err == nil {
			entry.Name = endpoint.Name
		}
		named = append(named, entry)
	}
	return response.JSON(w, map[string]any{"environmentIds": environments, "environments": named, "stacks": owned})
}

func (h *Handler) readLabels(w http.ResponseWriter, r *http.Request, record domain.Record, userID int, p invokePayload) *httperror.HandlerError {
	if p.EnvironmentID <= 0 || p.StackID <= 0 {
		return httperror.BadRequest("Positive environmentId and stackId required", nil)
	}
	grant := domain.Grant(record, domain.LabelsReadCapability, p.EnvironmentID)
	if grant == nil || h.authorizeStack(record, domain.LabelsReadCapability, p.EnvironmentID, p.StackID) != nil || h.AuthorizeUser == nil || h.AuthorizeUser(r.Context(), userID, p.EnvironmentID, p.StackID) != nil {
		return httperror.Forbidden("Extension or stack access denied", nil)
	}
	if h.LabelsRead == nil {
		return httperror.NewError(503, "Label adapter unavailable", nil)
	}
	snapshot, err := h.LabelsRead(r.Context(), p.EnvironmentID, p.StackID, grant.LabelPrefixes)
	if err != nil {
		return httperror.InternalServerError("Cannot read stack labels", nil)
	}
	return response.JSON(w, snapshot)
}

func (h *Handler) auditCompose(r *http.Request, record domain.Record, username string, p invokePayload, plan composePlan, outcome string) error {
	names := []string{}
	for _, variable := range plan.Variables {
		names = append(names, variable.Name)
	}
	images := []string{}
	for _, service := range plan.Summary.Services {
		images = append(images, service.Name+"="+service.Image)
	}
	bytes, _ := json.Marshal(map[string]any{"extensionId": record.Manifest.ID, "revision": record.Revision, "packageDigest": record.Manifest.PackageDigest, "operation": p.Operation, "mode": plan.Mode, "environmentId": p.EnvironmentID, "stackId": plan.StackID, "stackName": plan.StackName, "fileDigest": plan.FileDigest, "variables": names, "images": images, "outcome": outcome})
	return h.DataStore.ActivityLog().Create(&portainer.ActivityLog{Timestamp: time.Now().Unix(), Username: username, Action: "extension.compose." + outcome, Context: "native-extensions", Payload: base64.StdEncoding.EncodeToString(bytes)})
}

func joinNames(names []string) string {
	result := ""
	for i, name := range names {
		if i > 0 {
			result += ", "
		}
		result += name
	}
	return result
}
