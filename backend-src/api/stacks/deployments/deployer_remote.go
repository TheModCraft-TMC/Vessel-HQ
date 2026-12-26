package deployments

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/dataservices/source"
	"github.com/portainer/portainer/api/docker/images"
	"github.com/portainer/portainer/api/filesystem"
	gittypes "github.com/portainer/portainer/api/git/types"
	"github.com/portainer/portainer/api/gitops/workflows"
	"github.com/portainer/portainer/api/logs"
	"github.com/portainer/portainer/api/stacks/stackutils"
	"github.com/portainer/portainer/pkg/librand"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/swarm"
	"github.com/moby/moby/api/types/system"
	dockerclient "github.com/moby/moby/client"
	"github.com/pkg/errors"
	"github.com/rs/zerolog/log"
	"github.com/segmentio/encoding/json"
)

const (
	// The image must support --git-commit and --input-file
	defaultUnpackerImage       = "themodcrafttmc/compose-unpacker:2.39.3.2.4"
	composeUnpackerImageEnvVar = "COMPOSE_UNPACKER_IMAGE"
	composePathPrefix          = "portainer-compose-unpacker"
	unpackerRemoveTimeout      = time.Minute

	// The input is copied into the unpacker container, outside any bind mount, before it
	// starts; the unpacker deletes it after reading and the container is removed afterwards
	unpackerInputDirPrefix = "/vessel-unpacker-input-"
	unpackerInputFileName  = "input.json"
)

type RemoteStackDeployer interface {
	// compose
	DeployRemoteComposeStack(ctx context.Context, userId portainer.UserID, stack *portainer.Stack, endpoint *portainer.Endpoint, registries []portainer.Registry, prune bool, forcePullImage bool, forceRecreate bool) error
	UndeployRemoteComposeStack(ctx context.Context, userId portainer.UserID, stack *portainer.Stack, endpoint *portainer.Endpoint) error
	StartRemoteComposeStack(ctx context.Context, userId portainer.UserID, stack *portainer.Stack, endpoint *portainer.Endpoint, registries []portainer.Registry) error
	StopRemoteComposeStack(ctx context.Context, userId portainer.UserID, stack *portainer.Stack, endpoint *portainer.Endpoint) error
	// swarm
	DeployRemoteSwarmStack(ctx context.Context, userId portainer.UserID, stack *portainer.Stack, endpoint *portainer.Endpoint, registries []portainer.Registry, prune bool, pullImage bool) error
	UndeployRemoteSwarmStack(ctx context.Context, userId portainer.UserID, stack *portainer.Stack, endpoint *portainer.Endpoint) error
	StartRemoteSwarmStack(ctx context.Context, userId portainer.UserID, stack *portainer.Stack, endpoint *portainer.Endpoint, registries []portainer.Registry) error
	StopRemoteSwarmStack(ctx context.Context, userId portainer.UserID, stack *portainer.Stack, endpoint *portainer.Endpoint) error
}

// Deploy a compose stack on remote environment using a https://github.com/portainer/compose-unpacker container
func (d *stackDeployer) DeployRemoteComposeStack(
	ctx context.Context,
	userId portainer.UserID,
	stack *portainer.Stack,
	endpoint *portainer.Endpoint,
	registries []portainer.Registry,
	prune bool,
	forcePullImage bool,
	forceRecreate bool,
) error {
	d.lock.Lock()
	defer d.lock.Unlock()

	options := portainer.ComposeOptions{Registries: registries}

	// --force-recreate doesn't pull updated images
	if forcePullImage {
		resolvedStack, err := stackWithResolvedSecrets(ctx, d.dataStore, stack)
		if err != nil {
			return err
		}

		redactor := NewSecretRedactor(stack, resolvedStack)
		if err := d.composeStackManager.Pull(ctx, resolvedStack, endpoint, options); err != nil {
			return redactor.Redact(err)
		}

		// Deploy what was pulled, without reading Vault again, and redact what the unpacker prints
		ctx = ContextWithSecretRedactor(ctx, redactor)
		stack = resolvedStack
	}

	return d.remoteStack(
		ctx,
		userId,
		stack,
		endpoint,
		OperationDeploy,
		unpackerCmdBuilderOptions{
			forceRecreate: forceRecreate,
			registries:    registries,
			prune:         prune,
		},
	)
}

