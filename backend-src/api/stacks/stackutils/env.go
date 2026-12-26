package stackutils

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strconv"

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
const utf8BOM = "\uFEFF"

func copyDefaultEnvFile(w io.Writer, defaultEnvFilePath string) error {
	defaultEnvFile, err := os.Open(defaultEnvFilePath)
	if err != nil {
		// If cannot open a default file, then don't need to copy it.
		// We could as well stat it and check if it exists, but this is more efficient.
		return nil
	}

	defer logs.CloseAndLogErr(defaultEnvFile)

	// The copy follows the marker line, so a byte order mark would no longer be at the start
	reader := bufio.NewReader(defaultEnvFile)
	if bom, err := reader.Peek(len(utf8BOM)); err == nil && string(bom) == utf8BOM {
		if _, err := reader.Discard(len(utf8BOM)); err != nil {
			return fmt.Errorf("failed to copy default env file: %w", err)
		}
	}

	if _, err = io.Copy(w, reader); err == nil {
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

// generatedEnvFileName is the file a Compose operation writes the stack variables to, in the
// project folder (see createEnvFile in api/exec/compose_stack.go)
const generatedEnvFileName = "stack.env"

// GeneratedEnvFilePath returns where a Compose operation writes the stack's env file
func GeneratedEnvFilePath(stack *portainer.Stack) string {
	return filesystem.JoinPaths(stack.ProjectPath, generatedEnvFileName)
}

// GeneratedEnvFileMarker is the first line of every stack.env Vessel writes, so cleanup can tell
// it from a stack.env a Git repository ships. Compose reads it as a comment.
const GeneratedEnvFileMarker = "# Written by Vessel for one Compose operation and removed when it ends\n"

// RemoveGeneratedEnvFile removes an env file a Compose operation wrote. A missing file is fine.
func RemoveGeneratedEnvFile(path string) {
	if err := removeIfExists(path); err != nil {
		log.Warn().Err(err).Msg("unable to remove the stack env file")
	}
}

// envFileOwner says who wrote a stack.env found in a project folder
type envFileOwner int

const (
	envFileNone    envFileOwner = iota // no regular file
	envFileVessel                      // Vessel wrote it
	envFileProject                     // the stack's files ship it
	envFileUnsure                      // an older version may have written it, with old values
)

// RemoveGeneratedEnvFiles removes the stack.env files Vessel wrote from a copy of the data folder:
// dataRoot itself for the live data, or a backup folder.
//
// A file with the marker is always Vessel's, also in a project folder no stack uses any more.
// Older versions wrote files without the marker for each Compose stack with variables or secret
// mappings; those are removed too. When a Git or app template stack's variables were cleared later,
// its old file cannot be told from one the stack's own files ship: removeUnsure removes it (for a
// backup), otherwise it is kept, and both cases log a warning that names the stack. Project folders are found from the stack ID, so a moved or
// restored data folder works, and the previous Git checkout next to each is covered.
func RemoveGeneratedEnvFiles(stacks []portainer.Stack, dataRoot string, removeUnsure bool) error {
	composeRoot := filesystem.JoinPaths(dataRoot, filesystem.ComposeStorePath)
	byFolder := make(map[string]*portainer.Stack, 2*len(stacks))
	for i := range stacks {
		folder := strconv.Itoa(int(stacks[i].ID))
		byFolder[folder] = &stacks[i]
		byFolder[folder+"-old"] = &stacks[i]
	}

	entries, err := os.ReadDir(composeRoot)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}

	var errs []error
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		path := filesystem.JoinPaths(composeRoot, entry.Name(), generatedEnvFileName)
		stack := byFolder[entry.Name()]

		owner, err := envFileOwnerOf(path, stack)
		if err != nil {
			errs = append(errs, fmt.Errorf("compose/%s: %w", entry.Name(), err))
			continue
		}

		remove := owner == envFileVessel || (owner == envFileUnsure && removeUnsure)
		if owner == envFileUnsure {
			logger := log.Warn().Int("stack_id", int(stack.ID)).Str("stack_name", stack.Name).Str("folder", "compose/"+entry.Name())
			if removeUnsure {
				logger.Msgf("left the stack.env of stack %q (ID %d) out of the backup: it may hold values an older version wrote, or come from the stack's own files", stack.Name, stack.ID)
			} else {
				logger.Str("path", path).
					Msgf("kept the stack.env of stack %q (ID %d), which may hold values an older version wrote; if the stack's files do not ship it, remove it (see docs/vault-integration/troubleshooting.md)", stack.Name, stack.ID)
			}
		}

		if remove {
			if err := removeIfExists(path); err != nil {
				errs = append(errs, fmt.Errorf("compose/%s: %w", entry.Name(), err))
			}
		}
	}

	return errors.Join(errs...)
}

// envFileOwnerOf tells who wrote the stack.env at path. stack is nil for a folder no stack uses.
func envFileOwnerOf(path string, stack *portainer.Stack) (envFileOwner, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return envFileNone, nil
	} else if err != nil {
		return envFileNone, err
	}

	if !info.Mode().IsRegular() {
		// Vessel only writes regular files; a link or folder comes from the stack's files
		return envFileProject, nil
	}

	marked, err := hasGeneratedEnvFileMarker(path)
	if err != nil {
		return envFileNone, err
	} else if marked {
		return envFileVessel, nil
	}

	if stack == nil || stack.Type != portainer.DockerComposeStack {
		// Older versions wrote it only for Compose stacks. Relative-path stacks are included:
		// their image pull ran here with the resolved values.
		return envFileProject, nil
	}

	if len(stack.Env) > 0 || len(stack.SecretMappings) > 0 {
		return envFileVessel, nil
	}

	if stack.WorkflowID == 0 && !stack.FromAppTemplate && stack.GitCheckoutCommit == "" {
		// An editor, upload or project stack: its own files are Compose files only, and
		// detaching a Git stack sets FromAppTemplate
		return envFileVessel, nil
	}

	// A Git stack (attached or detached) or an app template stack with no variables left: its
	// repository may ship the file, or an older version wrote it before the variables were
	// cleared. The checkout keeps no .git to compare against, so keep it and warn
	return envFileUnsure, nil
}

func hasGeneratedEnvFileMarker(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer logs.CloseAndLogErr(f)

	head := make([]byte, len(GeneratedEnvFileMarker))
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return false, err
	}

	return string(head[:n]) == GeneratedEnvFileMarker, nil
}

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	return nil
}
