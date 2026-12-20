package images

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/swarm"
	"github.com/moby/moby/client"
	"go.podman.io/image/v5/docker/reference"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	dockerclient "github.com/portainer/portainer/api/docker/client"
	dockerconsts "github.com/portainer/portainer/api/docker/consts"
	"github.com/portainer/portainer/api/http/handler/docker/utils"
	"github.com/portainer/portainer/api/http/middlewares"
	"github.com/portainer/portainer/api/http/security"
	"github.com/portainer/portainer/api/internal/authorization"
	"github.com/portainer/portainer/api/stacks/stackutils"
	"github.com/portainer/portainer/api/uac"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
	"github.com/portainer/portainer/pkg/libhttp/response"
)

const composeServiceLabel = "com.docker.compose.service"

type ImageWorkloadType string

const (
	ImageWorkloadContainer ImageWorkloadType = "container"
	ImageWorkloadStack     ImageWorkloadType = "stack"
	ImageWorkloadService   ImageWorkloadType = "service"
)

// ImageWorkload is a container, Compose stack or Swarm service that runs an image.
type ImageWorkload struct {
	Type ImageWorkloadType `json:"type" enums:"container,stack,service" validate:"required"`
	// Container or Swarm service identifier; empty for stacks
	ID   string `json:"id,omitempty"`
	Name string `json:"name" validate:"required"`
	// Agent node running the container
	NodeName string `json:"nodeName,omitempty"`
	// Vessel stack identifier; 0 when the stack is not managed by Vessel
	StackID portainer.StackID `json:"stackId,omitempty"`
	// Type of the Vessel stack; 0 when the stack is not managed by Vessel
	StackType portainer.StackType `json:"stackType,omitempty"`
	// Compose services of the stack that use the image and that the user can access
	Services []string `json:"services,omitempty"`
}

// ImageUsageResponse lists the workloads that use one image on one node.
type ImageUsageResponse struct {
	ImageID string `json:"imageId" validate:"required"`
	// Agent node hosting the image; empty outside Agent environments
	NodeName string `json:"nodeName,omitempty"`
	// Workloads the current user can access
	Workloads []ImageWorkload `json:"workloads" validate:"required"`
	// Number of workloads (containers for stacks not managed by Vessel) using the image that the current user cannot access
	HiddenCount int `json:"hiddenCount" validate:"required"`
}

type usageKey struct {
	imageID  string
	nodeName string
}

type nodeImage struct {
	usageKey
	repoTags    []string
	repoDigests []string
}

// usageSource is the environment state the usage is computed from.
type usageSource struct {
	endpointID     portainer.EndpointID
	containers     []container.Summary
	containerNodes map[string]string
	// services and images are only loaded on Swarm managers
	services   []swarm.Service
	images     []nodeImage
	stacks     []portainer.Stack
	showStacks bool
}

// @id dockerImagesUsage
// @summary List the workloads that use each image
// @description Lists the containers, Compose stacks and Swarm services of the environment per image ID and Agent node.
// @description Workloads the user cannot access are only counted. Images without workloads are omitted.
// @description **Access policy**: authenticated user with access to the Docker environment
// @tags docker
// @security jwt
// @param environmentId path int true "Environment identifier"
// @produce json
// @success 200 {array} ImageUsageResponse
// @failure 400 "Bad request"
// @failure 403 "Forbidden"
// @failure 500 "Internal server error"
// @router /docker/{environmentId}/images/usage [get]
func (handler *Handler) imagesUsage(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	securityContext, err := security.RetrieveRestrictedRequestContext(r)
	if err != nil {
		return httperror.InternalServerError("Unable to retrieve user details from request context", err)
	}
	endpoint, err := middlewares.FetchEndpoint(r)
	if err != nil {
		return httperror.InternalServerError("Unable to retrieve environment", err)
	}
	cli, httpErr := utils.GetClient(r, handler.dockerClientFactory)
	if httpErr != nil {
		return httpErr
	}
	defer func() { _ = cli.Close() }()

	source, err := loadUsageSource(r.Context(), cli)
	if err != nil {
		return httperror.InternalServerError("Unable to retrieve Docker workloads", err)
	}
	source.endpointID = endpoint.ID

	var result []ImageUsageResponse
	err = handler.store.ViewTx(func(tx dataservices.DataStoreTx) error {
		settings, err := tx.Settings().Settings()
		if err != nil {
			return httperror.InternalServerError("Unable to retrieve settings", err)
		}
		source.containers = withoutBlackListedLabels(source.containers, settings.BlackListedLabels)
		if source.stacks, err = tx.Stack().ReadAll(); err != nil {
			return httperror.InternalServerError("Unable to retrieve stacks", err)
		}
		source.showStacks = securityContext.IsAdmin || endpoint.SecuritySettings.AllowStackManagementForRegularUsers

		access := usageAccess{isAdmin: securityContext.IsAdmin}
		if !securityContext.IsAdmin {
			resourceControls, err := tx.ResourceControl().ReadAll()
			if err != nil {
				return httperror.InternalServerError("Unable to retrieve resource controls", err)
			}
			access = newUsageAccess(tx, endpoint.ID, securityContext, resourceControls)
		}

		result, err = collectUsage(source, access)
		if err != nil {
			return httperror.InternalServerError("Unable to filter workloads by access", err)
		}
		return nil
	})

	return response.TxResponse(w, result, err)
}

