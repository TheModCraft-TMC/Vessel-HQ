package images

import (
	"cmp"
	"net/http"
	"slices"
	"strings"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/swarm"
	"github.com/moby/moby/client"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	dockerconsts "github.com/portainer/portainer/api/docker/consts"
	"github.com/portainer/portainer/api/http/handler/docker/utils"
	"github.com/portainer/portainer/api/http/middlewares"
	"github.com/portainer/portainer/api/http/security"
	"github.com/portainer/portainer/api/uac"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
	"github.com/portainer/portainer/pkg/libhttp/response"
)

const (
	composeServiceLabel = "com.docker.compose.service"
	swarmServiceLabel   = "com.docker.swarm.service.name"
)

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
	// Vessel stack identifier; 0 when the stack is not managed by Vessel
	StackID portainer.StackID `json:"stackId,omitempty"`
	// Compose services of the stack that use the image
	Services []string `json:"services,omitempty"`
}

// ImageUsageResponse lists the workloads that use one image.
type ImageUsageResponse struct {
	ImageID string `json:"imageId" validate:"required"`
	// Workloads the current user can access
	Workloads []ImageWorkload `json:"workloads" validate:"required"`
	// Number of workloads using the image that the current user cannot access
	HiddenCount int `json:"hiddenCount" validate:"required"`
}

type usageCandidate struct {
	imageID         string
	workload        ImageWorkload
	resourceControl func() (*portainer.ResourceControl, error)
}

// @id dockerImagesUsage
// @summary List the workloads that use each image
// @description Lists the containers, Compose stacks and Swarm services of the environment per image ID.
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
	containers, err := cli.ContainerList(r.Context(), client.ContainerListOptions{All: true})
	if err != nil {
		return httperror.InternalServerError("Unable to retrieve Docker containers", err)
	}

	var result []ImageUsageResponse
	err = handler.store.ViewTx(func(tx dataservices.DataStoreTx) error {
		user, err := tx.User().Read(securityContext.UserID)
		if err != nil {
			return httperror.InternalServerError("Unable to retrieve user", err)
		}
		stacks, err := tx.Stack().ReadAll()
		if err != nil {
			return httperror.InternalServerError("Unable to retrieve stacks", err)
		}
		showStacks := securityContext.IsAdmin || endpoint.SecuritySettings.AllowStackManagementForRegularUsers
		candidates := usageCandidates(tx, endpoint.ID, containers.Items, stacks, showStacks)
		visible, err := uac.FilterByResourceControl(candidates, user, securityContext.UserMemberships,
			func(c *usageCandidate) (*portainer.ResourceControl, error) { return c.resourceControl() })
		if err != nil {
			return httperror.InternalServerError("Unable to filter workloads by access", err)
		}
		result = groupUsage(candidates, visible)
		return nil
	})

	return response.TxResponse(w, result, err)
}

