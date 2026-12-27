package deployments

import (
	"cmp"
	"context"
	"fmt"
	"strconv"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/agent"
	"github.com/portainer/portainer/api/crypto"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/dataservices/source"
	"github.com/portainer/portainer/api/git/update"
	"github.com/portainer/portainer/api/gitops/targets"
	"github.com/portainer/portainer/api/gitops/workflows"
	"github.com/portainer/portainer/api/http/security"
	"github.com/portainer/portainer/api/scheduler"
	"github.com/portainer/portainer/api/stacks/checkoutlock"
	"github.com/portainer/portainer/api/stacks/deployhistory"
	"github.com/portainer/portainer/api/stacks/stackutils"
	"github.com/portainer/portainer/api/stacks/updatehistory"

	"github.com/pkg/errors"
	"github.com/rs/zerolog/log"
	"golang.org/x/sync/singleflight"
)

type StackAuthorMissingErr struct {
	stackID    int
	authorName string
}

func (e *StackAuthorMissingErr) Error() string {
	return fmt.Sprintf("stack's %v author %s is missing", e.stackID, e.authorName)
}

var singleflightGroup = &singleflight.Group{}

// RedeployWhenChanged pull and redeploy the stack when git repo changed
// Stack will always be redeployed if force deployment is set to true
func RedeployWhenChanged(ctx context.Context, stackID portainer.StackID, deployer StackDeployer, datastore dataservices.DataStore, gitService portainer.GitService, fileService portainer.FileService) error {
	return redeployStackWhenChanged(ctx, stackID, deployer, datastore, gitService, fileService, false)
}

// RedeployWhenChangedFromWebhook pull and redeploy the stack when git repo changed, including inactive stacks
func RedeployWhenChangedFromWebhook(ctx context.Context, stackID portainer.StackID, deployer StackDeployer, datastore dataservices.DataStore, gitService portainer.GitService, fileService portainer.FileService) error {
	return redeployStackWhenChanged(ctx, stackID, deployer, datastore, gitService, fileService, true)
}

// redeployStackWhenChanged redeploys the stack when its git repository changed. Webhook calls
// include inactive stacks and finish in the background; polls skip inactive stacks and finish
// before returning, so they can use the poll's shared clones
func redeployStackWhenChanged(ctx context.Context, stackID portainer.StackID, deployer StackDeployer, datastore dataservices.DataStore, gitService portainer.GitService, fileService portainer.FileService, fromWebhook bool) error {
	stack, err := datastore.Stack().Read(stackID)
	if dataservices.IsErrObjectNotFound(err) {
		return scheduler.NewPermanentError(errors.WithMessagef(err, "failed to get the stack %v", stackID))
	} else if err != nil {
		return errors.WithMessagef(err, "failed to get the stack %v", stackID)
	}

	if fromWebhook {
		return redeployWhenChanged(ctx, stack, deployer, datastore, gitService, fileService, true)
	}

	if stack.Status == portainer.StackStatusInactive {
		log.Debug().Int("stack_id", int(stack.ID)).Msg("skipping the redeploy of an inactive stack")

		return nil
	}

	// Polling
	_, err, _ = singleflightGroup.Do(strconv.Itoa(int(stackID)), func() (any, error) {
		return nil, redeployWhenChanged(ctx, stack, deployer, datastore, gitService, fileService, false)
	})

	return err
}