// Undeploy a compose stack on remote environment using a https://github.com/portainer/compose-unpacker container
func (d *stackDeployer) UndeployRemoteComposeStack(
	ctx context.Context,
	userId portainer.UserID,
	stack *portainer.Stack,
	endpoint *portainer.Endpoint,
) error {
	d.lock.Lock()
	defer d.lock.Unlock()

	return d.remoteStack(ctx, userId, stack, endpoint, OperationUndeploy, unpackerCmdBuilderOptions{})
}

// Start a compose stack on remote environment using a https://github.com/portainer/compose-unpacker container
func (d *stackDeployer) StartRemoteComposeStack(
	ctx context.Context,
	userId portainer.UserID,
	stack *portainer.Stack,
	endpoint *portainer.Endpoint,
	registries []portainer.Registry,
) error {
	return d.remoteStack(
		ctx,
		userId,
		stack,
		endpoint,
		OperationComposeStart,
		unpackerCmdBuilderOptions{
			registries: registries,
		},
	)
}

// Stop a compose stack on remote environment using a https://github.com/portainer/compose-unpacker container
func (d *stackDeployer) StopRemoteComposeStack(
	ctx context.Context,
	userId portainer.UserID,
	stack *portainer.Stack,
	endpoint *portainer.Endpoint,
) error {
	return d.remoteStack(ctx, userId, stack, endpoint, OperationComposeStop, unpackerCmdBuilderOptions{})
}

// Deploy a swarm stack on remote environment using a https://github.com/portainer/compose-unpacker container
func (d *stackDeployer) DeployRemoteSwarmStack(
	ctx context.Context,
	userId portainer.UserID,
	stack *portainer.Stack,
	endpoint *portainer.Endpoint,
	registries []portainer.Registry,
	prune bool,
	pullImage bool,
) error {
	d.lock.Lock()
	defer d.lock.Unlock()

	return d.remoteStack(ctx, userId, stack, endpoint, OperationSwarmDeploy, unpackerCmdBuilderOptions{
		pullImage:     pullImage,
		prune:         prune,
		forceRecreate: pullImage || (stack.AutoUpdate != nil && stack.AutoUpdate.ForceUpdate),
		registries:    registries,
	})
}

// Undeploy a swarm stack on remote environment using a https://github.com/portainer/compose-unpacker container
func (d *stackDeployer) UndeployRemoteSwarmStack(
	ctx context.Context,
	userId portainer.UserID,
	stack *portainer.Stack,
	endpoint *portainer.Endpoint,
) error {
	d.lock.Lock()
	defer d.lock.Unlock()

	return d.remoteStack(ctx, userId, stack, endpoint, OperationSwarmUndeploy, unpackerCmdBuilderOptions{})
}

// Start a swarm stack on remote environment using a https://github.com/portainer/compose-unpacker container
func (d *stackDeployer) StartRemoteSwarmStack(
	ctx context.Context,
	userId portainer.UserID,
	stack *portainer.Stack,
	endpoint *portainer.Endpoint,
	registries []portainer.Registry,
) error {
	return d.remoteStack(
		ctx,
		userId,
		stack,
		endpoint,
		OperationSwarmStart,
		unpackerCmdBuilderOptions{registries: registries},
	)
}

// Stop a swarm stack on remote environment using a https://github.com/portainer/compose-unpacker container
func (d *stackDeployer) StopRemoteSwarmStack(
	ctx context.Context,
	userId portainer.UserID,
	stack *portainer.Stack,
	endpoint *portainer.Endpoint,
) error {
	return d.remoteStack(
		ctx,
		userId,
		stack,
		endpoint,
		OperationSwarmStop,
		unpackerCmdBuilderOptions{},
	)
}

