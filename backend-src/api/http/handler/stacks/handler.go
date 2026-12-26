package stacks

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/moby/moby/client"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	dockerclient "github.com/portainer/portainer/api/docker/client"
	"github.com/portainer/portainer/api/docker/consts"
	"github.com/portainer/portainer/api/gitops/scheduling"
	"github.com/portainer/portainer/api/gitops/secretsync"
	"github.com/portainer/portainer/api/gitops/workflows"
	httperrors "github.com/portainer/portainer/api/http/errors"
	"github.com/portainer/portainer/api/http/security"
	"github.com/portainer/portainer/api/internal/authorization"
	"github.com/portainer/portainer/api/internal/endpointutils"
	"github.com/portainer/portainer/api/kubernetes/cli"
	"github.com/portainer/portainer/api/logs"
	"github.com/portainer/portainer/api/stacks/deployhistory"
	"github.com/portainer/portainer/api/stacks/deployments"
	"github.com/portainer/portainer/api/stacks/stackutils"
	"github.com/portainer/portainer/api/stacks/teardown"
	"github.com/portainer/portainer/api/stacks/updatehistory"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"

	"github.com/gorilla/mux"
	"github.com/pkg/errors"
)

// Handler is the HTTP handler used to handle stack operations.
type Handler struct {
	stackCreationMutex *sync.Mutex
	stackDeletionMutex *sync.Mutex
	requestBouncer     security.BouncerService
	*mux.Router
	DataStore               dataservices.DataStore
	DockerClientFactory     *dockerclient.ClientFactory
	FileService             portainer.FileService
	GitService              portainer.GitService
	SwarmStackManager       portainer.SwarmStackManager
	ComposeStackManager     portainer.ComposeStackManager
	KubernetesDeployer      portainer.KubernetesDeployer
	KubernetesClientFactory *cli.ClientFactory
	SourceScheduler         *scheduling.SourceScheduler
	StackDeployer           deployments.StackDeployer
	// UpdateHistory records image update history for Compose and Swarm deployments; nil disables it
	UpdateHistory *updatehistory.Recorder
	// DeployHistory records one entry per stack deployment attempt; nil disables it
	DeployHistory *deployhistory.Recorder
	// SecretSync checks stacks' Vault secret mappings in the background; nil disables its endpoints
	SecretSync      *secretsync.Reconciler
	teardownService teardown.Service
}

func stackExistsError(name string) *httperror.HandlerError {
	msg := fmt.Sprintf("A stack with the normalized name '%s' already exists", name)
	err := errors.New(msg)
	return httperror.Conflict(msg, err)
}