func redeployWhenChanged(ctx context.Context, stack *portainer.Stack, deployer StackDeployer, datastore dataservices.DataStore, gitService portainer.GitService, fileService portainer.FileService, webhook bool) error {
	log.Debug().Int("stack_id", int(stack.ID)).Msg("redeploying stack")

	if stack.WorkflowID == 0 {
		return nil // do nothing if it isn't a git-based stack
	}

	endpoint, err := datastore.Endpoint().Endpoint(stack.EndpointID)
	if dataservices.IsErrObjectNotFound(err) {
		return scheduler.NewPermanentError(
			errors.WithMessagef(err,
				"failed to find the environment %v associated to the stack %v",
				stack.EndpointID,
				stack.ID,
			),
		)
	} else if err != nil {
		return errors.WithMessagef(err, "failed to find the environment %v associated to the stack %v", stack.EndpointID, stack.ID)
	}

	author := cmp.Or(stack.UpdatedBy, stack.CreatedBy)

	user, err := datastore.User().UserByUsername(author)
	if err != nil {
		log.Warn().
			Int("stack_id", int(stack.ID)).
			Str("stack", stack.Name).
			Str("author", author).
			Int("endpoint_id", int(stack.EndpointID)).
			Msg("cannot auto update a stack, stack author user is missing")

		return &StackAuthorMissingErr{int(stack.ID), author}
	}

	if !isEnvironmentOnline(endpoint) {
		return nil
	}

	if webhook {
		// The webhook handler returns before the redeploy finishes, which cancels its request context.
		ctx := context.WithoutCancel(ctx)

		go func() {
			if err := redeployWhenChangedSecondStage(ctx, stack, deployer, datastore, gitService, fileService, user, endpoint, portainer.ImageUpdateTriggerWebhook); err != nil {
				log.Error().Err(err).
					Int("stack_id", int(stack.ID)).
					Str("stack", stack.Name).
					Str("author", author).
					Int("endpoint_id", int(stack.EndpointID)).
					Msg("webhook failed to redeploy a stack")
			}
		}()

		return nil
	}

	return redeployWhenChangedSecondStage(ctx, stack, deployer, datastore, gitService, fileService, user, endpoint, portainer.ImageUpdateTriggerGitOps)
}

