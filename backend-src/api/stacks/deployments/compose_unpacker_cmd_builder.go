package deployments

import (
	"errors"
	"fmt"
	"strings"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	gittypes "github.com/portainer/portainer/api/git/types"
	"github.com/portainer/portainer/api/internal/registryutils"

	"github.com/segmentio/encoding/json"
)

type StackRemoteOperation string

const (
	OperationDeploy        StackRemoteOperation = "compose-deploy"
	OperationUndeploy      StackRemoteOperation = "compose-undeploy"
	OperationComposeStart  StackRemoteOperation = "compose-start"
	OperationComposeStop   StackRemoteOperation = "compose-stop"
	OperationSwarmDeploy   StackRemoteOperation = "swarm-deploy"
	OperationSwarmUndeploy StackRemoteOperation = "swarm-undeploy"
	OperationSwarmStart    StackRemoteOperation = "swarm-start"
	OperationSwarmStop     StackRemoteOperation = "swarm-stop"
)

// positionalArgsSeparator ends the unpacker options: Compose file names come from the repository,
// and the unpacker would read one shaped like --env=... or -v as an option
const positionalArgsSeparator = "--"

const (
	UnpackerCmdDeploy        = "deploy"
	UnpackerCmdUndeploy      = "undeploy"
	UnpackerCmdSwarmDeploy   = "swarm-deploy"
	UnpackerCmdSwarmUndeploy = "swarm-undeploy"
)

type unpackerCmdBuilderOptions struct {
	pullImage              bool
	prune                  bool
	forceRecreate          bool
	keepFiles              bool
	flat                   bool
	sourceDir              string
	deploymentDir          string
	cleanupDeploymentFiles bool
	composeDestination     string
	registries             []portainer.Registry
	gitConfig              *gittypes.RepoConfig
	// gitCommit pins the deployed commit to the one Vessel validated
	gitCommit string
	// inputFile is where the unpacker reads values that must stay off its command line
	inputFile string
}

type buildCmdFunc func(stack *portainer.Stack, opts unpackerCmdBuilderOptions, registries []string) []string

var funcmap = map[StackRemoteOperation]buildCmdFunc{
	OperationDeploy:        buildDeployCmd,
	OperationUndeploy:      buildUndeployCmd,
	OperationComposeStart:  buildComposeStartCmd,
	OperationComposeStop:   buildComposeStopCmd,
	OperationSwarmDeploy:   buildSwarmDeployCmd,
	OperationSwarmUndeploy: buildSwarmUndeployCmd,
	OperationSwarmStart:    buildSwarmStartCmd,
	OperationSwarmStop:     buildSwarmStopCmd,
}

// build the unpacker cmd for stack based on stackOperation. The returned input holds the
// stack environment, which can contain resolved secrets: it must reach the unpacker at
// opts.inputFile, never on the command line that docker inspect shows.
func (d *stackDeployer) buildUnpackerCmdForStack(stack *portainer.Stack, operation StackRemoteOperation, opts unpackerCmdBuilderOptions) (cmd []string, input []byte, err error) {
	fn := funcmap[operation]
	if fn == nil {
		return nil, nil, fmt.Errorf("unknown stack operation %s", operation)
	}

	if operationResolvesSecrets(operation) {
		if input, err = buildUnpackerInput(stack.Env); err != nil {
			return nil, nil, err
		}
	}

	if input == nil {
		opts.inputFile = ""
	} else if opts.inputFile == "" {
		return nil, nil, errors.New("no path for the unpacker input")
	}

	registriesStrings := generateRegistriesStrings(opts.registries, d.dataStore)

	return fn(stack, opts, registriesStrings), input, nil
}

