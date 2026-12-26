package exec

import (
	"context"
	"fmt"
	"io"
	"os"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/http/proxy"
	"github.com/portainer/portainer/api/stacks/stackutils"
	"github.com/portainer/portainer/pkg/libstack"
)

// ComposeStackManager is a wrapper for docker-compose binary
type ComposeStackManager struct {
	deployer     libstack.Deployer
	proxyManager *proxy.Manager
}

// NewComposeStackManager returns a Compose stack manager
func NewComposeStackManager(deployer libstack.Deployer, proxyManager *proxy.Manager) *ComposeStackManager {
	return &ComposeStackManager{
		deployer:     deployer,
		proxyManager: proxyManager,
	}
}

// ComposeSyntaxMaxVersion returns the maximum supported version of the docker compose syntax
func (manager *ComposeStackManager) ComposeSyntaxMaxVersion() string {
	return portainer.ComposeSyntaxMaxVersion
}

// Up builds, (re)creates and starts containers in the background. Wraps `docker-compose up -d` command
func (manager *ComposeStackManager) Up(ctx context.Context, stack *portainer.Stack, endpoint *portainer.Endpoint, options portainer.ComposeUpOptions) error {
	url, proxy, err := fetchEndpointProxy(manager.proxyManager, endpoint)
	if err != nil {
		return fmt.Errorf("failed to fetch environment proxy: %w", err)
	}

	if proxy != nil {
		defer proxy.Close()
	}

	envFilePath, removeEnvFile, err := createEnvFile(stack)
	if err != nil {
		return fmt.Errorf("failed to create env file: %w", err)
	}
	defer removeEnvFile()

	filePaths := stackutils.GetStackFilePaths(stack, true)
	if err = manager.deployer.Deploy(ctx, filePaths, libstack.DeployOptions{
		Options: libstack.Options{
			WorkingDir:      stack.ProjectPath,
			EnvFilePath:     envFilePath,
			Host:            url,
			TLSConfig:       dockerCliTLSConfig(endpoint, proxy),
			DisableBuildKit: proxy != nil,
			ProjectName:     stack.Name,
			Registries:      portainerRegistriesToAuthConfigs(options.Registries),
			ImageOverrides:  stackutils.ImageOverrides(stack),
		},
		Services:             stackutils.SelectedServices(ctx),
		ForceRecreate:        options.ForceRecreate,
		AbortOnContainerExit: options.AbortOnContainerExit,
		RemoveOrphans:        options.Prune,
	}); err != nil {
		return fmt.Errorf("failed to deploy a stack: %w", err)
	}
	return nil
}

// Run runs a one-off command on a service. Wraps `docker-compose run` command
func (manager *ComposeStackManager) Run(ctx context.Context, stack *portainer.Stack, endpoint *portainer.Endpoint, serviceName string, options portainer.ComposeRunOptions) error {
	url, proxy, err := fetchEndpointProxy(manager.proxyManager, endpoint)
	if err != nil {
		return fmt.Errorf("failed to fetch environment proxy: %w", err)
	}

	if proxy != nil {
		defer proxy.Close()
	}

	envFilePath, removeEnvFile, err := createEnvFile(stack)
	if err != nil {
		return fmt.Errorf("failed to create env file: %w", err)
	}
	defer removeEnvFile()

	filePaths := stackutils.GetStackFilePaths(stack, true)
	if err = manager.deployer.Run(ctx, filePaths, serviceName, libstack.RunOptions{
		Options: libstack.Options{
			WorkingDir:     stack.ProjectPath,
			EnvFilePath:    envFilePath,
			Host:           url,
			TLSConfig:      dockerCliTLSConfig(endpoint, proxy),
			ProjectName:    stack.Name,
			Registries:     portainerRegistriesToAuthConfigs(options.Registries),
			ImageOverrides: stackutils.ImageOverrides(stack),
		},
		Remove:   options.Remove,
		Args:     options.Args,
		Detached: options.Detached,
	}); err != nil {
		return fmt.Errorf("failed to deploy a stack: %w", err)
	}
	return nil
}

// Down stops and removes containers, networks, images, and volumes
func (manager *ComposeStackManager) Down(ctx context.Context, stack *portainer.Stack, endpoint *portainer.Endpoint) error {
	url, proxy, err := fetchEndpointProxy(manager.proxyManager, endpoint)
	if err != nil {
		return fmt.Errorf("failed to fetch environment proxy: %w", err)
	} else if proxy != nil {
		defer proxy.Close()
	}

	if err = manager.deployer.Remove(ctx, stack.Name, nil, libstack.RemoveOptions{
		Options: libstack.Options{
			WorkingDir: "",
			Host:       url,
			TLSConfig:  dockerCliTLSConfig(endpoint, proxy),
		},
	}); err != nil {
		return fmt.Errorf("failed to remove a stack: %w", err)
	}
	return nil
}

// Pull an image associated with a service defined in a docker-compose.yml or docker-stack.yml file,
// but does not start containers based on those images.
func (manager *ComposeStackManager) Pull(ctx context.Context, stack *portainer.Stack, endpoint *portainer.Endpoint, options portainer.ComposeOptions) error {
	url, proxy, err := fetchEndpointProxy(manager.proxyManager, endpoint)
	if err != nil {
		return fmt.Errorf("failed to fetch environment proxy: %w", err)
	} else if proxy != nil {
		defer proxy.Close()
	}

	envFilePath, removeEnvFile, err := createEnvFile(stack)
	if err != nil {
		return fmt.Errorf("failed to create env file: %w", err)
	}
	defer removeEnvFile()

	filePaths := stackutils.GetStackFilePaths(stack, true)
	if err = manager.deployer.Pull(ctx, filePaths, libstack.Options{
		WorkingDir:     stack.ProjectPath,
		EnvFilePath:    envFilePath,
		Host:           url,
		TLSConfig:      dockerCliTLSConfig(endpoint, proxy),
		ProjectName:    stack.Name,
		Registries:     portainerRegistriesToAuthConfigs(options.Registries),
		ImageOverrides: stackutils.ImageOverrides(stack),
	}); err != nil {
		return fmt.Errorf("failed to pull images of the stack: %w", err)
	}
	return nil
}

// NormalizeStackName returns a new stack name with unsupported characters replaced
func (manager *ComposeStackManager) NormalizeStackName(name string) string {
	return normalizeStackName(name)
}

// createEnvFile writes the stack.env file a Compose operation reads: the default .env file, then
// the stack variables. Compose files may refer to it as env_file, so it is written in the project
// folder. It holds resolved Vault values, so the caller removes it once the operation ends with
// the returned function; the project folder and backups of it never keep the values.
// The path is empty when the stack has no variables.
func createEnvFile(stack *portainer.Stack) (string, func(), error) {
	if len(stack.Env) == 0 {
		return "", func() {}, nil
	}

	envFilePath := stackutils.GeneratedEnvFilePath(stack)
	remove := func() { stackutils.RemoveGeneratedEnvFile(envFilePath) }

	// A new private file: an existing one (or a link) could keep wider permissions
	stackutils.RemoveGeneratedEnvFile(envFilePath)
	envfile, err := os.OpenFile(envFilePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", nil, err
	}

	// Validation reads the same variables (see stackutils.BuildEnvMap)
	_, err = io.WriteString(envfile, stackutils.GeneratedEnvFileMarker)
	if err == nil {
		err = stackutils.WriteStackEnvFile(envfile, stack)
	}
	if closeErr := envfile.Close(); err == nil {
		err = closeErr
	}

	if err != nil {
		remove()
		return "", nil, err
	}

	return envFilePath, remove, nil
}
