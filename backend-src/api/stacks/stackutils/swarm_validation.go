package stackutils

import (
	"context"
	"errors"
	"fmt"
	"os"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/docker"
	"github.com/portainer/portainer/api/logs"
	"github.com/portainer/portainer/pkg/libstack/swarm"

	"github.com/docker/cli/cli/compose/convert"
	swarmtypes "github.com/docker/cli/cli/compose/types"
	"github.com/docker/cli/pkg/kvfile"
	dockerclient "github.com/moby/moby/client"
)

// SwarmStackEnv returns the stack variables the Swarm deployer interpolates the
// stack files with.
func SwarmStackEnv(stack *portainer.Stack) []string {
	env := make([]string, 0, len(stack.Env))
	for _, pair := range stack.Env {
		env = append(env, pair.Name+"="+pair.Value)
	}

	return env
}

// loadSwarmConfigDetails reads the stack files with the loader, files and
// variables the Swarm deployer uses, so validation checks what Swarm deploys.
// Relative path stacks are deployed by the compose unpacker, which receives the
// stack variables only.
func loadSwarmConfigDetails(stack *portainer.Stack) (swarmtypes.ConfigDetails, error) {
	filePaths := GetStackFilePaths(stack, true)

	if IsRelativePathStack(stack) {
		return swarm.LoadConfigDetailsWithEnv(filePaths, stack.ProjectPath, SwarmStackEnv(stack))
	}

	return swarm.LoadConfigDetails(filePaths, stack.ProjectPath, SwarmStackEnv(stack))
}

func validateSwarmStackFiles(ctx context.Context, stack *portainer.Stack, securitySettings *portainer.EndpointSecuritySettings, dockerClient *dockerclient.Client, networkAccess *NetworkAccess) error {
	details, err := loadSwarmConfigDetails(stack)
	if err != nil {
		return err
	}

	// The loader reads env files while loading, so they are checked first.
	envFiles, err := swarm.EnvFiles(details)
	if err != nil {
		return err
	}

	for _, file := range envFiles {
		if !securitySettings.AllowBindMountsForRegularUsers {
			if err := checkFileObjectSource("env_file", file, file, stack.ProjectPath); err != nil {
				return err
			}
		}

		if err := checkEnvFileHasValues(file); err != nil {
			return err
		}
	}

	config, err := swarm.LoadConfig(details)
	if err != nil {
		return err
	}

	namespace := convert.NewNamespace(stack.Name)

	if !securitySettings.AllowBindMountsForRegularUsers {
		for key, volume := range config.Volumes {
			if docker.IsBindMount(docker.MountDescriptor{Driver: volume.Driver, DriverOpts: volume.DriverOpts}) {
				return fmt.Errorf("volume %q: bind-mount disabled for non administrator users", key)
			}

			if dockerClient == nil {
				return fmt.Errorf("volume %q: unable to verify bind-mount status without a Docker client", key)
			}

			name := volume.Name
			if name == "" {
				name = namespace.Scope(key)
			}

			isBind, err := docker.InspectVolumeIsBindMount(ctx, dockerClient, name)
			if err != nil {
				return err
			}

			if isBind {
				return fmt.Errorf("volume %q: bind-mount disabled for non administrator users", key)
			}
		}

		for name, configObj := range config.Configs {
			if err := checkFileObjectSource("config", name, configObj.File, stack.ProjectPath); err != nil {
				return err
			}
		}

		for name, secret := range config.Secrets {
			if err := checkFileObjectSource("secret", name, secret.File, stack.ProjectPath); err != nil {
				return err
			}
		}
	}

	for _, service := range config.Services {
		if err := validateSwarmService(service, securitySettings); err != nil {
			return err
		}
	}

	created, external := swarm.StackNetworks(stack.Name, config)

	return authorizeNetworkNames(ctx, external, created, dockerClient, networkAccess)
}

// checkEnvFileHasValues rejects env file entries without a value: the Swarm
// loader fills them in from the Portainer process environment.
func checkEnvFileHasValues(file string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer logs.CloseAndLogErr(f)

	var names []string

	if _, err := kvfile.ParseFromReader(f, func(name string) (string, bool) {
		names = append(names, name)

		return "", false
	}); err != nil {
		return fmt.Errorf("env_file %q: %w", file, err)
	}

	if len(names) > 0 {
		return fmt.Errorf("env_file %q: variable %q has no value; values from the Portainer environment are not allowed", file, names[0])
	}

	return nil
}

func validateSwarmService(service swarmtypes.ServiceConfig, securitySettings *portainer.EndpointSecuritySettings) error {
	if !securitySettings.AllowBindMountsForRegularUsers {
		for _, volume := range service.Volumes {
			if docker.IsBindMount(docker.MountDescriptor{Type: volume.Type}) {
				return errors.New("bind-mount disabled for non administrator users")
			}
		}
	}

	if !securitySettings.AllowPrivilegedModeForRegularUsers && service.Privileged {
		return errors.New("privileged mode disabled for non administrator users")
	}

	if !securitySettings.AllowHostNamespaceForRegularUsers && service.Pid == "host" {
		return errors.New("pid host disabled for non administrator users")
	}

	if !securitySettings.AllowDeviceMappingForRegularUsers && len(service.Devices) > 0 {
		return errors.New("device mapping disabled for non administrator users")
	}

	if !securitySettings.AllowSysctlSettingForRegularUsers && len(service.Sysctls) > 0 {
		return errors.New("sysctl setting disabled for non administrator users")
	}

	if !securitySettings.AllowSecurityOptForRegularUsers && len(service.SecurityOpt) > 0 {
		return errors.New("security-opt setting disabled for non administrator users")
	}

	if !securitySettings.AllowContainerCapabilitiesForRegularUsers && (len(service.CapAdd) > 0 || len(service.CapDrop) > 0) {
		return errors.New("container capabilities disabled for non administrator users")
	}

	return nil
}

func validateSwarmStackURLs(ctx context.Context, stack *portainer.Stack) error {
	details, err := loadSwarmConfigDetails(stack)
	if err != nil {
		return err
	}

	config, err := swarm.LoadConfig(details)
	if err != nil {
		return err
	}

	for _, service := range config.Services {
		if err := checkImageURL(ctx, service.Name, service.Image); err != nil {
			return fmt.Errorf("stack file contains a URL blocked by the SSRF policy: %w", err)
		}
	}

	return nil
}
