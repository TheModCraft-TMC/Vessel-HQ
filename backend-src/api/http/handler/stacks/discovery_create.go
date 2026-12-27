package stacks

import (
	"context"
	"errors"
	"fmt"
	"slices"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/dataservices/source"
	"github.com/portainer/portainer/api/gitops/discovery"
	"github.com/portainer/portainer/api/http/security"
	"github.com/portainer/portainer/api/internal/authorization"
	"github.com/portainer/portainer/api/internal/snapshot"
	"github.com/portainer/portainer/api/stacks/deployhistory"
	"github.com/portainer/portainer/api/stacks/stackbuilders"
	"github.com/portainer/portainer/api/stacks/stackutils"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
)

var _ discovery.StackCreator = (*Handler)(nil)

// CreateDiscoveredStack creates and deploys the stack of a folder that repository discovery
// found. The stack belongs to an administrator: the source's owner when that is one, otherwise
// the first administrator. Only administrators can see it until access is given.
func (handler *Handler) CreateDiscoveredStack(ctx context.Context, request discovery.StackRequest) (portainer.StackID, error) {
	user, err := handler.discoveryUser(request.SourceID)
	if err != nil {
		return 0, err
	}

	memberships, err := handler.DataStore.TeamMembership().TeamMembershipsByUserID(user.ID)
	if err != nil {
		return 0, fmt.Errorf("unable to read team memberships: %w", err)
	}

	securityContext := &security.RestrictedRequestContext{
		IsAdmin:         true,
		UserID:          user.ID,
		User:            user,
		UserMemberships: memberships,
	}

	ctx = deployhistory.WithAttempt(ctx, handler.DeployHistory, deployhistory.Attempt{
		Action:  portainer.StackDeploymentActionCreate,
		Trigger: request.Trigger,
		Actor:   deployhistory.System,
	})

	payload := stackbuilders.StackPayload{
		Name:            request.Name,
		StackName:       request.Name,
		ComposeFile:     request.EntryPoint,
		ManifestFile:    request.EntryPoint,
		AdditionalFiles: request.AdditionalFiles,
		Namespace:       request.Namespace,
		RepositoryConfigPayload: stackbuilders.RepositoryConfigPayload{
			SourceID:      request.SourceID,
			ReferenceName: request.ReferenceName,
		},
	}

	var (
		stack   *portainer.Stack
		httpErr *httperror.HandlerError
	)

	switch request.Workload {
	case discovery.WorkloadKubernetes:
		if err := handler.checkDiscoveredStackName(request.Endpoint, request.Name, false, false); err != nil {
			return 0, err
		}

		payload.ComposeFile = ""
		builder := stackbuilders.CreateKubernetesStackGitBuilder(handler.DataStore, handler.FileService, handler.GitService, handler.SourceScheduler, handler.StackDeployer, handler.KubernetesDeployer, user)
		stack, httpErr = stackbuilders.BuildAndDeploy(ctx, handler.DataStore, builder, &payload, request.Endpoint, user.ID)
	case discovery.WorkloadDocker:
		payload.ManifestFile = ""
		payload.Name = handler.ComposeStackManager.NormalizeStackName(request.Name)

		swarmID, swarm, err := handler.discoverySwarmID(request.Endpoint)
		if err != nil {
			return 0, err
		}

		if err := handler.checkDiscoveredStackName(request.Endpoint, payload.Name, true, swarm); err != nil {
			return 0, err
		}

		if swarm {
			payload.SwarmID = swarmID
			builder := stackbuilders.CreateSwarmStackGitBuilder(securityContext, handler.DataStore, handler.FileService, handler.GitService, handler.SourceScheduler, handler.StackDeployer)
			stack, httpErr = stackbuilders.BuildAndAsyncDeploy(ctx, handler.DataStore, builder, &payload, request.Endpoint, user.ID)
		} else {
			builder := stackbuilders.CreateComposeStackGitBuilder(securityContext, handler.DataStore, handler.FileService, handler.GitService, handler.SourceScheduler, handler.StackDeployer)
			stack, httpErr = stackbuilders.BuildAndAsyncDeploy(ctx, handler.DataStore, builder, &payload, request.Endpoint, user.ID)
		}
	default:
		return 0, fmt.Errorf("unsupported workload %q", request.Workload)
	}

	if httpErr != nil {
		var stackID portainer.StackID
		if stack != nil {
			stackID = stack.ID
		}

		return stackID, discoveryError(httpErr)
	}

	if stack.Type == portainer.KubernetesStack {
		return stack.ID, nil
	}

	resourceControl := authorization.NewAdministratorsOnlyResourceControl(stackutils.ResourceControlID(stack.EndpointID, stack.Name), portainer.StackResourceControl)
	if err := handler.DataStore.UpdateTx(func(tx dataservices.DataStoreTx) error {
		return tx.ResourceControl().Create(resourceControl)
	}); err != nil {
		return stack.ID, fmt.Errorf("the stack was created, but its access could not be saved: %w", err)
	}

	return stack.ID, nil
}