// deploy [-u username -p password] [--skip-tls-verify] [--force-recreate] [-r] [-k] [--input-file=<path>] [--git-commit=<sha>] <git-repo-url> <ref> <project-name> <destination> <compose-file-path> [<more-file-paths>...]
func buildDeployCmd(stack *portainer.Stack, opts unpackerCmdBuilderOptions, registries []string) []string {
	cmd := []string{UnpackerCmdDeploy}
	cmd = appendGitAuthIfNeeded(cmd, opts.gitConfig)
	cmd = appendSkipTLSVerifyIfNeeded(cmd, opts.gitConfig)
	cmd = appendForceRecreateIfNeeded(cmd, opts.forceRecreate)
	cmd = appendFlatIfNeeded(cmd, opts.flat)
	cmd = appendKeepFilesIfNeeded(cmd, opts.keepFiles)
	cmd = appendSourceDirIfNeeded(cmd, opts.sourceDir)
	cmd = appendDeploymentDirIfNeeded(cmd, opts.deploymentDir)
	cmd = appendCleanupDeploymentFilesIfNeeded(cmd, opts.cleanupDeploymentFiles)

	if opts.prune {
		cmd = append(cmd, "-r")
	}

	cmd = appendInputFileIfNeeded(cmd, opts.inputFile)
	cmd = appendGitCommitIfNeeded(cmd, opts.gitCommit)
	cmd = append(cmd, registries...)
	cmd = append(cmd, positionalArgsSeparator,
		opts.gitConfig.URL,
		opts.gitConfig.ReferenceName,
		stack.Name,
		opts.composeDestination,
		stack.EntryPoint,
	)

	return append(cmd, stack.AdditionalFiles...)
}

// undeploy [-u username -p password] [-k] <git-repo-url> <project-name> <destination> <compose-file-path> [<more-file-paths>...]
func buildUndeployCmd(stack *portainer.Stack, opts unpackerCmdBuilderOptions, registries []string) []string {
	cmd := []string{UnpackerCmdUndeploy}
	cmd = appendGitAuthIfNeeded(cmd, opts.gitConfig)
	cmd = appendFlatIfNeeded(cmd, opts.flat)
	cmd = appendKeepFilesIfNeeded(cmd, opts.keepFiles)
	cmd = append(cmd, positionalArgsSeparator, opts.gitConfig.URL,
		stack.Name,
		opts.composeDestination,
		stack.EntryPoint,
	)

	return append(cmd, stack.AdditionalFiles...)
}

// deploy [-u username -p password] [--skip-tls-verify] [-k] [--input-file=<path>] [--git-commit=<sha>] <git-repo-url> <project-name> <destination> <compose-file-path> [<more-file-paths>...]
func buildComposeStartCmd(stack *portainer.Stack, opts unpackerCmdBuilderOptions, registries []string) []string {
	cmd := []string{UnpackerCmdDeploy}
	cmd = appendGitAuthIfNeeded(cmd, opts.gitConfig)
	cmd = appendSkipTLSVerifyIfNeeded(cmd, opts.gitConfig)
	cmd = appendFlatIfNeeded(cmd, opts.flat)
	cmd = append(cmd, "-k")
	cmd = appendSourceDirIfNeeded(cmd, opts.sourceDir)
	cmd = appendDeploymentDirIfNeeded(cmd, opts.deploymentDir)
	cmd = appendCleanupDeploymentFilesIfNeeded(cmd, opts.cleanupDeploymentFiles)
	cmd = appendInputFileIfNeeded(cmd, opts.inputFile)
	cmd = appendGitCommitIfNeeded(cmd, opts.gitCommit)
	cmd = append(cmd, registries...)
	cmd = append(cmd, positionalArgsSeparator, opts.gitConfig.URL,
		opts.gitConfig.ReferenceName,
		stack.Name,
		opts.composeDestination,
		stack.EntryPoint,
	)

	return append(cmd, stack.AdditionalFiles...)
}