func redeployWhenChangedSecondStage(
	ctx context.Context,
	stack *portainer.Stack,
	deployer StackDeployer,
	datastore dataservices.DataStore,
	gitService portainer.GitService,
	fileService portainer.FileService,
	user *portainer.User,
	endpoint *portainer.Endpoint,
	trigger portainer.ImageUpdateTrigger,
) error {
	// A deployment that is already running is seen without waiting for the checkout
	if deploying, err := stackDeploying(datastore, stack.ID); err != nil {
		return err
	} else if deploying {
		log.Info().Int("stack_id", int(stack.ID)).Msg("skipping the redeploy, another deployment of the stack is in progress")

		return nil
	}

	// Held until the stack is marked as deploying, and taken before the check
	// below: a manual redeploy that holds it marks the stack as deploying before it
	// lets go, and one waiting for it then sees this deployment. Deployments that
	// start meanwhile keep no copy of files being replaced. A fetch that hangs
	// makes the next run skip instead of waiting behind it.
	unlockCheckout, locked := checkoutlock.TryLock(ctx, stack.ID, CheckoutWait)
	defer unlockCheckout()
	if !locked {
		log.Info().Int("stack_id", int(stack.ID)).Msg("skipping the redeploy, another Git fetch of the stack is still running")

		return nil
	}

	var (
		teamMemberships []portainer.TeamMembership
		networkAccess   *stackutils.NetworkAccess
		deploying       bool
	)
	if err := datastore.ViewTx(func(tx dataservices.DataStoreTx) error {
		stored, err := tx.Stack().Read(stack.ID)
		if err != nil {
			return err
		}
		// Another deployment, such as a rollback, reads the stack's files: do not
		// fetch new ones under it
		if deploying = stored.Status == portainer.StackStatusDeploying; deploying {
			return nil
		}

		// The commit of the checkout may have changed while this run waited for it;
		// the stack is written back below
		stack.GitCheckoutCommit = stored.GitCheckoutCommit

		teamMemberships, err = tx.TeamMembership().TeamMembershipsByUserID(user.ID)
		if err != nil {
			return err
		}

		if stack.Type == portainer.KubernetesStack {
			return nil
		}

		networkAccess, err = LoadNetworkAccessTx(tx, endpoint.ID, user)

		return err
	}); err != nil {
		return err
	}

	if deploying {
		log.Info().Int("stack_id", int(stack.ID)).Msg("skipping the redeploy, another deployment of the stack is in progress")

		return nil
	}

	userContext := source.NewUserContext(user, teamMemberships)
	gitSrc, file, err := workflows.GitSourceAndArtifactForStack(datastore, userContext, stack.WorkflowID, stack.ID)
	if err != nil {
		return errors.WithMessagef(err, "failed to load git config for stack %v", stack.ID)
	}

	if gitSrc == nil {
		return nil
	}

	gitConfig := workflows.MergeSourceAndFile(gitSrc, file)
	if gitConfig == nil {
		return errors.Errorf("stack %v has a git source with no git configuration", stack.ID)
	}

	var gitCommitChangedOrForceUpdate bool

	if !stack.FromAppTemplate {

		updated, newHash, err := update.UpdateGitObject(ctx, gitService, fmt.Sprintf("stack:%d", stack.ID), gitConfig, false, stack.ProjectPath)
		if err != nil {
			if txErr := datastore.UpdateTx(func(tx dataservices.DataStoreTx) error {
				return workflows.SaveStackStatus(tx, userContext, stack.WorkflowID, stack.ID, gitSrc.ID, err)
			}); txErr != nil {
				return fmt.Errorf("git check failed for stack %d: %w (and failed to persist status: %w)", stack.ID, err, txErr)
			}

			return err
		}

		if updated {
			// ProjectPath now holds newHash, whether or not the deployment below succeeds
			stack.GitCheckoutCommit = newHash
		}

		if txErr := datastore.UpdateTx(func(tx dataservices.DataStoreTx) error {
			if updated {
				if err := stackutils.RecordGitCheckoutCommit(tx, stack.ID, newHash); err != nil {
					return err
				}
			}

			return workflows.SaveStackStatus(tx, userContext, stack.WorkflowID, stack.ID, gitSrc.ID, nil)
		}); txErr != nil {
			return fmt.Errorf("failed to persist git sync status for stack %d: %w", stack.ID, txErr)
		}

		if updated {
			gitConfig.ConfigHash = newHash

			stack.UpdateDate = time.Now().Unix()
			gitCommitChangedOrForceUpdate = updated
		}

		if stack.AutoUpdate != nil && stack.AutoUpdate.ForceUpdate {
			gitCommitChangedOrForceUpdate = true
		}
	}

	if !gitCommitChangedOrForceUpdate {
		return nil
	}

	if err := checkManifestTarget(stack, gitSrc, gitConfig.ConfigFilePath, endpoint); err != nil {
		if txErr := datastore.UpdateTx(func(tx dataservices.DataStoreTx) error {
			return workflows.SaveStackStatus(tx, userContext, stack.WorkflowID, stack.ID, gitSrc.ID, err)
		}); txErr != nil {
			return fmt.Errorf("deployment target check failed for stack %d: %w (and failed to persist status: %w)", stack.ID, err, txErr)
		}

		// Not permanent: the next push can fix the manifest
		return err
	}

	busy := false
	if err := datastore.UpdateTx(func(tx dataservices.DataStoreTx) error {
		stored, err := tx.Stack().Read(stack.ID)
		if err != nil {
			return err
		}

		// Another deployment, such as a rollback, started while the repository was fetched
		if stored.Status == portainer.StackStatusDeploying {
			busy = true
			return nil
		}

		// The pins set or cleared meanwhile apply to this deployment
		stack.ImagePins = stored.ImagePins

		stackutils.PrepareStackStatusForDeployment(stack)
		return tx.Stack().Update(stack.ID, stack)
	}); err != nil {
		return errors.WithMessagef(err, "failed to set the deploying status for stack %v", stack.ID)
	}
	unlockCheckout()

	if busy {
		log.Info().Int("stack_id", int(stack.ID)).Msg("skipping the redeploy, another deployment of the stack is in progress")

		return nil
	}

	previousDeploymentInfo := stack.CurrentDeploymentInfo

	stack.CurrentDeploymentInfo = &portainer.StackDeploymentInfo{
		RepositoryURL:   gitConfig.URL,
		ReferenceName:   gitConfig.ReferenceName,
		ConfigFilePath:  gitConfig.ConfigFilePath,
		AdditionalFiles: stack.AdditionalFiles,
		ConfigHash:      gitConfig.ConfigHash,
		SourceID:        gitSrc.ID,
	}

	registries, err := getUserRegistries(datastore, user, endpoint.ID)
	if dataservices.IsErrObjectNotFound(err) {
		return scheduler.NewPermanentError(err)
	} else if err != nil {
		return err
	}

	deployResolvedStack := func(ctx context.Context, stack *portainer.Stack) error {
		var err error
		forceRecreate := stack.AutoUpdate != nil && stack.AutoUpdate.ForceUpdate

		if err := ValidateStackForUser(ctx, stack, endpoint, user, networkAccess, deployer, fileService); err != nil {
			return err
		}

		if stack.Type == portainer.DockerComposeStack || stack.Type == portainer.DockerSwarmStack {
			if err := stackutils.ValidateComposeURLs(ctx, stack, fileService); err != nil {
				return err
			}
		}

		switch stack.Type {
		case portainer.DockerComposeStack:
			if stackutils.IsRelativePathStack(stack) {
				err = deployer.DeployRemoteComposeStack(ctx, user.ID, stack, endpoint, registries, true, true, forceRecreate)
			} else {
				err = deployer.DeployComposeStack(ctx, stack, endpoint, registries, true, true, forceRecreate)
			}

			if err != nil {
				return errors.WithMessagef(err, "failed to deploy a docker compose stack %v", stack.ID)
			}
		case portainer.DockerSwarmStack:
			if stackutils.IsRelativePathStack(stack) {
				err = deployer.DeployRemoteSwarmStack(ctx, user.ID, stack, endpoint, registries, true, true)
			} else {
				err = deployer.DeploySwarmStack(ctx, stack, endpoint, registries, true, true)
			}
			if err != nil {
				return errors.WithMessagef(err, "failed to deploy a docker compose stack %v", stack.ID)
			}
		case portainer.KubernetesStack:
			log.Debug().Int("stack_id", int(stack.ID)).Msg("deploying a kube app")

			if err := deployer.DeployKubernetesStack(ctx, stack, endpoint, user); err != nil {
				return errors.WithMessagef(err, "failed to deploy a kubernetes app stack %v", stack.ID)
			}
		default:
			return errors.Errorf("cannot update stack, type %v is unsupported", stack.Type)
		}

		return nil
	}

	redeployStack := func(storedStack *portainer.Stack) error {
		// Validate and deploy the same resolved content; the stored stack stays unresolved
		stack := storedStack
		if stack.Type == portainer.DockerComposeStack || stack.Type == portainer.DockerSwarmStack {
			var err error
			if stack, err = deployer.ResolveStackSecrets(ctx, storedStack); err != nil {
				return err
			}
		}

		// The deployment status stores this error, which can quote resolved values
		redactor := NewSecretRedactor(storedStack, stack)

		return redactor.Redact(deployResolvedStack(ContextWithSecretRedactor(ctx, redactor), stack))
	}

	// GitOps and webhook deployments always pull images
	run := updatehistory.FromContext(ctx).Begin(ctx, endpoint, stack, updatehistory.Options{Trigger: trigger, Actor: updatehistory.System, Repull: true})
	defer run.Release(ctx)

	history := deployhistory.FromContext(ctx).Begin(ctx, stack, deployhistory.Attempt{
		Action:  portainer.StackDeploymentActionRedeploy,
		Trigger: deployhistory.TriggerFromImageUpdate(trigger),
		Actor:   deployhistory.System,
	})
	defer history.Release()

	deployErr := redeployStack(stack)
	run.Finish(ctx, deployErr)
	history.Finish(deployErr)
	if deployErr != nil {
		stack.CurrentDeploymentInfo = previousDeploymentInfo
	}

	if err := datastore.UpdateTx(func(tx dataservices.DataStoreTx) error {
		stack.UpdateDate = time.Now().Unix()

		stackutils.UpdateStackStatusFromDeploymentResult(stack, deployErr)
		if err := stackutils.KeepStoredImagePinsTx(tx, stack); err != nil {
			return err
		}
		if err := tx.Stack().Update(stack.ID, stack); err != nil {
			return err
		}

		if deployErr != nil {
			return nil
		}

		newHash := gitConfig.ConfigHash

		return workflows.UpdateArtifactFileForStack(tx, stack.WorkflowID, stack.ID, gitSrc.ID, func(a *portainer.ArtifactFile) {
			a.Hash = newHash
			a.RefStatus = portainer.SourceStatusHealthy
			a.RefError = ""
			a.PathStatus = portainer.SourceStatusHealthy
			a.PathError = ""
		})
	}); err != nil {
		return errors.WithMessagef(err, "failed to update the stack %v", stack.ID)
	}

	return nil
}