// discoveryUser returns the administrator that discovered stacks belong to
func (handler *Handler) discoveryUser(sourceID portainer.SourceID) (*portainer.User, error) {
	admins, err := handler.DataStore.User().UsersByRole(portainer.AdministratorRole)
	if err != nil {
		return nil, fmt.Errorf("unable to read administrators: %w", err)
	}

	if len(admins) == 0 {
		return nil, errors.New("there is no administrator to own the stack")
	}

	slices.SortFunc(admins, func(a, b portainer.User) int { return int(a.ID) - int(b.ID) })

	var ownerID portainer.UserID
	if err := handler.DataStore.ViewTx(func(tx dataservices.DataStoreTx) error {
		src, err := tx.Source().Read(source.InsecureNewAdminContext(), sourceID)
		if err != nil {
			return err
		}
		ownerID = src.OwnerID

		return nil
	}); err != nil {
		return nil, fmt.Errorf("unable to read the source: %w", err)
	}

	for i := range admins {
		if admins[i].ID == ownerID {
			return &admins[i], nil
		}
	}

	return &admins[0], nil
}

// discoverySwarmID returns the Swarm cluster of a Docker environment, from its snapshot
func (handler *Handler) discoverySwarmID(endpoint *portainer.Endpoint) (string, bool, error) {
	stored, err := handler.DataStore.Snapshot().Read(endpoint.ID)
	if dataservices.IsErrObjectNotFound(err) {
		return "", false, errors.New("the environment has no snapshot yet; check that it is up and try again with the next commit")
	} else if err != nil {
		return "", false, fmt.Errorf("unable to read the environment snapshot: %w", err)
	}

	if stored.Docker == nil {
		return "", false, errors.New("the environment has no Docker snapshot yet; check that it is up and try again with the next commit")
	}

	if !stored.Docker.Swarm {
		return "", false, nil
	}

	swarmID, err := snapshot.FetchDockerID(*stored.Docker)
	if err != nil {
		return "", false, err
	}

	return swarmID, true, nil
}

// checkDiscoveredStackName refuses a name that a stack or, for Docker, a project of the
// environment already uses. Discovery never takes over or replaces a stack.
func (handler *Handler) checkDiscoveredStackName(endpoint *portainer.Endpoint, name string, docker, swarm bool) error {
	if name == "" {
		return errors.New("the folder gives no usable stack name")
	}

	var (
		unique bool
		err    error
	)
	if docker {
		unique, err = handler.checkUniqueStackNameInDocker(endpoint, name, 0, swarm)
	} else {
		unique, err = handler.checkUniqueStackName(endpoint, name, 0)
	}
	if err != nil {
		return fmt.Errorf("unable to check the stack name %q: %w", name, err)
	}

	if !unique {
		return fmt.Errorf("a stack named %q already exists in the environment %q", name, endpoint.Name)
	}

	return nil
}

func discoveryError(httpErr *httperror.HandlerError) error {
	if httpErr.Err != nil {
		return fmt.Errorf("%s: %w", httpErr.Message, httpErr.Err)
	}

	return errors.New(httpErr.Message)
}