func loadUsageSource(ctx context.Context, cli *client.Client) (usageSource, error) {
	source := usageSource{containerNodes: map[string]string{}}
	containers, err := cli.ContainerList(context.WithValue(ctx, dockerclient.ContainerNodeNamesCtxKey{}, source.containerNodes), client.ContainerListOptions{All: true})
	if err != nil {
		return source, err
	}
	source.containers = containers.Items

	info, err := cli.Info(ctx, client.InfoOptions{})
	if err != nil {
		return source, err
	}
	if !info.Info.Swarm.ControlAvailable || info.Info.Swarm.NodeID == "" {
		return source, nil
	}

	services, err := cli.ServiceList(ctx, client.ServiceListOptions{})
	if err != nil {
		return source, err
	}
	source.services = services.Items

	imageNodes := map[string]string{}
	images, err := cli.ImageList(context.WithValue(ctx, dockerclient.NodeNamesCtxKey{}, imageNodes), client.ImageListOptions{})
	if err != nil {
		return source, err
	}
	for i, image := range images.Items {
		source.images = append(source.images, nodeImage{
			// see imagesList for how node names are matched to the list order
			usageKey:    usageKey{imageID: image.ID, nodeName: imageNodes[fmt.Sprintf("%s-%d", image.ID, i)]},
			repoTags:    image.RepoTags,
			repoDigests: image.RepoDigests,
		})
	}

	return source, nil
}

// withoutBlackListedLabels applies the global "hidden containers" setting, like the Docker proxy does.
func withoutBlackListedLabels(containers []container.Summary, blackList []portainer.Pair) []container.Summary {
	return slices.DeleteFunc(containers, func(c container.Summary) bool {
		return slices.ContainsFunc(blackList, func(label portainer.Pair) bool {
			value, ok := c.Labels[label.Name]
			return ok && value == label.Value
		})
	})
}

type accessCheck func(portainer.UserID, []portainer.TeamID, *portainer.ResourceControl) bool

type usageAccess struct {
	isAdmin     bool
	userID      portainer.UserID
	teamIDs     []portainer.TeamID
	containerRC func(container.Summary) (*portainer.ResourceControl, error)
	serviceRC   func(swarm.Service) (*portainer.ResourceControl, error)
	stackRC     func(portainer.Stack) (*portainer.ResourceControl, error)
}

func newUsageAccess(tx dataservices.DataStoreTx, endpointID portainer.EndpointID, securityContext *security.RestrictedRequestContext, resourceControls []portainer.ResourceControl) usageAccess {
	indexed := indexedAccessTx{DataStoreTx: tx, resourceControls: newResourceControlIndex(resourceControls)}
	return usageAccess{
		userID:      securityContext.UserID,
		teamIDs:     authorization.TeamIDs(securityContext.UserMemberships),
		containerRC: uac.ContainerResourceControlGetter(indexed, endpointID),
		serviceRC:   uac.ServiceResourceControlGetter(indexed, endpointID),
		stackRC:     uac.StackResourceControlGetter(indexed, endpointID),
	}
}

func (a usageAccess) allows(canUse accessCheck, resourceControl func() (*portainer.ResourceControl, error)) (bool, error) {
	if a.isAdmin {
		return true, nil
	}
	rc, err := resourceControl()
	if err != nil {
		return false, err
	}
	return canUse(a.userID, a.teamIDs, rc), nil
}

// resourceControlIndex answers resource control lookups from one ReadAll instead of a scan per lookup.
type resourceControlIndex struct {
	byResource    map[resourceControlKey]*portainer.ResourceControl
	bySubResource map[string]*portainer.ResourceControl
}