// undeploy [-u username -p password] [-k] <git-repo-url> <project-name> <destination> <compose-file-path> [<more-file-paths>...]
func buildComposeStopCmd(stack *portainer.Stack, opts unpackerCmdBuilderOptions, registries []string) []string {
	cmd := []string{UnpackerCmdUndeploy}
	cmd = appendGitAuthIfNeeded(cmd, opts.gitConfig)
	cmd = appendFlatIfNeeded(cmd, opts.flat)
	cmd = append(cmd,
		"-k",
		positionalArgsSeparator,
		opts.gitConfig.URL,
		stack.Name,
		opts.composeDestination,
		stack.EntryPoint,
	)

	return append(cmd, stack.AdditionalFiles...)
}

// swarm-deploy [-u username -p password] [--skip-tls-verify] [--force-recreate] [-f] [-r] [-k] [--input-file=<path>] [--git-commit=<sha>] <git-repo-url> <git-ref> <project-name> <destination> <compose-file-path> [<more-file-paths>...]
func buildSwarmDeployCmd(stack *portainer.Stack, opts unpackerCmdBuilderOptions, registries []string) []string {
	cmd := []string{UnpackerCmdSwarmDeploy}
	cmd = appendGitAuthIfNeeded(cmd, opts.gitConfig)
	cmd = appendSkipTLSVerifyIfNeeded(cmd, opts.gitConfig)
	cmd = appendForceRecreateIfNeeded(cmd, opts.forceRecreate)
	cmd = appendFlatIfNeeded(cmd, opts.flat)
	cmd = appendKeepFilesIfNeeded(cmd, opts.keepFiles)
	cmd = appendSourceDirIfNeeded(cmd, opts.sourceDir)
	cmd = appendDeploymentDirIfNeeded(cmd, opts.deploymentDir)
	cmd = appendCleanupDeploymentFilesIfNeeded(cmd, opts.cleanupDeploymentFiles)
	if opts.pullImage {
		cmd = append(cmd, "-f")
	}

	if opts.prune {
		cmd = append(cmd, "-r")
	}

	cmd = appendInputFileIfNeeded(cmd, opts.inputFile)
	cmd = appendGitCommitIfNeeded(cmd, opts.gitCommit)
	cmd = append(cmd, registries...)
	cmd = append(cmd, positionalArgsSeparator, opts.gitConfig.URL,
		opts.gitConfig.ReferenceName,
		stack.Name,
		opts.composeDestination,
		stack.EntryPoint,
	)

	return append(cmd, stack.AdditionalFiles...)
}

// swarm-undeploy [-k] <project-name> <destination>
func buildSwarmUndeployCmd(stack *portainer.Stack, opts unpackerCmdBuilderOptions, registries []string) []string {
	cmd := []string{UnpackerCmdSwarmUndeploy}
	cmd = appendFlatIfNeeded(cmd, opts.flat)
	cmd = appendKeepFilesIfNeeded(cmd, opts.keepFiles)
	return append(cmd, stack.Name, opts.composeDestination)
}

// swarm-deploy [-u username -p password] [-f] [-r] [-k] [--skip-tls-verify] [--input-file=<path>] [--git-commit=<sha>] <git-repo-url> <project-name> <destination> <compose-file-path> [<more-file-paths>...]
func buildSwarmStartCmd(stack *portainer.Stack, opts unpackerCmdBuilderOptions, registries []string) []string {
	cmd := []string{UnpackerCmdSwarmDeploy, "-f", "-r"}
	cmd = appendSkipTLSVerifyIfNeeded(cmd, opts.gitConfig)
	cmd = appendFlatIfNeeded(cmd, opts.flat)
	cmd = append(cmd, "-k")
	cmd = appendSourceDirIfNeeded(cmd, opts.sourceDir)
	cmd = appendDeploymentDirIfNeeded(cmd, opts.deploymentDir)
	cmd = appendCleanupDeploymentFilesIfNeeded(cmd, opts.cleanupDeploymentFiles)
	cmd = appendInputFileIfNeeded(cmd, opts.inputFile)
	cmd = appendGitCommitIfNeeded(cmd, opts.gitCommit)
	cmd = append(cmd, registries...)
	cmd = append(cmd, positionalArgsSeparator, opts.gitConfig.URL,
		opts.gitConfig.ReferenceName,
		stack.Name,
		opts.composeDestination,
		stack.EntryPoint,
	)

	return append(cmd, stack.AdditionalFiles...)
}

