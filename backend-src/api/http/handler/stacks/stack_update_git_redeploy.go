package stacks

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/dataservices/source"
	"github.com/portainer/portainer/api/git"
	gittypes "github.com/portainer/portainer/api/git/types"
	"github.com/portainer/portainer/api/gitops/targets"
	"github.com/portainer/portainer/api/gitops/workflows"
	httperrors "github.com/portainer/portainer/api/http/errors"
	"github.com/portainer/portainer/api/http/security"
	k "github.com/portainer/portainer/api/kubernetes"
	"github.com/portainer/portainer/api/stacks/checkoutlock"
	"github.com/portainer/portainer/api/stacks/deployments"
	"github.com/portainer/portainer/api/stacks/stackutils"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
	"github.com/portainer/portainer/pkg/libhttp/request"
	"github.com/portainer/portainer/pkg/libhttp/response"

	"github.com/pkg/errors"
	"github.com/rs/zerolog/log"
)

type stackGitRedeployPayload struct {
	RepositoryReferenceName string
	// When true and RepositoryPassword is non-empty, stored credentials are replaced.
	RepositoryAuthentication bool
	RepositoryUsername       string
	// Non-empty value (with RepositoryAuthentication=true) replaces stored credentials; leave blank to keep them.
	RepositoryPassword string
	Env                []portainer.Pair
	Prune              *bool
	// RepullImageAndRedeploy indicates whether to force repulling images and redeploying the stack
	RepullImageAndRedeploy bool

	StackName string
	// Deprecated(2.36): use RepullImageAndRedeploy instead for cleaner responsibility
	// Force a pulling to current image with the original tag though the image is already the latest
	PullImage bool `example:"false"`
}

func (payload *stackGitRedeployPayload) Validate(r *http.Request) error {
	return nil
}