// NewHandler creates a handler to manage stack operations.
func NewHandler(bouncer security.BouncerService, teardownService teardown.Service) *Handler {
	h := &Handler{
		Router:             mux.NewRouter(),
		stackCreationMutex: &sync.Mutex{},
		stackDeletionMutex: &sync.Mutex{},
		requestBouncer:     bouncer,
		teardownService:    teardownService,
	}

	h.Handle("/stacks/create/{type}/{method}",
		bouncer.AuthenticatedAccess(httperror.LoggerHandler(h.stackCreate))).Methods(http.MethodPost)
	h.Handle("/stacks",
		bouncer.AuthenticatedAccess(httperror.LoggerHandler(h.stackList))).Methods(http.MethodGet)
	h.Handle("/stacks/{id}",
		bouncer.AuthenticatedAccess(httperror.LoggerHandler(h.stackInspect))).Methods(http.MethodGet)
	h.Handle("/stacks/{id}/images_status",
		bouncer.AuthenticatedAccess(httperror.LoggerHandler(h.stackImagesStatus))).Methods(http.MethodGet)
	h.Handle("/stacks/{id}/image_update_history",
		bouncer.AuthenticatedAccess(httperror.LoggerHandler(h.stackImageUpdateHistory))).Methods(http.MethodGet)
	h.Handle("/stacks/{id}/secret_sync",
		bouncer.AuthenticatedAccess(httperror.LoggerHandler(h.stackSecretSyncStatus))).Methods(http.MethodGet)
	h.Handle("/stacks/{id}/secret_sync",
		bouncer.AuthenticatedAccess(httperror.LoggerHandler(h.stackSecretSyncNow))).Methods(http.MethodPost)
	h.Handle("/stacks/{id}/deployment_history",
		bouncer.AuthenticatedAccess(httperror.LoggerHandler(h.stackDeploymentHistory))).Methods(http.MethodGet)
	h.Handle("/stacks/{id}/deployment_history/{entryId}/files",
		bouncer.AuthenticatedAccess(httperror.LoggerHandler(h.stackDeploymentHistoryFiles))).Methods(http.MethodGet)
	h.Handle("/stacks/{id}/image_rollback",
		bouncer.AuthenticatedAccess(httperror.LoggerHandler(h.stackImageRollback))).Methods(http.MethodPost)
	h.Handle("/stacks/{id}/image_pins",
		bouncer.AuthenticatedAccess(httperror.LoggerHandler(h.stackImagePinsClear))).Methods(http.MethodDelete)
	h.Handle("/stacks/{id}",
		bouncer.AuthenticatedAccess(httperror.LoggerHandler(h.stackDelete))).Methods(http.MethodDelete)
	h.Handle("/stacks/{id}/associate",
		bouncer.AdminAccess(httperror.LoggerHandler(h.stackAssociate))).Methods(http.MethodPut)
	h.Handle("/stacks/name/{name}",
		bouncer.AuthenticatedAccess(httperror.LoggerHandler(h.stackDeleteKubernetesByName))).Methods(http.MethodDelete)
	h.Handle("/stacks/{id}",
		bouncer.AuthenticatedAccess(httperror.LoggerHandler(h.stackUpdate))).Methods(http.MethodPut)
	h.Handle("/stacks/{id}/git",
		bouncer.AuthenticatedAccess(httperror.LoggerHandler(h.stackUpdateGit))).Methods(http.MethodPost)
	h.Handle("/stacks/{id}/git/redeploy",
		bouncer.AuthenticatedAccess(httperror.LoggerHandler(h.stackGitRedeploy))).Methods(http.MethodPut)
	h.Handle("/stacks/{id}/file",
		bouncer.AuthenticatedAccess(httperror.LoggerHandler(h.stackFile))).Methods(http.MethodGet)
	h.Handle("/stacks/project/inspect",
		bouncer.AuthenticatedAccess(security.ReadOnlyOperation(httperror.LoggerHandler(h.inspectProject)))).Methods(http.MethodPost)
	h.Handle("/stacks/{id}/migrate",
		bouncer.AuthenticatedAccess(httperror.LoggerHandler(h.stackMigrate))).Methods(http.MethodPost)
	h.Handle("/stacks/{id}/start",
		bouncer.AuthenticatedAccess(httperror.LoggerHandler(h.stackStart))).Methods(http.MethodPost)
	h.Handle("/stacks/{id}/stop",
		bouncer.AuthenticatedAccess(httperror.LoggerHandler(h.stackStop))).Methods(http.MethodPost)
	h.Handle("/stacks/webhooks/{webhookID}",
		bouncer.PublicAccess(httperror.LoggerHandler(h.webhookInvoke))).Methods(http.MethodPost)

	return h
}

func (handler *Handler) userCanAccessStack(securityContext *security.RestrictedRequestContext, resourceControl *portainer.ResourceControl) (bool, error) {
	return handler.userCanUseStackResourceControl(securityContext, resourceControl, authorization.UserCanAccessResource)
}

func (handler *Handler) userCanReadStack(securityContext *security.RestrictedRequestContext, resourceControl *portainer.ResourceControl) (bool, error) {
	return handler.userCanUseStackResourceControl(securityContext, resourceControl, authorization.UserCanReadResource)
}

func (handler *Handler) userCanUseStackResourceControl(
	securityContext *security.RestrictedRequestContext,
	resourceControl *portainer.ResourceControl,
	canUseResource func(portainer.UserID, []portainer.TeamID, *portainer.ResourceControl) bool,
) (bool, error) {
	user, err := handler.DataStore.User().Read(securityContext.UserID)
	if err != nil {
		return false, err
	}

	userTeamIDs := authorization.TeamIDs(securityContext.UserMemberships)

	if resourceControl != nil && canUseResource(securityContext.UserID, userTeamIDs, resourceControl) {
		return true, nil
	}

	return stackutils.UserIsAdminOrEndpointAdmin(user), nil
}