// Does all the heavy lifting:
// * connect to env
// * build the args for compose-unpacker
// * deploy compose-unpacker container
// * wait for deployment to end
// * gather deployment logs and bubble them up
func (d *stackDeployer) remoteStack(ctx context.Context, userID portainer.UserID, stack *portainer.Stack, endpoint *portainer.Endpoint, operation StackRemoteOperation, opts unpackerCmdBuilderOptions) (err error) {
	// The unpacker output quotes resolved values: redact the callers' secrets and the ones resolved here
	redactor := secretRedactorFromContext(ctx)
	defer func() { err = redactor.Redact(err) }()
	// stack is the resolved copy by then, also when the caller resolved it
	defer func() {
		if err == nil && operationResolvesSecrets(operation) {
			d.recordSecretVersions(stack)
		}
	}()

	if operationResolvesSecrets(operation) {
		resolvedStack, err := stackWithResolvedSecrets(ctx, d.dataStore, stack)
		if err != nil {
			return err
		}
		redactor = redactor.merge(NewSecretRedactor(stack, resolvedStack))
		stack = resolvedStack
	}

	if stack.WorkflowID != 0 && opts.gitConfig == nil {
		if err := d.dataStore.ViewTx(func(tx dataservices.DataStoreTx) error {
			user, err := tx.User().Read(userID)
			if err != nil {
				return err
			}

			memberships, err := tx.TeamMembership().TeamMembershipsByUserID(userID)
			if err != nil {
				return err
			}

			userContext := source.NewUserContext(user, memberships)
			src, file, err := workflows.GitSourceAndArtifactForStack(tx, userContext, stack.WorkflowID, stack.ID)
			if err != nil {
				return errors.Wrap(err, "failed to load git config for remote stack")
			}

			if src != nil {
				opts.gitConfig = workflows.MergeSourceAndFile(src, file)
			}
			return nil
		}); err != nil {
			return err
		}
	}

	if stackutils.IsRelativePathStack(stack) {
		// Relative bind mounts can depend on user-managed files that are not tracked by Git.
		opts.keepFiles = true
		opts.flat = true
		foundConfig, err := applyRelativePathStackConfig(stack, &opts)
		if err != nil {
			return err
		}
		if requiresPortainerStackConfig(operation) && !foundConfig {
			return fmt.Errorf("%s is required before relative path volumes can pull Git content to the target environment", stackutils.PortainerStackConfigFile)
		}

		if requiresPortainerStackConfig(operation) {
			// Deploy the commit whose local checkout was validated, not whatever the reference points to now
			if opts.gitCommit, err = validatedGitCommit(stack, opts.gitConfig); err != nil {
				return err
			}
		}
	}

	cli, err := d.createDockerClient(ctx, endpoint)
	if err != nil {
		return errors.WithMessage(err, "unable to create docker client")
	}
	defer logs.CloseAndLogErr(cli)

	unpackerImg := getUnpackerImage()
	log.Debug().Str("unpacker_image", unpackerImg).Msg("Resolved unpacker image")

	reader, err := cli.ImagePull(ctx, unpackerImg, dockerclient.ImagePullOptions{RegistryAuth: d.resolveUnpackerRegistryAuth(unpackerImg)})
	if err != nil {
		return errors.Wrap(err, "unable to pull unpacker image")
	}
	defer logs.CloseAndLogErr(reader)
	_, _ = io.Copy(io.Discard, reader)

	infoResult, err := cli.Info(ctx, dockerclient.InfoOptions{})
	info := infoResult.Info
	if err != nil {
		return errors.Wrap(err, "unable to get agent info")
	}
	// ensure the targetSocketBindHost is changed to podman for podman environments
	targetSocketBindHost := getTargetSocketBindHost(info.OSType, endpoint.ContainerEngine)
	targetSocketBindContainer := getTargetSocketBindContainer(info.OSType)

	composeDestination := opts.composeDestination
	if composeDestination == "" {
		composeDestination = remoteComposeDestination(stack, "")
	}

	opts.composeDestination = composeDestination

	if opts.inputFile, err = newUnpackerInputPath([]string{composeDestination, targetSocketBindContainer}); err != nil {
		return err
	}

	cmd, input, err := d.buildUnpackerCmdForStack(stack, operation, opts)
	if err != nil {
		return errors.Wrap(err, "unable to build command for unpacker")
	}

	log.Debug().
		Str("image", unpackerImg).
		Str("operation", string(operation)).
		Int("stack_id", int(stack.ID)).
		Msg("running unpacker")

	unpackerContainer, err := cli.ContainerCreate(ctx, dockerclient.ContainerCreateOptions{Config: &container.Config{
		Image: unpackerImg,
		Cmd:   cmd,
	}, HostConfig: &container.HostConfig{
		Binds: []string{
			fmt.Sprintf("%s:%s", composeDestination, composeDestination),
			fmt.Sprintf("%s:%s", targetSocketBindHost, targetSocketBindContainer),
		},
	}, NetworkingConfig: nil, Platform: nil, Name: fmt.Sprintf("portainer-unpacker-%d-%s-%d", stack.ID, stack.Name, librand.Intn(100))})
	if err != nil {
		return errors.Wrap(err, "unable to create unpacker container")
	}
	defer removeUnpackerContainer(ctx, cli, unpackerContainer.ID)

	if input != nil {
		if err := copyUnpackerInput(ctx, cli, unpackerContainer.ID, opts.inputFile, input); err != nil {
			return err
		}
	}

	if _, err := cli.ContainerStart(ctx, unpackerContainer.ID, dockerclient.ContainerStartOptions{}); err != nil {
		return errors.Wrap(err, "start unpacker container error")
	}

	waitResult := cli.ContainerWait(ctx, unpackerContainer.ID, dockerclient.ContainerWaitOptions{Condition: container.WaitConditionNotRunning})
	select {
	case err := <-waitResult.Error:
		if err != nil {
			return errors.Wrap(err, "An error occurred while waiting for the deployment of the stack.")
		}
	case <-waitResult.Result:
	}

	stdErr := &bytes.Buffer{}

	out, err := cli.ContainerLogs(ctx, unpackerContainer.ID, dockerclient.ContainerLogsOptions{ShowStdout: true, ShowStderr: true})
	if err != nil {
		log.Error().Err(err).Msg("unable to get logs from unpacker container")
	} else {
		if _, err := stdcopy.StdCopy(io.Discard, stdErr, out); err != nil {
			log.Warn().Err(err).Msg("unable to parse logs from unpacker container")
		} else {
			log.Info().
				Str("output", redactor.RedactString(stdErr.String())).
				Msg("Stack deployment output")
		}
	}

	statusResult, err := cli.ContainerInspect(ctx, unpackerContainer.ID, dockerclient.ContainerInspectOptions{})
	status := statusResult.Container
	if err != nil {
		return errors.Wrap(err, "fetch container information error")
	}

	if status.State.ExitCode == 0 {
		return nil
	}

	return unpackerError(stdErr.String(), status.State.ExitCode)
}