// @id StackGitRedeploy
// @summary Redeploy a stack
// @description Pull and redeploy a stack via Git
// @description **Access policy**: authenticated
// @tags stacks
// @security ApiKeyAuth
// @security jwt
// @accept json
// @produce json
// @param id path int true "Stack identifier"
// @param endpointId query int false "Environment(Endpoint) identifier the stack belongs to. It can only be used by an administrator to bind a legacy stack that has no environment recorded."
// @param body body stackGitRedeployPayload true "Git configs for pull and redeploy of a stack. **StackName** may only be populated for Kuberenetes stacks, and if specified with a blank string, it will be set to blank"
// @success 200 {object} portainer.Stack "Success"
// @failure 400 "Invalid request"
// @failure 403 "Permission denied"
// @failure 404 "Not found"
// @failure 409 "Conflict"
// @failure 500 "Server error"
// @router /stacks/{id}/git/redeploy [put]
func (handler *Handler) stackGitRedeploy(w http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	stackID, err := request.RetrieveNumericRouteVariableValue(r, "id")
	if err != nil {
		return httperror.BadRequest("Invalid stack identifier route variable", err)
	}

	securityContext, err := security.RetrieveRestrictedRequestContext(r)
	if err != nil {
		return httperror.InternalServerError("Unable to retrieve info from request context", err)
	}

	// This is a work-around for stacks created before Portainer version 1.18.0
	// The EndpointID property is not set on these stacks. The optional EndpointID query parameter
	// can be used to associate a valid environment(endpoint) identifier to the stack.
	endpointID, err := request.RetrieveNumericQueryParameter(r, "endpointId", true)
	if err != nil {
		return httperror.BadRequest("Invalid query parameter: endpointId", err)
	}

	var stack *portainer.Stack
	var gitConfig *gittypes.RepoConfig
	var sourceID portainer.SourceID
	if err := handler.DataStore.ViewTx(func(tx dataservices.DataStoreTx) error {
		stack, err = tx.Stack().Read(portainer.StackID(stackID))
		if tx.IsErrObjectNotFound(err) {
			return httperror.NotFound("Unable to find a stack with the specified identifier inside the database", err)
		} else if err != nil {
			return httperror.InternalServerError("Unable to find a stack with the specified identifier inside the database", err)
		}

		if reviewErr := checkExtensionReview(tx, r, stack); reviewErr != nil {
			return reviewErr
		}

		resolvedEndpointID, httpErr := resolveStackEndpointID(securityContext, stack, portainer.EndpointID(endpointID))
		if httpErr != nil {
			return httpErr
		}
		stack.EndpointID = resolvedEndpointID

		if stack.WorkflowID == 0 {
			return httperror.BadRequest("Stack is not created from git", errors.New("stack has no git workflow"))
		}

		userContext := source.NewUserContext(securityContext.User, securityContext.UserMemberships)
		gitConfig, sourceID, err = loadGitConfigForStack(tx, userContext, stack.WorkflowID, stack.ID)
		if err != nil {
			return httperror.InternalServerError("Unable to load git config for stack", err)
		}
		if gitConfig == nil {
			return httperror.BadRequest("Stack is not created from git", errors.New("stack source has no git config"))
		}

		if stack.Status == portainer.StackStatusDeploying {
			return httperror.Conflict("Unable to update stack", errors.New("Stack deployment is already in progress"))
		}
		return nil
	}); err != nil {
		return response.TxErrorResponse(err)
	}

	endpoint, err := handler.DataStore.Endpoint().Endpoint(stack.EndpointID)
	if handler.DataStore.IsErrObjectNotFound(err) {
		return httperror.NotFound("Unable to find the environment associated to the stack inside the database", err)
	} else if err != nil {
		return httperror.InternalServerError("Unable to find the environment associated to the stack inside the database", err)
	}

	if err := handler.requestBouncer.AuthorizedEndpointOperation(r, endpoint); err != nil {
		return httperror.Forbidden("Permission denied to access environment", err)
	}

	// Only check resource control when it is a DockerSwarmStack or a DockerComposeStack
	if stack.Type == portainer.DockerSwarmStack || stack.Type == portainer.DockerComposeStack {
		resourceControl, err := handler.DataStore.ResourceControl().ResourceControlByResourceIDAndType(stackutils.ResourceControlID(stack.EndpointID, stack.Name), portainer.StackResourceControl)
		if err != nil {
			return httperror.InternalServerError("Unable to retrieve a resource control associated to the stack", err)
		}

		if access, err := handler.userCanAccessStack(securityContext, resourceControl); err != nil {
			return httperror.InternalServerError("Unable to verify user authorizations to validate stack access", err)
		} else if !access {
			return httperror.Forbidden("Access denied to resource", httperrors.ErrResourceAccessDenied)
		}
	}

	if canManage, err := handler.userCanManageStacks(securityContext, endpoint); err != nil {
		return httperror.InternalServerError("Unable to verify user authorizations to validate stack deletion", err)
	} else if !canManage {
		errMsg := "Stack management is disabled for non-admin users"
		return httperror.Forbidden(errMsg, errors.New(errMsg))
	}

	var payload stackGitRedeployPayload
	if err := request.DecodeAndValidateJSONPayload(r, &payload); err != nil {
		return httperror.BadRequest("Invalid request payload", err)
	}

	if httpErr := checkSecretMappingsAccess(handler.DataStore, r, stack.SecretMappings); httpErr != nil {
		return httpErr
	}
	payload.RepullImageAndRedeploy = payload.RepullImageAndRedeploy || payload.PullImage

	gitConfig.ReferenceName = cmp.Or(payload.RepositoryReferenceName, gitConfig.ReferenceName)

	if payload.Env != nil {
		stack.Env = payload.Env
	}

	if payload.Prune != nil {
		if stack.Type == portainer.DockerSwarmStack || stack.Type == portainer.DockerComposeStack {
			if stack.Option == nil {
				stack.Option = &portainer.StackOption{}
			}
			stack.Option.Prune = *payload.Prune
		}
	}

	if stack.Type == portainer.KubernetesStack && payload.StackName != "" {
		stack.Name = payload.StackName
	}

	auth := resolveGitAuthFromRedeployPayload(gitConfig, payload)

	cloneOptions := git.CloneOptions{
		ProjectPath:   stack.ProjectPath,
		URL:           gitConfig.URL,
		ReferenceName: gitConfig.ReferenceName,
		Username:      auth.Username,
		Password:      auth.Password,
		TLSSkipVerify: gitConfig.TLSSkipVerify,
	}

	// Another deployment, such as a rollback, may have started meanwhile: its files
	// must not change under it
	if busy, httpErr := handler.stackDeploying(stack.ID); httpErr != nil {
		return httpErr
	} else if busy {
		return errRedeployInProgress()
	}

	// Held until the stack is marked as deploying, so a GitOps fetch waiting for it
	// sees this deployment; deployments that start meanwhile keep no copy of files
	// being replaced. A fetch that hangs ends this request instead of holding it.
	unlockCheckout, locked := checkoutlock.TryLock(r.Context(), stack.ID, deployments.CheckoutWait)
	defer unlockCheckout()
	if !locked {
		return httperror.Conflict("Unable to redeploy the stack", errors.New("Another Git fetch of this stack is still running"))
	}

	// A GitOps deployment that held the checkout is marked as deploying by now
	if busy, httpErr := handler.stackDeploying(stack.ID); httpErr != nil {
		return httpErr
	} else if busy {
		return errRedeployInProgress()
	}

	// Record the commit of this checkout: validation reads it and the remote unpacker deploys it
	newHash, clean, err := git.CloneWithBackupAndCommit(r.Context(), handler.GitService, handler.FileService, cloneOptions)
	if err != nil {
		handler.DeployHistory.Failed(stack, handler.requestAttempt(r, portainer.StackDeploymentActionRedeploy), gitConfig.URL, gitConfig.ReferenceName)

		if persistErr := handler.DataStore.UpdateTx(func(tx dataservices.DataStoreTx) error {
			return persistSourceSyncError(tx, securityContext, sourceID, err)
		}); persistErr != nil {
			return httperror.InternalServerError("Unable to clone git repository directory", fmt.Errorf("%w (and failed to persist status: %w)", err, persistErr))
		}

		return httperror.InternalServerError("Unable to clone git repository directory", err)
	}

	// Remove the backup before the checkout is let go: the next clone moves its own
	// backup to the same folder
	clean = sync.OnceFunc(clean)
	defer clean()
	releaseCheckout := func() {
		clean()
		unlockCheckout()
	}

	// previousCheckout is the commit of the files in the backup, read under the lock
	previousCheckout := ""

	// abandonCheckout puts the previous checkout back when another deployment
	// started while the repository was cloned. The checkout lock is still held.
	abandonCheckout := func() {
		if err := git.RestoreBackup(stack.ProjectPath); err != nil {
			log.Warn().Err(err).Int("stack_id", int(stack.ID)).Msg("unable to restore the previous checkout")
			return
		}

		if err := handler.DataStore.UpdateTx(func(tx dataservices.DataStoreTx) error {
			return stackutils.RecordGitCheckoutCommit(tx, stack.ID, previousCheckout)
		}); err != nil {
			log.Warn().Err(err).Int("stack_id", int(stack.ID)).Msg("unable to record the restored checkout")
		}
	}

	// ProjectPath now holds newHash: record it before anything else can fail
	stack.GitCheckoutCommit = newHash
	busy := false
	if err := handler.DataStore.UpdateTx(func(tx dataservices.DataStoreTx) error {
		live, err := tx.Stack().Read(stack.ID)
		if err != nil {
			return err
		}
		previousCheckout = live.GitCheckoutCommit
		if busy = live.Status == portainer.StackStatusDeploying; busy {
			return nil
		}

		return stackutils.RecordGitCheckoutCommit(tx, stack.ID, newHash)
	}); err != nil {
		return httperror.InternalServerError("Unable to persist the cloned commit", err)
	}
	if busy {
		if err := git.RestoreBackup(stack.ProjectPath); err != nil {
			log.Warn().Err(err).Int("stack_id", int(stack.ID)).Msg("unable to restore the previous checkout")
		}

		return errRedeployInProgress()
	}

	if err := handler.checkManifestTarget(securityContext, stack, sourceID, gitConfig.ConfigFilePath, endpoint); err != nil {
		abandonCheckout()

		if targets.IsTargetError(err) {
			return httperror.BadRequest("Invalid deployment target", err)
		}

		return httperror.InternalServerError("Unable to check the deployment target", err)
	}

	oldConfigHash := gitConfig.ConfigHash
	gitConfig.ConfigHash = newHash

	user, err := handler.DataStore.User().Read(securityContext.UserID)
	if err != nil {
		return httperror.BadRequest("Cannot find context user", errors.Wrap(err, "failed to fetch the user"))
	}
	stack.CurrentDeploymentInfo = &portainer.StackDeploymentInfo{
		RepositoryURL:   gitConfig.URL,
		ReferenceName:   gitConfig.ReferenceName,
		ConfigFilePath:  gitConfig.ConfigFilePath,
		AdditionalFiles: stack.AdditionalFiles,
		ConfigHash:      newHash,
		SourceID:        sourceID,
	}

	stack.UpdatedBy = user.Username
	stack.UpdateDate = time.Now().Unix()

	postDeploy := func(ctx context.Context, deployErr error) {
		if deployErr == nil {
			return
		}

		if err := handler.DataStore.UpdateTx(func(tx dataservices.DataStoreTx) error {
			liveStack, err := tx.Stack().Read(stack.ID)
			if err != nil {
				return err
			}

			if liveStack.CurrentDeploymentInfo != nil {
				liveStack.CurrentDeploymentInfo.ConfigHash = oldConfigHash
			}

			if err := tx.Stack().Update(liveStack.ID, liveStack); err != nil {
				return err
			}

			return workflows.UpdateArtifactFileForStack(tx, stack.WorkflowID, stack.ID, sourceID, func(a *portainer.ArtifactFile) {
				a.Hash = oldConfigHash
			})
		}); err != nil {
			log.Error().Err(err).Int("stack_id", int(stack.ID)).Msg("failed to revert config hash after failed redeploy")
		}
	}

	stackutils.PrepareStackStatusForDeployment(stack)

	deploymentConfig, httpErr := handler.deployStack(r, stack, payload.RepullImageAndRedeploy, endpoint)
	if httpErr != nil {
		return httpErr
	}
	deploymentConfig = handler.recordedDeployment(r, stack, endpoint, deploymentConfig, payload.RepullImageAndRedeploy, portainer.StackDeploymentActionRedeploy)

	if stack.Type == portainer.KubernetesStack {
		// The inline deployment records its files, which needs the checkout lock.
		// Kubernetes stacks are never marked as deploying, so a GitOps fetch can
		// still start here.
		releaseCheckout()

		// Inline deployment workflow for Kubernetes stacks
		if err := handler.deployKubernetesStackInline(deploymentConfig, stack, securityContext, gitConfig, sourceID, postDeploy); err != nil {
			return err
		}

		return response.JSON(w, stack)
	}

	// Async deployment workflow for Swarm and Compose stacks
	if err := handler.DataStore.UpdateTx(func(tx dataservices.DataStoreTx) error {
		live, err := tx.Stack().Read(stack.ID)
		if err != nil {
			return err
		}
		if reviewErr := checkExtensionReview(tx, r, live); reviewErr != nil {
			return reviewErr
		}
		// Another deployment, such as a rollback, started while the repository was cloned
		if live.Status == portainer.StackStatusDeploying {
			busy = true
			return errRedeployInProgress()
		}
		// Pins set or cleared while the repository was cloned stay as they are
		stack.ImagePins = live.ImagePins
		if err := tx.Stack().Update(stack.ID, stack); err != nil {
			return err
		}
		userContext := source.NewUserContext(securityContext.User, securityContext.UserMemberships)
		if err := saveStackGitConfig(tx, userContext, stack.WorkflowID, stack.ID, sourceID, 0, gitConfig); err != nil {
			return err
		}

		if err := workflows.SaveStackStatus(tx, userContext, stack.WorkflowID, stack.ID, sourceID, nil); err != nil {
			return err
		}

		return fillStackGitConfig(tx, userContext, stack)
	}); err != nil {
		if busy {
			abandonCheckout()
		}
		releaseCheckout()

		var handlerErr *httperror.HandlerError
		if errors.As(err, &handlerErr) {
			return handlerErr
		}

		return httperror.InternalServerError("Unable to persist the stack changes inside the database", errors.Wrap(err, "failed to update the stack"))
	}

	// The stack is marked as deploying now: a GitOps fetch waiting for the
	// checkout sees it and skips
	releaseCheckout()

	if deploymentConfig != nil {
		go stackDeploy(handler.DataStore, stack.ID, deploymentConfig, postDeploy)
	}

	return response.JSON(w, stack)
}

