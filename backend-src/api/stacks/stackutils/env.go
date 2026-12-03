package stackutils

import (
	"fmt"
	"io"
	"os"
	"path"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/filesystem"
	"github.com/portainer/portainer/api/logs"
	"github.com/portainer/portainer/pkg/libstack"
	"github.com/portainer/portainer/pkg/libstack/compose"

	"github.com/compose-spec/compose-go/v2/dotenv"
	"github.com/rs/zerolog/log"
)

// BuildEnvMap builds the environment the stack's compose files are interpolated with, the way
// the deployer loads the project (see compose.ProjectEnvironment): PORTAINER_* and COMPOSE_*
// process variables take precedence, then the stack variables, then the default .env file.
// Other process variables are not used. The stack variables come from the env file the
// deployment writes (see createEnvFile in api/exec/compose_stack.go), so they are parsed with
// the same dotenv rules (e.g. API_PORT="8005").
//
// A relative-path stack is deployed by the compose unpacker, which gets the stack variables as
// --env values and none of this process's variables.
func BuildEnvMap(stack *portainer.Stack) (map[string]string, error) {
	if IsRelativePathStack(stack) {
		return unpackerEnvMap(stack)
	}

	var options libstack.Options
	if len(stack.Env) > 0 {
		envFilePath, err := writeTemporaryStackEnvFile(stack)
		if err != nil {
			return nil, err
		}
		defer removeTemporaryFile(envFilePath)

		options.EnvFilePath = envFilePath
	}

	env, err := compose.ProjectEnvironment(GetStackFilePaths(stack, true), options)
	if err != nil {
		return nil, fmt.Errorf("failed to parse stack environment variables: %w", err)
	}

	return env, nil
}

// unpackerEnvMap mirrors the unpacker loading the project: the --env stack variables, then the
// default .env file for the keys still unset.
func unpackerEnvMap(stack *portainer.Stack) (map[string]string, error) {
	env := make(map[string]string, len(stack.Env))
	for _, pair := range stack.Env {
		env[pair.Name] = pair.Value
	}

	dotEnvPath := filesystem.JoinPaths(stack.ProjectPath, path.Dir(stack.EntryPoint), ".env")
	if _, err := os.Stat(dotEnvPath); err != nil {
		return env, nil
	}

	dotEnv, err := dotenv.GetEnvFromFile(env, []string{dotEnvPath})
	if err != nil {
		return nil, fmt.Errorf("failed to parse stack environment variables: %w", err)
	}

	for name, value := range dotEnv {
		if _, ok := env[name]; !ok {
			env[name] = value
		}
	}

	return env, nil
}

// WriteStackEnvFile writes the env file a stack is deployed with: the default .env file next to
// the entry point, then the stack variables, which override it.
func WriteStackEnvFile(w io.Writer, stack *portainer.Stack) error {
	defaultEnvPath := filesystem.JoinPaths(stack.ProjectPath, path.Dir(stack.EntryPoint), ".env")
	if err := copyDefaultEnvFile(w, defaultEnvPath); err != nil {
		return err
	}

	for _, pair := range stack.Env {
		if _, err := fmt.Fprintf(w, "%s=%s\n", pair.Name, pair.Value); err != nil {
			return fmt.Errorf("failed to copy config env vars: %w", err)
		}
	}

	return nil
}

// copyDefaultEnvFile copies the default .env file if it exists to the provided writer
func copyDefaultEnvFile(w io.Writer, defaultEnvFilePath string) error {
	defaultEnvFile, err := os.Open(defaultEnvFilePath)
	if err != nil {
		// If cannot open a default file, then don't need to copy it.
		// We could as well stat it and check if it exists, but this is more efficient.
		return nil
	}

	defer logs.CloseAndLogErr(defaultEnvFile)

	if _, err = io.Copy(w, defaultEnvFile); err == nil {
		if _, err = fmt.Fprintf(w, "\n"); err != nil {
			return fmt.Errorf("failed to copy default env file: %w", err)
		}
	}

	return nil
	// If couldn't copy the .env file, then ignore the error and try to continue
}

// writeTemporaryStackEnvFile writes the stack env file to a private temporary file, as it can
// hold resolved secrets. The caller removes it.
func writeTemporaryStackEnvFile(stack *portainer.Stack) (string, error) {
	envFile, err := os.CreateTemp("", "vessel-stack-env-*")
	if err != nil {
		return "", fmt.Errorf("failed to create the stack env file: %w", err)
	}

	if err := WriteStackEnvFile(envFile, stack); err != nil {
		logs.CloseAndLogErr(envFile)
		removeTemporaryFile(envFile.Name())

		return "", err
	}

	if err := envFile.Close(); err != nil {
		removeTemporaryFile(envFile.Name())

		return "", fmt.Errorf("failed to write the stack env file: %w", err)
	}

	return envFile.Name(), nil
}

func removeTemporaryFile(name string) {
	if err := os.Remove(name); err != nil {
		log.Warn().Err(err).Msg("unable to remove the temporary stack env file")
	}
}