// unpackerError returns the first error the unpacker logged. Its output mixes JSON log lines
// with plain text, such as a usage error, so it is read line by line.
func unpackerError(output string, exitCode int) error {
	// An image older than defaultUnpackerImage rejects the flags with a plain usage error
	if strings.Contains(output, "unknown flag --git-commit") || strings.Contains(output, "unknown flag --input-file") {
		return fmt.Errorf("the compose-unpacker image does not support --git-commit or --input-file: set %s to %s or newer", composeUnpackerImageEnvVar, defaultUnpackerImage)
	}

	for line := range strings.Lines(output) {
		entry := struct {
			Level string
			Error string
		}{}

		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			continue
		}

		if entry.Level != "error" {
			continue
		}

		if strings.HasPrefix(entry.Error, "pinned commit ") {
			// The repository URL or reference changed without a redeploy, or the commit is gone
			return fmt.Errorf("an error occurred while running unpacker container with exit code %d: %s: pull and redeploy the stack from Git", exitCode, entry.Error)
		}

		return fmt.Errorf("an error occurred while running unpacker container with exit code %d: %s", exitCode, entry.Error)
	}

	return fmt.Errorf("an error occurred while running unpacker container with exit code %d", exitCode)
}

// Creates a docker client with 1 hour timeout
func (d *stackDeployer) createDockerClient(ctx context.Context, endpoint *portainer.Endpoint) (*dockerclient.Client, error) {
	timeout := 3600 * time.Second
	cli, err := d.ClientFactory.CreateClientWithContext(ctx, endpoint, "", &timeout)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create Docker client")
	}

	infoResult, err := cli.Info(ctx, dockerclient.InfoOptions{})
	info := infoResult.Info
	if err != nil {
		return nil, errors.Wrap(err, "unable to get agent info")
	}

	if isNotInASwarm(&info) {
		return cli, nil
	}
	defer logs.CloseAndLogErr(cli)

	nodesResult, err := cli.NodeList(ctx, dockerclient.NodeListOptions{})
	nodes := nodesResult.Items
	if err != nil {
		return nil, errors.Wrap(err, "unable to list nodes")
	}

	if len(nodes) == 0 {
		return nil, errors.New("no nodes available")
	}

	var managerNode swarm.Node
	for _, node := range nodes {
		if node.ManagerStatus != nil && node.ManagerStatus.Leader {
			managerNode = node
			break
		}
	}

	if managerNode.ID == "" {
		return nil, errors.New("no leader node available")
	}

	return d.ClientFactory.CreateClientWithContext(ctx, endpoint, managerNode.Description.Hostname, &timeout)
}

