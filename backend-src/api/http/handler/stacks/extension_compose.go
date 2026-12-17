package stacks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"slices"
	"strconv"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/gorilla/mux"
	"github.com/moby/moby/client"
	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/filesystem"
	"github.com/portainer/portainer/api/http/security"
	"github.com/portainer/portainer/api/logs"
	"github.com/portainer/portainer/api/nativeextensions/delivery"
	"github.com/portainer/portainer/api/stacks/deployhistory"
	"github.com/portainer/portainer/api/stacks/stackbuilders"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
)

// ExtensionComposeTarget describes where an extension Compose write would land.
// StoredEnv never leaves the host.
type ExtensionComposeTarget struct {
	EnvironmentID int
	StackID       int
	// ProjectName is the normalized stack name, which is also the Compose project.
	ProjectName string
	Version     string
	StoredEnv   []portainer.Pair
}

// ExtensionComposeRequest is a validated extension Compose write.
type ExtensionComposeRequest struct {
	Target  ExtensionComposeTarget
	Content []byte
	Env     []portainer.Pair
	Owner   portainer.StackExtensionOwner
	// Volumes and Networks are the Docker names the file declares. They are
	// claimed for the stack before it deploys.
	Volumes  []string
	Networks []string
}

// ResolveExtensionComposeTarget checks that a create would not collide with any
// stack or Docker project, or that an update targets a file-based Compose stack
// the extension owns. It never cleans up or replaces another stack.
func (h *Handler) ResolveExtensionComposeTarget(ctx context.Context, environmentID, stackID int, name string, owner portainer.StackExtensionOwner) (ExtensionComposeTarget, *httperror.HandlerError) {
	target := ExtensionComposeTarget{EnvironmentID: environmentID, StackID: stackID}
	endpoint, err := h.DataStore.Endpoint().Endpoint(portainer.EndpointID(environmentID))
	if err != nil {
		return target, httperror.NotFound("Environment unavailable", nil)
	}
	if stackID == 0 {
		target.ProjectName = h.ComposeStackManager.NormalizeStackName(name)
		if target.ProjectName == "" {
			return target, httperror.BadRequest("A stack name is required", nil)
		}
		stacks, err := h.DataStore.Stack().StacksByName(target.ProjectName)
		if err != nil {
			return target, httperror.InternalServerError("Unable to check stack names", nil)
		}
		for _, stack := range stacks {
			if stack.EndpointID == endpoint.ID {
				return target, httperror.Conflict("A stack with this name already exists in the environment", nil)
			}
		}
		unique, err := h.checkUniqueStackNameInDocker(endpoint, target.ProjectName, 0, false)
		if err != nil {
			return target, httperror.InternalServerError("Unable to check Docker projects", nil)
		}
		if !unique {
			return target, httperror.Conflict("A Docker project with this name already exists in the environment", nil)
		}
		return target, nil
	}

	stack, err := h.DataStore.Stack().Read(portainer.StackID(stackID))
	if err != nil {
		return target, httperror.NotFound("Stack unavailable", nil)
	}
	if int(stack.EndpointID) != environmentID || stack.Type != portainer.DockerComposeStack {
		return target, httperror.Forbidden("Stack scope denied", nil)
	}
	if stack.ExtensionOwner == nil || *stack.ExtensionOwner != owner {
		return target, httperror.Forbidden("The extension did not create this stack", nil)
	}
	if stack.WorkflowID != 0 || len(stack.SecretMappings) > 0 || len(stack.AdditionalFiles) > 0 {
		return target, httperror.Conflict("The stack was changed to use Git, secret mappings or extra files; edit it in Vessel instead", nil)
	}
	// Vessel adds a .env file next to the stack file to its environment, which
	// would decide what unset variables become.
	if stack.ProjectPath == "" {
		return target, httperror.Conflict("The stack has no project folder; edit it in Vessel instead", nil)
	}
	if _, err := os.Stat(filesystem.JoinPaths(stack.ProjectPath, path.Dir(stack.EntryPoint), ".env")); err == nil {
		return target, httperror.Conflict("The stack folder holds a .env file; edit the stack in Vessel instead", nil)
	} else if !errors.Is(err, os.ErrNotExist) {
		return target, httperror.InternalServerError("Cannot check the stack folder", nil)
	}
	if stack.Status == portainer.StackStatusDeploying {
		return target, httperror.Conflict("Stack deployment already in progress", nil)
	}
	review, err := delivery.Read(ctx, h.DataStore, environmentID, stackID)
	if err != nil {
		return target, httperror.InternalServerError("Cannot verify stack review", nil)
	}
	target.ProjectName = stack.Name
	target.Version = review.Version
	target.StoredEnv = stack.Env
	return target, nil
}