// deployStack builds the deployment config without deploying; the caller deploys it (sync for
// Kubernetes, async for Swarm/Compose).
func (handler *Handler) deployStack(r *http.Request, stack *portainer.Stack, pullImage bool, endpoint *portainer.Endpoint) (deployments.StackDeploymentConfiger, *httperror.HandlerError) {
	switch stack.Type {
	case portainer.DockerSwarmStack:
		securityContext, err := security.RetrieveRestrictedRequestContext(r)
		if err != nil {
			return nil, httperror.InternalServerError("Unable to retrieve info from request context", err)
		}

		prune := stack.Option != nil && stack.Option.Prune

		deploymentConfiger, err := deployments.CreateSwarmStackDeploymentConfigTx(handler.DataStore, securityContext, stack, endpoint, handler.FileService, handler.StackDeployer, prune, pullImage)
		if err != nil {
			return nil, httperror.InternalServerError(err.Error(), err)
		}

		return deploymentConfiger, nil

	case portainer.DockerComposeStack:
		securityContext, err := security.RetrieveRestrictedRequestContext(r)
		if err != nil {
			return nil, httperror.InternalServerError("Unable to retrieve info from request context", err)
		}

		prune := stack.Option != nil && stack.Option.Prune

		deploymentConfiger, err := deployments.CreateComposeStackDeploymentConfigTx(handler.DataStore, securityContext, stack, endpoint, handler.FileService, handler.StackDeployer, prune, pullImage, true)
		if err != nil {
			return nil, httperror.InternalServerError(err.Error(), err)
		}

		return deploymentConfiger, nil

	case portainer.KubernetesStack:
		tokenData, err := security.RetrieveTokenData(r)
		if err != nil {
			return nil, httperror.BadRequest("Failed to retrieve user token data", err)
		}

		user := &portainer.User{
			ID:       tokenData.ID,
			Username: tokenData.Username,
		}

		appLabel := k.KubeAppLabels{
			StackID:   int(stack.ID),
			StackName: stack.Name,
			Owner:     tokenData.Username,
			Kind:      "git",
		}

		return deployments.CreateKubernetesStackDeploymentConfig(stack, handler.KubernetesDeployer, appLabel, user, endpoint), nil
	}

	return nil, httperror.InternalServerError("Unsupported stack", errors.Errorf("unsupported stack type: %v", stack.Type))
}