// usageCandidates groups containers into workloads: Swarm task containers into their service,
// Compose containers into their stack and the rest as standalone containers.
func usageCandidates(tx dataservices.DataStoreTx, endpointID portainer.EndpointID, containers []container.Summary, stacks []portainer.Stack, showStacks bool) []*usageCandidate {
	stackGetter := uac.StackResourceControlGetter(tx, endpointID)
	externalStackGetter := uac.ExternalStackResourceControlGetter(tx, endpointID)
	serviceGetter := uac.ServiceResourceControlGetter(tx, endpointID)
	containerGetter := uac.ContainerResourceControlGetter(tx, endpointID)

	byKey := map[string]*usageCandidate{}
	var candidates []*usageCandidate
	add := func(key string, candidate *usageCandidate) *usageCandidate {
		if existing, ok := byKey[key]; ok {
			return existing
		}
		byKey[key] = candidate
		candidates = append(candidates, candidate)
		return candidate
	}

	for _, c := range containers {
		if c.ImageID == "" {
			continue
		}
		labels := c.Labels
		if serviceID := labels[dockerconsts.SwarmServiceIDLabel]; serviceID != "" {
			service := swarm.Service{ID: serviceID}
			if namespace := labels[dockerconsts.SwarmStackNameLabel]; namespace != "" {
				service.Spec.Labels = map[string]string{dockerconsts.SwarmStackNameLabel: namespace}
			}
			add(strings.Join([]string{c.ImageID, "service", serviceID}, "\x00"), &usageCandidate{
				imageID:         c.ImageID,
				workload:        ImageWorkload{Type: ImageWorkloadService, ID: serviceID, Name: cmp.Or(labels[swarmServiceLabel], serviceID)},
				resourceControl: func() (*portainer.ResourceControl, error) { return serviceGetter(service) },
			})
			continue
		}

		if stackName := labels[dockerconsts.ComposeStackNameLabel]; stackName != "" && showStacks && labels[dockerconsts.HideStackLabel] == "" {
			stack := findComposeStack(stacks, endpointID, stackName)
			candidate := add(strings.Join([]string{c.ImageID, "stack", stackName}, "\x00"), &usageCandidate{
				imageID:  c.ImageID,
				workload: ImageWorkload{Type: ImageWorkloadStack, Name: stackName},
				resourceControl: func() (*portainer.ResourceControl, error) {
					if stack != nil {
						return stackGetter(*stack)
					}
					return externalStackGetter(uac.ExternalStack{Labels: labels})
				},
			})
			if stack != nil {
				candidate.workload.StackID = stack.ID
			}
			if service := labels[composeServiceLabel]; service != "" && !slices.Contains(candidate.workload.Services, service) {
				candidate.workload.Services = append(candidate.workload.Services, service)
			}
			continue
		}

		add(strings.Join([]string{c.ImageID, "container", c.ID}, "\x00"), &usageCandidate{
			imageID:         c.ImageID,
			workload:        ImageWorkload{Type: ImageWorkloadContainer, ID: c.ID, Name: containerName(c)},
			resourceControl: func() (*portainer.ResourceControl, error) { return containerGetter(c) },
		})
	}

	return candidates
}

func groupUsage(candidates, visible []*usageCandidate) []ImageUsageResponse {
	accessible := make(map[*usageCandidate]bool, len(visible))
	for _, c := range visible {
		accessible[c] = true
	}
	byImage := map[string]*ImageUsageResponse{}
	var ordered []string
	for _, c := range candidates {
		usage, ok := byImage[c.imageID]
		if !ok {
			usage = &ImageUsageResponse{ImageID: c.imageID, Workloads: []ImageWorkload{}}
			byImage[c.imageID] = usage
			ordered = append(ordered, c.imageID)
		}
		if accessible[c] {
			slices.Sort(c.workload.Services)
			usage.Workloads = append(usage.Workloads, c.workload)
		} else {
			usage.HiddenCount++
		}
	}

	result := make([]ImageUsageResponse, 0, len(ordered))
	for _, imageID := range ordered {
		usage := byImage[imageID]
		slices.SortFunc(usage.Workloads, func(a, b ImageWorkload) int {
			return cmp.Or(cmp.Compare(a.Type, b.Type), cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
		})
		result = append(result, *usage)
	}
	slices.SortFunc(result, func(a, b ImageUsageResponse) int { return cmp.Compare(a.ImageID, b.ImageID) })

	return result
}

func findComposeStack(stacks []portainer.Stack, endpointID portainer.EndpointID, name string) *portainer.Stack {
	for i := range stacks {
		if stacks[i].EndpointID == endpointID && stacks[i].Type == portainer.DockerComposeStack && stacks[i].Name == name {
			return &stacks[i]
		}
	}
	return nil
}

func containerName(c container.Summary) string {
	for _, name := range c.Names {
		if name = strings.TrimPrefix(name, "/"); name != "" {
			return name
		}
	}
	return c.ID
}