// CheckExtensionResources keeps an extension stack to its own Docker volumes
// and networks. A name another extension stack claimed is refused, which also
// covers deployments still starting. A volume or network that already exists in
// Docker may only be reused by the stack that claimed it, so a stack cannot
// mount data or join a network left by another project, even one of the same
// name that was deleted. stackID is 0 for a new stack.
func (h *Handler) CheckExtensionResources(ctx context.Context, environmentID, stackID int, projectName string, volumes, networks []string) *httperror.HandlerError {
	if len(volumes) == 0 && len(networks) == 0 {
		return nil
	}
	stacks, err := h.DataStore.Stack().ReadAll()
	if err != nil {
		return httperror.InternalServerError("Unable to check stack resources", nil)
	}
	own := portainer.StackExtensionResources{}
	claimedVolumes, claimedNetworks := map[string]bool{}, map[string]bool{}
	for _, stack := range stacks {
		if int(stack.EndpointID) != environmentID || stack.ExtensionResources == nil {
			continue
		}
		if int(stack.ID) == stackID {
			own = *stack.ExtensionResources
			continue
		}
		for _, name := range stack.ExtensionResources.Volumes {
			claimedVolumes[name] = true
		}
		for _, name := range stack.ExtensionResources.Networks {
			claimedNetworks[name] = true
		}
	}
	for _, name := range volumes {
		if claimedVolumes[name] {
			return httperror.Conflict("Volume "+name+" is used by another extension stack", nil)
		}
	}
	for _, name := range networks {
		if claimedNetworks[name] {
			return httperror.Conflict("Network "+name+" is used by another extension stack", nil)
		}
	}
	if h.DockerClientFactory == nil {
		return nil
	}
	endpoint, err := h.DataStore.Endpoint().Endpoint(portainer.EndpointID(environmentID))
	if err != nil {
		return httperror.NotFound("Environment unavailable", nil)
	}
	cli, err := h.DockerClientFactory.CreateClient(endpoint, "", nil)
	if err != nil {
		return httperror.InternalServerError("Unable to reach the environment", nil)
	}
	defer logs.CloseAndLogErr(cli)
	for _, name := range volumes {
		volume, err := cli.VolumeInspect(ctx, name, client.VolumeInspectOptions{})
		if cerrdefs.IsNotFound(err) {
			continue
		}
		if err != nil {
			return httperror.InternalServerError("Unable to inspect volumes", nil)
		}
		// A volume left by a deleted stack of the same name may hold someone
		// else's data, so the project label alone is not enough.
		if !slices.Contains(own.Volumes, name) || volume.Volume.Labels["com.docker.compose.project"] != projectName {
			return httperror.Conflict("Volume "+name+" already exists and this stack did not create it; remove it or use another name", nil)
		}
	}
	// Compose reuses a network of the same name, whoever created it.
	for _, name := range networks {
		network, err := cli.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
		if cerrdefs.IsNotFound(err) {
			continue
		}
		if err != nil {
			return httperror.InternalServerError("Unable to inspect networks", nil)
		}
		if !slices.Contains(own.Networks, name) || network.Network.Labels["com.docker.compose.project"] != projectName {
			return httperror.Conflict("Network "+name+" already exists and this stack did not create it", nil)
		}
	}
	return nil
}