// deployKubernetesStackInline deploys an already-built Kubernetes deployment config synchronously
// and returns any deploy failure to the caller, instead of the goroutine used for Swarm/Compose.
func (handler *Handler) deployKubernetesStackInline(deploymentConfiger deployments.StackDeploymentConfiger, stack *portainer.Stack, securityContext *security.RestrictedRequestContext, gitConfig *gittypes.RepoConfig, sourceID portainer.SourceID, postDeploy postDeployFunc) *httperror.HandlerError {
	handler.stackCreationMutex.Lock()
	defer handler.stackCreationMutex.Unlock()

	deployCtx, cancel := context.WithTimeout(context.Background(), stackutils.InlineDeployTimeout)
	defer cancel()

	if err := deploymentConfiger.Deploy(deployCtx); err != nil {
		if postDeploy != nil {
			postDeploy(deployCtx, err)
		}

		return httperror.InternalServerError("Failed to deploy stack", err)
	}

	if err := handler.DataStore.UpdateTx(func(tx dataservices.DataStoreTx) error {
		stackutils.UpdateStackStatusFromDeploymentResult(stack, nil)
		if err := tx.Stack().Update(stack.ID, stack); err != nil {
			return err
		}

		userContext := source.NewUserContext(securityContext.User, securityContext.UserMemberships)
		if err := saveStackGitConfig(tx, userContext, stack.WorkflowID, stack.ID, sourceID, 0, gitConfig); err != nil {
			return err
		}

		if err := workflows.SaveStackStatus(tx, userContext, stack.WorkflowID, stack.ID, sourceID, nil); err != nil {
			return err
		}

		return fillStackGitConfig(tx, userContext, stack)
	}); err != nil {
		return httperror.InternalServerError("Unable to persist the stack changes inside the database", errors.Wrap(err, "failed to update the stack"))
	}

	if postDeploy != nil {
		postDeploy(deployCtx, nil)
	}

	return nil
}