func (d *stackDeployer) unpackerImageRegistryAuth(unpackerImg string) (string, error) {
	img, err := images.ParseImage(images.ParseImageOptions{Name: unpackerImg})
	if err != nil {
		return "", err
	}

	return images.NewRegistryClient(d.dataStore).EncodedRegistryAuth(img)
}

func (d *stackDeployer) resolveUnpackerRegistryAuth(unpackerImg string) string {
	registryAuth, err := d.unpackerImageRegistryAuth(unpackerImg)
	if err != nil {
		log.Debug().
			Str("image", unpackerImg).
			Err(err).
			Msg("failed to get an encoded registry auth for the unpacker image, pulling without registry auth")

		return ""
	}

	return registryAuth
}

func getUnpackerImage() string {
	image := os.Getenv(composeUnpackerImageEnvVar)
	if image == "" {
		image = defaultUnpackerImage
	}

	return image
}

func applyRelativePathStackConfig(stack *portainer.Stack, opts *unpackerCmdBuilderOptions) (bool, error) {
	if strings.TrimSpace(stack.ProjectPath) == "" {
		return false, nil
	}

	config, found, err := stackutils.LoadPortainerStackConfigForFile(stack.ProjectPath, stack.EntryPoint)
	if err != nil || !found {
		return found, err
	}

	if config.ConfigDir != "" && config.ConfigDir != "." {
		opts.sourceDir = config.ConfigDir
	}

	if config.Deploy.DeploymentDir != "" {
		opts.deploymentDir = config.Deploy.DeploymentDir
	}
	opts.cleanupDeploymentFiles = config.Deploy.CleanupDeploymentFiles

	if config.Deploy.TargetName != "" {
		opts.composeDestination = remoteComposeDestination(stack, config.Deploy.TargetName)
	}

	return true, nil
}

// validatedGitCommit returns the commit of the local checkout that validation read:
// GitCheckoutCommit, which every clone into ProjectPath records and failed deployments do not
// revert. Stacks cloned before that field existed fall back to the commit of their last
// deployment, then to the commit in their Git config.
func validatedGitCommit(stack *portainer.Stack, gitConfig *gittypes.RepoConfig) (string, error) {
	commit := stack.GitCheckoutCommit
	if commit == "" && stack.CurrentDeploymentInfo != nil {
		commit = stack.CurrentDeploymentInfo.ConfigHash
	}

	if commit == "" && gitConfig != nil {
		commit = gitConfig.ConfigHash
	}

	if !isGitCommitID(commit) {
		return "", errors.New("the validated Git commit of this relative path stack is unknown, pull and redeploy the stack from Git")
	}

	return strings.ToLower(commit), nil
}

func isGitCommitID(commit string) bool {
	if len(commit) != 40 {
		return false
	}

	_, err := hex.DecodeString(commit)

	return err == nil
}

// removeUnpackerContainer removes the container, and the input file in it, even when ctx was
// canceled or it is still running
func removeUnpackerContainer(ctx context.Context, cli *dockerclient.Client, containerID string) {
	removeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), unpackerRemoveTimeout)
	defer cancel()

	if _, err := cli.ContainerRemove(removeCtx, containerID, dockerclient.ContainerRemoveOptions{Force: true}); err != nil {
		log.Warn().Err(err).Msg("unable to remove unpacker container")
	}
}

// newUnpackerInputPath returns a path for the input file in a new, randomly named top-level
// directory. Copying into a bind mount would write the secrets to the host, so the directory must
// not be a mount target or inside one.
func newUnpackerInputPath(mountTargets []string) (string, error) {
	dir := unpackerInputDirPrefix + strings.ToLower(rand.Text())
	if err := checkUnpackerInputDir(dir, mountTargets); err != nil {
		return "", err
	}

	// A path inside the Linux unpacker container, not on this host
	return dir + "/" + unpackerInputFileName, nil
}