// DeployComposeFromExtension creates or rewrites a Compose stack from content the
// extension API has already checked against the extension Compose profile. The
// normal stack builder and update handler deploy it.
func (h *Handler) DeployComposeFromExtension(r *http.Request, req ExtensionComposeRequest) (int, *httperror.HandlerError) {
	user, err := security.RetrieveRestrictedRequestContext(r)
	if err != nil || !user.IsAdmin {
		return 0, httperror.Forbidden("Administrator required", nil)
	}
	sink := &discardResponse{header: http.Header{}}
	if req.Target.StackID == 0 {
		endpoint, err := h.DataStore.Endpoint().Endpoint(portainer.EndpointID(req.Target.EnvironmentID))
		if err != nil {
			return 0, httperror.NotFound("Environment unavailable", nil)
		}
		owner := req.Owner
		resources := portainer.StackExtensionResources{Volumes: slices.Clone(req.Volumes), Networks: slices.Clone(req.Networks)}
		payload := stackbuilders.StackPayload{Name: req.Target.ProjectName, StackFileContent: req.Content, Env: req.Env, ExtensionOwner: &owner, ExtensionResources: &resources}
		builder := stackbuilders.CreateComposeStackFileBuilder(user, h.DataStore, h.FileService, h.StackDeployer)
		// The deployment history records it as an extension create, like stackCreate does for users.
		ctx := deployhistory.WithAttempt(r.Context(), h.DeployHistory, h.requestAttempt(r, portainer.StackDeploymentActionCreate))
		stack, httpErr := stackbuilders.BuildAndAsyncDeploy(ctx, h.DataStore, builder, &payload, endpoint, user.UserID)
		if httpErr != nil {
			return 0, httperror.NewError(httpErr.StatusCode, "Stack was not created", nil)
		}
		if httpErr := h.decorateStackResponse(sink, stack, user.UserID); httpErr != nil {
			return int(stack.ID), httperror.InternalServerError("Stack created, but its access control was not saved", nil)
		}
		return int(stack.ID), nil
	}

	body, err := json.Marshal(updateComposeStackPayload{StackFileContent: string(req.Content), Env: req.Env, Prune: false})
	if err != nil {
		return 0, httperror.InternalServerError("Cannot prepare deployment", nil)
	}
	ctx := context.WithValue(r.Context(), extensionReviewKey{}, req.Target.Version)
	ctx = context.WithValue(ctx, extensionClaimKey{}, portainer.StackExtensionResources{Volumes: req.Volumes, Networks: req.Networks})
	request := r.Clone(ctx)
	request.Method = http.MethodPut
	request.URL.Path = "/stacks/" + strconv.Itoa(req.Target.StackID)
	request.URL.RawQuery = "endpointId=" + strconv.Itoa(req.Target.EnvironmentID)
	request.Body = io.NopCloser(bytes.NewReader(body))
	request.ContentLength = int64(len(body))
	request.Header = request.Header.Clone()
	request.Header.Set("Content-Type", "application/json")
	request = mux.SetURLVars(request, map[string]string{"id": strconv.Itoa(req.Target.StackID)})
	if httpErr := h.stackUpdate(sink, request); httpErr != nil {
		return req.Target.StackID, httperror.NewError(httpErr.StatusCode, "Stack update was not accepted; refresh before retrying", nil)
	}
	if sink.status >= 400 {
		return req.Target.StackID, httperror.NewError(sink.status, "Stack update was not accepted", nil)
	}
	return req.Target.StackID, nil
}

// extensionClaimKey carries the volume and network names an extension update
// declares into the stack update, which records them in its own transaction.
type extensionClaimKey struct{}

// addExtensionClaims records the names an extension update declared on the
// stack. The update handler calls it in the transaction that saves the stack,
// after its review and authorization checks, so a refused or failed update
// records nothing.
func addExtensionClaims(r *http.Request, stack *portainer.Stack) {
	claim, ok := r.Context().Value(extensionClaimKey{}).(portainer.StackExtensionResources)
	if !ok {
		return
	}
	resources := portainer.StackExtensionResources{}
	if stack.ExtensionResources != nil {
		resources = *stack.ExtensionResources
	}
	resources.Volumes = union(resources.Volumes, claim.Volumes)
	resources.Networks = union(resources.Networks, claim.Networks)
	stack.ExtensionResources = &resources
}

func union(a, b []string) []string {
	result := slices.Clone(a)
	for _, name := range b {
		if !slices.Contains(result, name) {
			result = append(result, name)
		}
	}
	slices.Sort(result)
	return result
}

// discardResponse keeps stack handler responses, which contain deployment
// inputs, away from extension code.
type discardResponse struct {
	header http.Header
	status int
}

func (d *discardResponse) Header() http.Header { return d.header }
func (d *discardResponse) Write(b []byte) (int, error) {
	if d.status == 0 {
		d.status = http.StatusOK
	}
	return len(b), nil
}
func (d *discardResponse) WriteHeader(status int) { d.status = status }