func resolveGitAuthFromRedeployPayload(gitConfig *gittypes.RepoConfig, payload stackGitRedeployPayload) gittypes.GitAuthentication {
	auth := gittypes.GitAuthentication{}
	if gitConfig.Authentication != nil {
		auth = *gitConfig.Authentication
	}

	// only overload source auth if provided
	if payload.RepositoryAuthentication && payload.RepositoryPassword != "" {
		auth.Username = payload.RepositoryUsername
		auth.Password = payload.RepositoryPassword
	}
	return auth
}

func errRedeployInProgress() *httperror.HandlerError {
	return httperror.Conflict("Unable to redeploy the stack", errors.New("Stack deployment is already in progress"))
}

// stackDeploying tells whether a deployment of the stack is in progress.
func (handler *Handler) stackDeploying(stackID portainer.StackID) (bool, *httperror.HandlerError) {
	var deploying bool
	if err := handler.DataStore.ViewTx(func(tx dataservices.DataStoreTx) error {
		stack, err := tx.Stack().Read(stackID)
		if err != nil {
			return err
		}
		deploying = stack.Status == portainer.StackStatusDeploying

		return nil
	}); err != nil {
		return false, httperror.InternalServerError("Unable to read the stack", err)
	}

	return deploying, nil
}

// checkManifestTarget returns an error when the new checkout's portainer.yml names a
// deployment target other than the environment the stack runs on
func (handler *Handler) checkManifestTarget(securityContext *security.RestrictedRequestContext, stack *portainer.Stack, sourceID portainer.SourceID, configFilePath string, endpoint *portainer.Endpoint) error {
	config, found, err := stackutils.LoadPortainerStackConfigForFile(stack.ProjectPath, configFilePath)
	if err != nil || !found || config.Deploy.Environment == "" {
		// A manifest that cannot be read is reported where the deployment reads it, as before
		return nil //nolint:nilerr // see above
	}

	var src *portainer.Source
	if sourceID != 0 {
		userContext := source.NewUserContext(securityContext.User, securityContext.UserMemberships)
		if err := handler.DataStore.ViewTx(func(tx dataservices.DataStoreTx) error {
			src, err = tx.Source().Read(userContext, sourceID)
			return err
		}); err != nil {
			return err
		}
	}

	return targets.CheckStack(src, config.Deploy.Environment, stack, endpoint)
}