// authorizeKubernetesStackRead returns an error unless the caller may read the Kubernetes stack as
// deployed: a kube admin, or granted every namespace the stack deploys into.
// The cluster is queried after the datastore transaction ends.
func (handler *Handler) authorizeKubernetesStackRead(securityContext *security.RestrictedRequestContext, endpoint *portainer.Endpoint, stack *portainer.Stack) *httperror.HandlerError {
	var group *portainer.EndpointGroup
	if err := handler.DataStore.ViewTx(func(tx dataservices.DataStoreTx) error {
		var err error
		group, err = workflows.ReadEndpointGroup(tx, endpoint.GroupID)

		return err
	}); err != nil {
		return httperror.InternalServerError("Unable to verify user authorizations to validate stack access", err)
	}

	access, err := workflows.ResolveKubeAccess(handler.KubernetesClientFactory, securityContext, endpoint, group)
	if err != nil {
		return httperror.InternalServerError("Unable to verify user authorizations to validate stack access", err)
	}

	allowed, err := workflows.CanReadKubeStack(access, stack)
	if err != nil {
		return httperror.InternalServerError("Unable to verify user authorizations to validate stack access", err)
	}

	if !allowed {
		return httperror.Forbidden("Access denied to resource", httperrors.ErrResourceAccessDenied)
	}

	return nil
}

func (handler *Handler) userIsAdmin(userID portainer.UserID) (bool, error) {
	user, err := handler.DataStore.User().Read(userID)
	if err != nil {
		return false, err
	}

	isAdmin := user.Role == portainer.AdministratorRole

	return isAdmin, nil
}

func (handler *Handler) userCanCreateStack(securityContext *security.RestrictedRequestContext) (bool, error) {
	user, err := handler.DataStore.User().Read(securityContext.UserID)
	if err != nil {
		return false, err
	}

	return stackutils.UserIsAdminOrEndpointAdmin(user), nil
}

// if stack management is disabled for non admins and the user isn't an admin, then return false. Otherwise return true
func (handler *Handler) userCanManageStacks(securityContext *security.RestrictedRequestContext, endpoint *portainer.Endpoint) (bool, error) {
	// When the endpoint is deleted, stacks that the deleted endpoint created will be tagged as an orphan stack
	// An orphan stack can be adopted by admins
	if endpoint == nil {
		return true, nil
	}

	if endpointutils.IsDockerEndpoint(endpoint) && !endpoint.SecuritySettings.AllowStackManagementForRegularUsers {
		canCreate, err := handler.userCanCreateStack(securityContext)
		if err != nil {
			return false, fmt.Errorf("failed to get user from the database: %w", err)
		}

		return canCreate, nil
	}
	return true, nil
}

func (handler *Handler) checkUniqueStackName(endpoint *portainer.Endpoint, name string, stackID portainer.StackID) (bool, error) {
	stacks, err := handler.DataStore.Stack().ReadAll()
	if err != nil {
		return false, err
	}

	for _, stack := range stacks {
		if strings.EqualFold(stack.Name, name) && (stackID == 0 || stackID != stack.ID) && stack.EndpointID == endpoint.ID {
			return false, nil
		}
	}

	return true, nil
}

func (handler *Handler) checkUniqueStackNameInDocker(endpoint *portainer.Endpoint, name string, stackID portainer.StackID, swarmMode bool) (bool, error) {
	isUniqueStackName, err := handler.checkUniqueStackName(endpoint, name, stackID)
	if err != nil {
		return false, err
	}

	if handler.DockerClientFactory == nil {
		return isUniqueStackName, nil
	}

	dockerClient, err := handler.DockerClientFactory.CreateClient(endpoint, "", nil)
	if err != nil {
		return false, err
	}
	defer logs.CloseAndLogErr(dockerClient)
	if swarmMode {
		servicesResult, err := dockerClient.ServiceList(context.Background(), client.ServiceListOptions{})
		services := servicesResult.Items
		if err != nil {
			return false, err
		}

		for _, service := range services {
			serviceNS, ok := service.Spec.Labels["com.docker.stack.namespace"]
			if ok && serviceNS == name {
				return false, nil
			}
		}
	}

	containersResult, err := dockerClient.ContainerList(context.Background(), client.ContainerListOptions{All: true})
	containers := containersResult.Items
	if err != nil {
		return false, err
	}

	for _, container := range containers {
		containerNS, ok := container.Labels[consts.ComposeStackNameLabel]

		if ok && containerNS == name {
			return false, nil
		}
	}

	return isUniqueStackName, nil
}

func (handler *Handler) checkUniqueWebhookID(tx dataservices.DataStoreTx, webhookID string) (bool, error) {
	_, err := tx.Stack().StackByWebhookID(webhookID)
	if tx.IsErrObjectNotFound(err) {
		return true, nil
	}
	return false, err
}