type resourceControlKey struct {
	resourceID   string
	resourceType portainer.ResourceControlType
}

func newResourceControlIndex(resourceControls []portainer.ResourceControl) resourceControlIndex {
	index := resourceControlIndex{
		byResource:    make(map[resourceControlKey]*portainer.ResourceControl, len(resourceControls)),
		bySubResource: map[string]*portainer.ResourceControl{},
	}
	for i := range resourceControls {
		rc := &resourceControls[i]
		key := resourceControlKey{rc.ResourceID, rc.Type}
		if _, ok := index.byResource[key]; !ok {
			index.byResource[key] = rc
		}
		for _, id := range rc.SubResourceIDs {
			if _, ok := index.bySubResource[id]; !ok {
				index.bySubResource[id] = rc
			}
		}
	}
	return index
}

func (index resourceControlIndex) ResourceControlByResourceIDAndType(resourceID string, resourceType portainer.ResourceControlType) (*portainer.ResourceControl, error) {
	if rc, ok := index.byResource[resourceControlKey{resourceID, resourceType}]; ok {
		return rc, nil
	}
	return index.bySubResource[resourceID], nil
}

// indexedAccessTx serves the uac resource control getters from a resourceControlIndex.
type indexedAccessTx struct {
	dataservices.DataStoreTx
	resourceControls resourceControlIndex
}

func (tx indexedAccessTx) ResourceControl() resourceControlIndex {
	return tx.resourceControls
}

// usageCollector deduplicates workloads per image and node.
type usageCollector struct {
	entries map[usageKey]*ImageUsageResponse
	// workload identity -> visible workload, nil when hidden
	seen map[usageKey]map[string]*ImageWorkload
}

func (c *usageCollector) visible(key usageKey, identity string, workload ImageWorkload) *ImageWorkload {
	seen := c.seenFor(key)
	if existing, ok := seen[identity]; ok && existing != nil {
		return existing
	}
	seen[identity] = &workload
	return &workload
}

func (c *usageCollector) hidden(key usageKey, identity string) {
	seen := c.seenFor(key)
	if _, ok := seen[identity]; !ok {
		seen[identity] = nil
		c.entries[key].HiddenCount++
	}
}

func (c *usageCollector) seenFor(key usageKey) map[string]*ImageWorkload {
	if _, ok := c.entries[key]; !ok {
		c.entries[key] = &ImageUsageResponse{ImageID: key.imageID, NodeName: key.nodeName, Workloads: []ImageWorkload{}}
		c.seen[key] = map[string]*ImageWorkload{}
	}
	return c.seen[key]
}

