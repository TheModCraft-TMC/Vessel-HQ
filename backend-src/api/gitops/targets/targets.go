// Package targets resolves the environment that a portainer.yml names in deploy.environment
// against the deployment targets of its GitOps source.
package targets

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/pkg/endpoints"
)

// MaxTargets limits the targets of one source
const MaxTargets = 100

var namePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,62})$`)

var (
	// ErrInvalidTargets reports targets that cannot be saved
	ErrInvalidTargets = errors.New("invalid deployment targets")
	// ErrUnknownTarget reports a name that is not a target of the source
	ErrUnknownTarget = errors.New("unknown deployment target")
	// ErrTargetMismatch reports a target that is not the environment the stack runs on
	ErrTargetMismatch = errors.New("deployment target does not match the stack environment")
	// ErrWrongWorkloadType reports a target whose environment cannot run the workload
	ErrWrongWorkloadType = errors.New("deployment target cannot run this workload")
)

// IsTargetError reports whether err comes from checking a deployment target, which is a
// problem with the repository or the source rather than with the server
func IsTargetError(err error) bool {
	return errors.Is(err, ErrUnknownTarget) || errors.Is(err, ErrTargetMismatch) || errors.Is(err, ErrWrongWorkloadType)
}

func key(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

// Normalize checks the targets and default of a source and returns them in the form they are
// stored in: names and aliases trimmed and lowercase, the default given by its target's name.
// environmentExists reports whether an environment can be named.
func Normalize(targets []portainer.GitOpsTarget, defaultTarget string, environmentExists func(portainer.EndpointID) (bool, error)) ([]portainer.GitOpsTarget, string, error) {
	if len(targets) > MaxTargets {
		return nil, "", fmt.Errorf("%w: at most %d targets are allowed", ErrInvalidTargets, MaxTargets)
	}

	seen := map[string]string{}
	result := make([]portainer.GitOpsTarget, 0, len(targets))

	claim := func(name, target string) error {
		if !namePattern.MatchString(name) {
			return fmt.Errorf("%w: %q must be 1 to 63 lowercase letters, digits, '.', '_' or '-', starting with a letter or digit", ErrInvalidTargets, name)
		}

		if other, ok := seen[name]; ok {
			return fmt.Errorf("%w: %q is used by target %q", ErrInvalidTargets, name, other)
		}

		seen[name] = target

		return nil
	}

	for _, target := range targets {
		name := key(target.Name)
		if err := claim(name, name); err != nil {
			return nil, "", err
		}

		if target.EnvironmentID <= 0 {
			return nil, "", fmt.Errorf("%w: target %q needs an environment", ErrInvalidTargets, name)
		}

		exists, err := environmentExists(target.EnvironmentID)
		if err != nil {
			return nil, "", err
		} else if !exists {
			return nil, "", fmt.Errorf("%w: target %q names environment %d, which does not exist", ErrInvalidTargets, name, target.EnvironmentID)
		}

		var aliases []string
		for _, alias := range target.Aliases {
			alias = key(alias)
			if err := claim(alias, name); err != nil {
				return nil, "", err
			}

			aliases = append(aliases, alias)
		}

		result = append(result, portainer.GitOpsTarget{Name: name, Aliases: aliases, EnvironmentID: target.EnvironmentID})
	}

	if strings.TrimSpace(defaultTarget) == "" {
		return result, "", nil
	}

	defaultName, ok := seen[key(defaultTarget)]
	if !ok {
		return nil, "", fmt.Errorf("%w: the default %q is not one of the targets", ErrInvalidTargets, defaultTarget)
	}

	return result, defaultName, nil
}

// Find returns the target of src that name or one of its aliases is, ignoring case
func Find(src *portainer.Source, name string) (*portainer.GitOpsTarget, bool) {
	if src == nil {
		return nil, false
	}

	name = key(name)
	for i, target := range src.Targets {
		if key(target.Name) == name {
			return &src.Targets[i], true
		}

		for _, alias := range target.Aliases {
			if key(alias) == name {
				return &src.Targets[i], true
			}
		}
	}

	return nil, false
}

// Resolve returns the target that a portainer.yml naming environment deploys to: that target,
// or the default of the source when environment is empty. It returns nil without an error when
// neither is set. An unknown name is an error; it never falls back to the default.
func Resolve(src *portainer.Source, environment string) (*portainer.GitOpsTarget, error) {
	if strings.TrimSpace(environment) == "" {
		if src == nil || src.DefaultTarget == "" {
			return nil, nil
		}

		environment = src.DefaultTarget
	}

	target, ok := Find(src, environment)
	if !ok {
		sourceName := ""
		if src != nil {
			sourceName = src.Name
		}

		return nil, fmt.Errorf("%w: %q is not a deployment target of the GitOps source %q", ErrUnknownTarget, environment, sourceName)
	}

	return target, nil
}

// CheckWorkload returns an error when endpoint cannot run a stack of stackType
func CheckWorkload(target *portainer.GitOpsTarget, endpoint *portainer.Endpoint, stackType portainer.StackType) error {
	if endpoint == nil {
		return fmt.Errorf("%w: environment %d of target %q does not exist", ErrUnknownTarget, target.EnvironmentID, target.Name)
	}

	switch stackType {
	case portainer.KubernetesStack:
		if !endpoints.IsKubernetesEndpoint(endpoint) {
			return fmt.Errorf("%w: target %q is the environment %q, which is not a Kubernetes environment", ErrWrongWorkloadType, target.Name, endpoint.Name)
		}
	case portainer.DockerComposeStack, portainer.DockerSwarmStack:
		if !endpoints.IsDockerEndpoint(endpoint) {
			return fmt.Errorf("%w: target %q is the environment %q, which is not a Docker environment", ErrWrongWorkloadType, target.Name, endpoint.Name)
		}
	}

	return nil
}

// CheckStack returns an error when a portainer.yml that names environment would deploy stack
// somewhere other than the environment it runs on, endpoint. Stacks are never moved: an existing
// stack keeps its environment, and a manifest that names another one stops the deployment.
// A manifest that names no environment keeps the stack where it is.
func CheckStack(src *portainer.Source, environment string, stack *portainer.Stack, endpoint *portainer.Endpoint) error {
	if strings.TrimSpace(environment) == "" {
		return nil
	}

	target, err := Resolve(src, environment)
	if err != nil {
		return err
	}

	if target.EnvironmentID != stack.EndpointID {
		return fmt.Errorf("%w: portainer.yml names %q, which is environment %d, but the stack runs on environment %d. Vessel HQ does not move stacks: deploy a new stack on that environment, or change deploy.environment", ErrTargetMismatch, environment, target.EnvironmentID, stack.EndpointID)
	}

	return CheckWorkload(target, endpoint, stack.Type)
}