type erroredSwarmStack struct {
	stack    portainer.Stack
	endpoint *portainer.Endpoint
}

// ReconcileSwarmStackStatus flips errored Swarm stacks back to active once their live services recover.
func ReconcileSwarmStackStatus(ctx context.Context, datastore dataservices.DataStore, swarmStackManager portainer.SwarmStackManager) error {
	var erroredStacks []erroredSwarmStack

	if err := datastore.ViewTx(func(tx dataservices.DataStoreTx) error {
		stacks, err := tx.Stack().ReadAll(func(stack portainer.Stack) bool {
			return stack.Type == portainer.DockerSwarmStack && stack.Status == portainer.StackStatusError
		})
		if err != nil {
			return err
		}

		for _, stack := range stacks {
			endpoint, err := tx.Endpoint().Endpoint(stack.EndpointID)
			if err != nil {
				log.Warn().Err(err).Int("stack_id", int(stack.ID)).Msg("Failed to find the environment for stack status check")
				continue
			}

			erroredStacks = append(erroredStacks, erroredSwarmStack{stack: stack, endpoint: endpoint})
		}

		return nil
	}); err != nil {
		return errors.WithMessage(err, "failed to list errored swarm stacks")
	}

	for _, es := range erroredStacks {
		running, err := swarmStackManager.CheckRunningStatus(ctx, &es.stack, es.endpoint)
		if err != nil {
			log.Warn().Err(err).Int("stack_id", int(es.stack.ID)).Msg("Failed to check swarm stack status")
			continue
		}

		if !running {
			continue
		}

		if err := datastore.UpdateTx(func(tx dataservices.DataStoreTx) error {
			current, err := tx.Stack().Read(es.stack.ID)
			if err != nil {
				return err
			}

			if current.Status != portainer.StackStatusError {
				return nil
			}

			stackutils.UpdateStackStatusFromDeploymentResult(current, nil)

			return tx.Stack().Update(current.ID, current)
		}); err != nil {
			log.Error().Err(err).Int("stack_id", int(es.stack.ID)).Msg("Failed to update stack status after recovery")
		}
	}

	return nil
}