func checkUnpackerInputDir(dir string, mountTargets []string) error {
	for _, target := range mountTargets {
		target = path.Clean(strings.TrimSpace(target))
		if target == "/" || dir == target || strings.HasPrefix(dir, target+"/") {
			return fmt.Errorf("the bind mount %s would expose the unpacker input on the host", target)
		}
	}

	return nil
}

// copyUnpackerInput writes the input to inputPath in the created, not yet started, container.
// Unlike the command line, the container's filesystem is not shown by docker inspect.
func copyUnpackerInput(ctx context.Context, cli *dockerclient.Client, containerID string, inputPath string, input []byte) error {
	archive, err := unpackerInputArchive(inputPath, input)
	if err != nil {
		return errors.Wrap(err, "unable to prepare the unpacker input")
	}

	if _, err := cli.CopyToContainer(ctx, containerID, dockerclient.CopyToContainerOptions{
		DestinationPath: "/",
		Content:         archive,
	}); err != nil {
		return errors.Wrap(err, "unable to copy the input into the unpacker container")
	}

	return nil
}

// unpackerInputArchive returns a tar archive, extracted at "/", that creates inputPath
func unpackerInputArchive(inputPath string, input []byte) (io.Reader, error) {
	buf := &bytes.Buffer{}
	tw := tar.NewWriter(buf)

	if err := tw.WriteHeader(&tar.Header{
		Typeflag: tar.TypeDir,
		Name:     strings.TrimPrefix(path.Dir(inputPath), "/") + "/",
		Mode:     0o700,
	}); err != nil {
		return nil, err
	}

	if err := tw.WriteHeader(&tar.Header{
		Typeflag: tar.TypeReg,
		Name:     strings.TrimPrefix(inputPath, "/"),
		Mode:     0o600,
		Size:     int64(len(input)),
	}); err != nil {
		return nil, err
	}

	if _, err := tw.Write(input); err != nil {
		return nil, err
	}

	if err := tw.Close(); err != nil {
		return nil, err
	}

	return buf, nil
}

func requiresPortainerStackConfig(operation StackRemoteOperation) bool {
	switch operation {
	case OperationDeploy, OperationComposeStart, OperationSwarmDeploy, OperationSwarmStart:
		return true
	default:
		return false
	}
}

func operationResolvesSecrets(operation StackRemoteOperation) bool {
	switch operation {
	case OperationDeploy, OperationComposeStart, OperationSwarmDeploy, OperationSwarmStart:
		return true
	default:
		return false
	}
}

func remoteComposeDestination(stack *portainer.Stack, targetName string) string {
	if stackutils.IsRelativePathStack(stack) {
		return relativeStackDestination(stack.FilesystemPath, targetName)
	}

	return filesystem.JoinPaths(stack.ProjectPath, composePathPrefix)
}

func relativeStackDestination(filesystemPath string, targetName string) string {
	destination := strings.TrimSpace(filesystemPath)
	if strings.TrimSpace(targetName) == "" {
		return destination
	}

	destination = filepath.Clean(destination)
	if filepath.Base(destination) == targetName {
		return destination
	}

	return filesystem.JoinPaths(destination, targetName)
}

func getTargetSocketBindHost(osType string, containerEngine string) string {
	targetSocketBind := "//./pipe/docker_engine"
	if strings.EqualFold(osType, "linux") {
		if containerEngine == portainer.ContainerEnginePodman {
			targetSocketBind = "/run/podman/podman.sock"
		} else {
			targetSocketBind = "/var/run/docker.sock"
		}
	}

	return targetSocketBind
}

func getTargetSocketBindContainer(osType string) string {
	targetSocketBind := "//./pipe/docker_engine"
	if strings.EqualFold(osType, "linux") {
		targetSocketBind = "/var/run/docker.sock"
	}

	return targetSocketBind
}

// Per https://stackoverflow.com/a/50590287 and Docker's LocalNodeState possible values
// `LocalNodeStateInactive` means the node is not in a swarm cluster
func isNotInASwarm(info *system.Info) bool {
	return info.Swarm.LocalNodeState == swarm.LocalNodeStateInactive
}