// swarm-undeploy [-k] <project-name> <destination>
func buildSwarmStopCmd(stack *portainer.Stack, opts unpackerCmdBuilderOptions, registries []string) []string {
	cmd := []string{UnpackerCmdSwarmUndeploy}
	cmd = appendFlatIfNeeded(cmd, opts.flat)
	return append(cmd, "-k", stack.Name, opts.composeDestination)
}

func appendGitAuthIfNeeded(cmd []string, gc *gittypes.RepoConfig) []string {
	if gc == nil || gc.Authentication == nil || gc.Authentication.Password == "" {
		return cmd
	}

	return append(cmd, "-u", gc.Authentication.Username, "-p", gc.Authentication.Password)
}

func appendSkipTLSVerifyIfNeeded(cmd []string, gc *gittypes.RepoConfig) []string {
	if gc == nil || !gc.TLSSkipVerify {
		return cmd
	}

	return append(cmd, "--skip-tls-verify")
}

func appendForceRecreateIfNeeded(cmd []string, forceRecreate bool) []string {
	if forceRecreate {
		cmd = append(cmd, "--force-recreate")
	}

	return cmd
}

func appendKeepFilesIfNeeded(cmd []string, keepFiles bool) []string {
	if keepFiles {
		cmd = append(cmd, "-k")
	}

	return cmd
}

func appendFlatIfNeeded(cmd []string, flat bool) []string {
	if flat {
		cmd = append(cmd, "--flat")
	}

	return cmd
}

func appendSourceDirIfNeeded(cmd []string, sourceDir string) []string {
	if sourceDir != "" {
		cmd = append(cmd, "--source-dir", sourceDir)
	}

	return cmd
}

func appendDeploymentDirIfNeeded(cmd []string, deploymentDir string) []string {
	if deploymentDir != "" {
		cmd = append(cmd, "--deployment-dir", deploymentDir)
	}

	return cmd
}

func appendCleanupDeploymentFilesIfNeeded(cmd []string, cleanup bool) []string {
	if cleanup {
		cmd = append(cmd, "--cleanup-deployment-files")
	}

	return cmd
}

func appendInputFileIfNeeded(cmd []string, inputFile string) []string {
	if inputFile != "" {
		cmd = append(cmd, "--input-file="+inputFile)
	}

	return cmd
}

func appendGitCommitIfNeeded(cmd []string, commit string) []string {
	if commit != "" {
		cmd = append(cmd, "--git-commit="+commit)
	}

	return cmd
}

func generateRegistriesStrings(registries []portainer.Registry, dataStore dataservices.DataStore) []string {
	cmds := []string{}

	for _, registry := range registries {
		if registry.Authentication {
			if err := registryutils.EnsureRegTokenValid(dataStore, &registry); err != nil {
				continue
			}

			username, password, err := registryutils.GetRegEffectiveCredential(&registry)
			if err != nil {
				continue
			}

			cmds = append(cmds, fmt.Sprintf("--registry=%s:%s:%s", username, password, registry.URL))
		}
	}

	return cmds
}

// unpackerInput is the JSON the unpacker reads from --input-file
type unpackerInput struct {
	Env []string `json:"env"`
}

// buildUnpackerInput returns nil when there is nothing to pass
func buildUnpackerInput(env []portainer.Pair) ([]byte, error) {
	entries := make([]string, 0, len(env))
	for _, pair := range env {
		// The unpacker rejects entries without a name, like Compose would
		if strings.TrimSpace(pair.Name) == "" {
			continue
		}

		entries = append(entries, pair.Name+"="+pair.Value)
	}

	if len(entries) == 0 {
		return nil, nil
	}

	return json.Marshal(unpackerInput{Env: entries})
}