func getUserRegistries(datastore dataservices.DataStore, user *portainer.User, endpointID portainer.EndpointID) ([]portainer.Registry, error) {
	registries, err := datastore.Registry().ReadAll()
	if err != nil {
		return nil, errors.WithMessage(err, "unable to retrieve registries from the database")
	}

	if user.Role == portainer.AdministratorRole {
		return registries, nil
	}

	userMemberships, err := datastore.TeamMembership().TeamMembershipsByUserID(user.ID)
	if err != nil {
		return nil, errors.WithMessagef(err, "failed to fetch memberships of the stack author [%s]", user.Username)
	}

	filteredRegistries := make([]portainer.Registry, 0, len(registries))
	for _, registry := range registries {
		if security.AuthorizedRegistryAccess(&registry, user, userMemberships, endpointID) {
			filteredRegistries = append(filteredRegistries, registry)
		}
	}

	return filteredRegistries, nil
}

func isEnvironmentOnline(endpoint *portainer.Endpoint) bool {
	if endpoint.Type != portainer.AgentOnDockerEnvironment &&
		endpoint.Type != portainer.AgentOnKubernetesEnvironment {
		return true
	}

	tlsConfig, err := crypto.CreateTLSConfigurationFromDisk(endpoint.TLSConfig)
	if err != nil {
		return false
	}

	_, _, err = agent.GetAgentVersionAndPlatform(endpoint.URL, tlsConfig)
	return err == nil
}

// CheckoutWait bounds how long a deployment waits for the Git checkout of a stack
// while another fetch replaces it.
const CheckoutWait = 2 * time.Minute

func stackDeploying(datastore dataservices.DataStore, stackID portainer.StackID) (bool, error) {
	deploying := false
	err := datastore.ViewTx(func(tx dataservices.DataStoreTx) error {
		stored, err := tx.Stack().Read(stackID)
		if err != nil {
			return err
		}
		deploying = stored.Status == portainer.StackStatusDeploying

		return nil
	})

	return deploying, err
}

// checkManifestTarget returns an error when the stack's portainer.yml names a deployment
// target other than the environment the stack runs on
func checkManifestTarget(stack *portainer.Stack, src *portainer.Source, configFilePath string, endpoint *portainer.Endpoint) error {
	if stack.ProjectPath == "" {
		return nil
	}

	// A manifest that cannot be read is reported where the deployment reads it, as before
	config, found, err := stackutils.LoadPortainerStackConfigForFile(stack.ProjectPath, configFilePath)
	if err != nil || !found {
		return nil //nolint:nilerr // see above
	}

	return targets.CheckStack(src, config.Deploy.Environment, stack, endpoint)
}