// collectUsage groups workloads per image and node: running Swarm tasks and service specs into
// their service, Compose containers into their stack and the rest as standalone containers.
func collectUsage(source usageSource, access usageAccess) ([]ImageUsageResponse, error) {
	collector := usageCollector{entries: map[usageKey]*ImageUsageResponse{}, seen: map[usageKey]map[string]*ImageWorkload{}}
	stacksByName := map[string]*portainer.Stack{}
	for i := range source.stacks {
		if stack := &source.stacks[i]; stack.EndpointID == source.endpointID {
			stacksByName[stackutils.NormalizeStackName(stack.Name)] = stack
		}
	}
	stackVisible := map[portainer.StackID]bool{}
	serviceKeys := map[string][]usageKey{}

	for _, c := range source.containers {
		if c.ImageID == "" {
			continue
		}
		key := usageKey{imageID: c.ImageID, nodeName: source.containerNodes[c.ID]}
		labels := c.Labels

		if serviceID := labels[dockerconsts.SwarmServiceIDLabel]; serviceID != "" && source.services != nil {
			// Stopped tasks of an earlier rollout do not make the service use their image.
			if c.State == container.StateRunning && !slices.Contains(serviceKeys[serviceID], key) {
				serviceKeys[serviceID] = append(serviceKeys[serviceID], key)
			}
			continue
		}

		containerRC := func() (*portainer.ResourceControl, error) { return access.containerRC(c) }
		project := labels[dockerconsts.ComposeStackNameLabel]
		if project != "" && source.showStacks && labels[dockerconsts.HideStackLabel] == "" {
			name := stackutils.NormalizeStackName(project)
			identity := "stack\x00" + name
			var workload *ImageWorkload
			if stack := stacksByName[name]; stack != nil {
				visible, ok := stackVisible[stack.ID]
				if !ok {
					var err error
					visible, err = access.allows(authorization.UserCanReadResource, func() (*portainer.ResourceControl, error) { return access.stackRC(*stack) })
					if err != nil {
						return nil, err
					}
					stackVisible[stack.ID] = visible
				}
				if !visible {
					collector.hidden(key, identity)
					continue
				}
				workload = collector.visible(key, identity, ImageWorkload{Type: ImageWorkloadStack, Name: stack.Name, StackID: stack.ID, StackType: stack.Type})
			} else {
				// Stacks not managed by Vessel have no resource control of their own: check each container.
				visible, err := access.allows(authorization.UserCanAccessResource, containerRC)
				if err != nil {
					return nil, err
				}
				if !visible {
					collector.hidden(key, "container\x00"+c.ID)
					continue
				}
				workload = collector.visible(key, identity, ImageWorkload{Type: ImageWorkloadStack, Name: project})
			}
			if service := labels[composeServiceLabel]; service != "" && !slices.Contains(workload.Services, service) {
				workload.Services = append(workload.Services, service)
			}
			continue
		}

		identity := "container\x00" + c.ID
		visible, err := access.allows(authorization.UserCanAccessResource, containerRC)
		if err != nil {
			return nil, err
		}
		if !visible {
			collector.hidden(key, identity)
			continue
		}
		collector.visible(key, identity, ImageWorkload{Type: ImageWorkloadContainer, ID: c.ID, Name: containerName(c), NodeName: key.nodeName})
	}

	for _, service := range source.services {
		keys := serviceKeys[service.ID]
		if spec := service.Spec.TaskTemplate.ContainerSpec; spec != nil {
			for _, key := range specImageKeys(spec.Image, source.images) {
				if !slices.Contains(keys, key) {
					keys = append(keys, key)
				}
			}
		}
		if len(keys) == 0 {
			continue
		}
		visible, err := access.allows(authorization.UserCanAccessResource, func() (*portainer.ResourceControl, error) { return access.serviceRC(service) })
		if err != nil {
			return nil, err
		}
		identity := "service\x00" + service.ID
		for _, key := range keys {
			if visible {
				collector.visible(key, identity, ImageWorkload{Type: ImageWorkloadService, ID: service.ID, Name: cmp.Or(service.Spec.Name, service.ID)})
			} else {
				collector.hidden(key, identity)
			}
		}
	}

	return collector.result(), nil
}

func (c *usageCollector) result() []ImageUsageResponse {
	result := make([]ImageUsageResponse, 0, len(c.entries))
	for key, entry := range c.entries {
		for _, workload := range c.seen[key] {
			if workload != nil {
				slices.Sort(workload.Services)
				entry.Workloads = append(entry.Workloads, *workload)
			}
		}
		slices.SortFunc(entry.Workloads, func(a, b ImageWorkload) int {
			return cmp.Or(cmp.Compare(a.Type, b.Type), cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
		})
		result = append(result, *entry)
	}
	slices.SortFunc(result, func(a, b ImageUsageResponse) int {
		return cmp.Or(cmp.Compare(a.ImageID, b.ImageID), cmp.Compare(a.NodeName, b.NodeName))
	})
	return result
}

// specImageKeys returns the local images a service spec refers to: by digest when the spec is
// pinned (as Swarm does on deploy), by tag otherwise.
func specImageKeys(image string, images []nodeImage) []usageKey {
	ref, err := reference.ParseNormalizedNamed(image)
	if err != nil {
		return nil
	}
	pinned, isPinned := ref.(reference.Canonical)
	tagged := reference.TagNameOnly(ref).String()

	var keys []usageKey
	for _, img := range images {
		matches := func(raw string) bool {
			local, err := reference.ParseNormalizedNamed(raw)
			if err != nil {
				return false
			}
			if isPinned {
				canonical, ok := local.(reference.Canonical)
				return ok && canonical.Name() == pinned.Name() && canonical.Digest() == pinned.Digest()
			}
			return local.String() == tagged
		}
		candidates := img.repoTags
		if isPinned {
			candidates = img.repoDigests
		}
		if slices.ContainsFunc(candidates, matches) {
			keys = append(keys, img.usageKey)
		}
	}
	return keys
}

func containerName(c container.Summary) string {
	for _, name := range c.Names {
		if len(name) > 1 && name[0] == '/' {
			return name[1:]
		}
		if name != "" {
			return name
		}
	}
	return c.ID
}
