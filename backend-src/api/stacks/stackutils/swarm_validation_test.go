package stackutils

import (
	"os"
	"strconv"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/filesystem"

	"github.com/moby/moby/api/types/volume"
	"github.com/stretchr/testify/require"
)

// anyResult skips the check for a stack type.
const anyResult = "<any>"

var stackTypeNames = map[portainer.StackType]string{
	portainer.DockerComposeStack: "compose",
	portainer.DockerSwarmStack:   "swarm",
}

type stackFilesCase struct {
	name        string
	files       []string
	extraFiles  map[string]string
	stackEnv    []portainer.Pair
	relative    bool
	wantCompose string
	wantSwarm   string
}

func newStackFiles(t *testing.T, stackType portainer.StackType, files []string, extraFiles map[string]string) (*portainer.Stack, portainer.FileService) {
	t.Helper()

	fileService, err := filesystem.NewService(t.TempDir(), "")
	require.NoError(t, err)

	projectPath := t.TempDir()

	stack := &portainer.Stack{
		Name:        "mystack",
		Type:        stackType,
		ProjectPath: projectPath,
		EntryPoint:  "docker-compose.yml",
	}

	for i, content := range files {
		name := stack.EntryPoint
		if i > 0 {
			name = "docker-compose." + strconv.Itoa(i) + ".yml"
			stack.AdditionalFiles = append(stack.AdditionalFiles, name)
		}

		err := os.WriteFile(filesystem.JoinPaths(projectPath, name), []byte(content), 0o600)
		require.NoError(t, err)
	}

	for name, content := range extraFiles {
		err := os.WriteFile(filesystem.JoinPaths(projectPath, name), []byte(content), 0o600)
		require.NoError(t, err)
	}

	return stack, fileService
}

// requireValidationResult requires no error when want is empty, and an error
// containing want otherwise.
func requireValidationResult(t *testing.T, err error, want string) {
	t.Helper()

	if want == "" {
		require.NoError(t, err)

		return
	}

	require.ErrorContains(t, err, want)
}

func runStackFilesCases(t *testing.T, testCases []stackFilesCase, validate func(t *testing.T, stack *portainer.Stack, fileService portainer.FileService) error) {
	t.Helper()

	for _, tc := range testCases {
		for _, stackType := range []portainer.StackType{portainer.DockerComposeStack, portainer.DockerSwarmStack} {
			want := tc.wantCompose
			if stackType == portainer.DockerSwarmStack {
				want = tc.wantSwarm
			}

			if want == anyResult {
				continue
			}

			t.Run(tc.name+"/"+stackTypeNames[stackType], func(t *testing.T) {
				stack, fileService := newStackFiles(t, stackType, tc.files, tc.extraFiles)
				stack.Env = tc.stackEnv

				if tc.relative {
					stack.WorkflowID = 1
					stack.SupportRelativePath = true
					stack.FilesystemPath = "/mnt/stacks"
				}

				requireValidationResult(t, validate(t, stack, fileService), want)
			})
		}
	}
}

func TestValidateStackFiles_SwarmStackIsValidatedAsSwarmLoadsIt(t *testing.T) {
	t.Parallel()

	const (
		bindMount    = "bind-mount disabled"
		capabilities = "container capabilities disabled"
		forbidden    = "forbidden to join this network"
		hostFile     = "reading a file from the host is disabled"
	)

	dockerClient, access := newNetworkTestFixtures(t)

	testCases := []stackFilesCase{
		{
			name: "a bind mount reset by an override is still deployed by Swarm",
			files: []string{
				"services:\n  web:\n    image: alpine\n    volumes:\n      - /:/host\n",
				"services:\n  web:\n    volumes: !reset []\n",
			},
			wantSwarm: bindMount,
		},
		{
			name: "capabilities reset by an override are still deployed by Swarm",
			files: []string{
				"services:\n  web:\n    image: alpine\n    cap_add: [SYS_ADMIN]\n",
				"services:\n  web:\n    cap_add: !reset []\n",
			},
			wantSwarm: capabilities,
		},
		{
			name: "sysctls reset by an override are still deployed by Swarm",
			files: []string{
				"services:\n  web:\n    image: alpine\n    sysctls:\n      net.ipv4.ip_forward: 1\n",
				"services:\n  web:\n    sysctls: !reset {}\n",
			},
			wantSwarm: "sysctl setting disabled",
		},
		{
			name: "Swarm takes an override's network definition as a whole",
			files: []string{
				"services:\n  web:\n    image: alpine\n    networks: [othernet]\nnetworks:\n  othernet:\n    external: true\n    name: ownnet\n",
				"networks:\n  othernet:\n    external: true\n",
			},
			wantSwarm: forbidden,
		},
		{
			name:      "Swarm keeps a value tagged !reset in a single file",
			files:     []string{"services:\n  web:\n    image: alpine\n    volumes: !reset\n      - /:/host\n"},
			wantSwarm: bindMount,
		},
		{
			name:      "Swarm keeps capabilities tagged !reset",
			files:     []string{"services:\n  web:\n    image: alpine\n    cap_add: !reset [SYS_ADMIN]\n"},
			wantSwarm: capabilities,
		},
		{
			name:      "Swarm keeps a long-syntax volume tagged !reset",
			files:     []string{"services:\n  web:\n    image: alpine\n    volumes:\n      - !reset\n        type: bind\n        source: /\n        target: /host\n"},
			wantSwarm: bindMount,
		},
		{
			name:      "Swarm reads only the first YAML document",
			files:     []string{"services:\n  web:\n    image: alpine\n    networks: [othernet]\nnetworks:\n  othernet:\n    external: true\n---\nnetworks:\n  othernet:\n    name: ownnet\n"},
			wantSwarm: forbidden,
		},
		{
			name:        "Swarm reads an unbraced default",
			files:       []string{"services:\n  web:\n    image: alpine\n    volumes:\n      - type: $UNSET_TYPE-bind\n        source: /\n        target: /host\n"},
			wantCompose: anyResult,
			wantSwarm:   bindMount,
		},
		{
			name:        "Swarm reads :- before -",
			files:       []string{"services:\n  web:\n    image: alpine\n    volumes:\n      - type: ${UNSET-volume:-bind}\n        source: /\n        target: /host\n"},
			wantCompose: anyResult,
			wantSwarm:   bindMount,
		},
		{
			name:      "Swarm reads :- before - in a network name",
			files:     []string{"services:\n  web:\n    image: alpine\n    networks: [x]\nnetworks:\n  x:\n    external: true\n    name: ${ALLOWED-y:-othernet}\n"},
			stackEnv:  []portainer.Pair{{Name: "ALLOWED", Value: "ownnet"}},
			wantSwarm: forbidden,
		},
		{
			name:        "Swarm does not set COMPOSE_PROJECT_NAME",
			files:       []string{"services:\n  web:\n    image: alpine\n    volumes:\n      - type: ${COMPOSE_PROJECT_NAME:-bind}\n        source: /\n        target: /host\n"},
			wantCompose: anyResult,
			wantSwarm:   bindMount,
		},
		{
			name:        "an env file outside the project is rejected before Swarm reads it",
			files:       []string{"services:\n  web:\n    image: alpine\n    env_file:\n      - /${SAFE_ENV-y:-missing-dir/host.env}\n"},
			wantCompose: anyResult,
			wantSwarm:   hostFile,
		},
		{
			name:        "a host env file is rejected",
			files:       []string{"services:\n  web:\n    image: alpine\n    env_file:\n      - /${SAFE_ENV-y:-etc/hosts}\n"},
			wantCompose: anyResult,
			wantSwarm:   hostFile,
		},
		{
			name:       "an env file inside the project is allowed",
			files:      []string{"services:\n  web:\n    image: alpine\n    env_file: [app.env]\n"},
			extraFiles: map[string]string{"app.env": "MODE=app\nEMPTY=\n"},
		},
		{
			name:       "an env file entry without a value is rejected for Swarm, which reads it from the process",
			files:      []string{"services:\n  web:\n    image: alpine\n    env_file: [app.env]\n"},
			extraFiles: map[string]string{"app.env": "MODE=app\nHOME\n"},
			wantSwarm:  `variable "HOME" has no value`,
		},
		{
			name: "an override can rely on the base file's image and networks",
			files: []string{
				"services:\n  web:\n    image: alpine\n    networks: [x]\nnetworks:\n  x:\n    external: true\n    name: ownnet\n",
				"services:\n  web:\n    networks: [x]\n    environment:\n      - MODE=override\n",
			},
		},
		{
			name:     "a stack variable is interpolated",
			files:    []string{"services:\n  web:\n    image: alpine\n    networks: [x]\nnetworks:\n  x:\n    external: true\n    name: ${NET}\n"},
			stackEnv: []portainer.Pair{{Name: "NET", Value: "ownnet"}},
		},
		{
			name: "an override holding only resets is valid",
			files: []string{
				"services:\n  web:\n    image: alpine\n",
				"services:\n  web:\n    environment: !reset []\n",
			},
		},
		{
			name: "an override holding only comments is valid for Compose; Swarm fails to load it",
			files: []string{
				"services:\n  web:\n    image: alpine\n",
				"# nothing to override\n",
			},
			wantSwarm: "top-level object must be a mapping",
		},
	}

	runStackFilesCases(t, testCases, func(t *testing.T, stack *portainer.Stack, fileService portainer.FileService) error {
		return ValidateStackFiles(t.Context(), stack, &portainer.EndpointSecuritySettings{}, fileService, dockerClient, access)
	})
}

// Not parallel: it sets process environment variables.
func TestValidateStackFiles_SwarmUsesDeployerEnvironment(t *testing.T) {
	t.Setenv("PROCESS_VOLUME_TYPE", "volume")
	t.Setenv("PORTAINER_TEST_VOLUME_TYPE", "volume")
	t.Setenv("REVIEW_SERVER_SECRET", "s3cr3t")

	dockerClient := newVolumeInspectClient(t, "mystack_data", volume.Volume{Name: "mystack_data", Driver: "local"})

	volumeOfType := func(variable string) []string {
		return []string{"services:\n  web:\n    image: alpine\n    volumes:\n      - type: ${" + variable + ":-bind}\n        source: data\n        target: /data\nvolumes:\n  data:\n"}
	}

	dotEnv := map[string]string{".env": "DOTENV_VOLUME_TYPE=volume\n"}

	testCases := []stackFilesCase{
		{
			name:       "Swarm does not read the .env file",
			files:      volumeOfType("DOTENV_VOLUME_TYPE"),
			extraFiles: dotEnv,
			wantSwarm:  "bind-mount disabled",
		},
		{
			name:        "Swarm and compose do not read process variables",
			files:       volumeOfType("PROCESS_VOLUME_TYPE"),
			wantCompose: "bind-mount disabled",
			wantSwarm:   "bind-mount disabled",
		},
		{
			name:     "Swarm reads stack variables",
			files:    volumeOfType("STACK_VOLUME_TYPE"),
			stackEnv: []portainer.Pair{{Name: "STACK_VOLUME_TYPE", Value: "volume"}},
		},
		{
			name:  "Swarm reads PORTAINER_ prefixed process variables",
			files: volumeOfType("PORTAINER_TEST_VOLUME_TYPE"),
		},
		{
			name:        "the compose unpacker does not get PORTAINER_ prefixed process variables",
			files:       volumeOfType("PORTAINER_TEST_VOLUME_TYPE"),
			relative:    true,
			wantCompose: "bind-mount disabled",
			wantSwarm:   "bind-mount disabled",
		},
		{
			name:     "the compose unpacker gets stack variables",
			files:    volumeOfType("STACK_VOLUME_TYPE"),
			stackEnv: []portainer.Pair{{Name: "STACK_VOLUME_TYPE", Value: "volume"}},
			relative: true,
		},
		{
			name:        "a stack file used as its own env file cannot copy a process variable",
			files:       []string{"{\"services\":{\"web\":{\"image\":\"alpine\",\"env_file\":\"docker-compose.yml\"}},\"x-a\":[\nREVIEW_SERVER_SECRET\n]}\n"},
			wantCompose: anyResult,
			wantSwarm:   "has no value",
		},
	}

	runStackFilesCases(t, testCases, func(t *testing.T, stack *portainer.Stack, fileService portainer.FileService) error {
		return ValidateStackFiles(t.Context(), stack, &portainer.EndpointSecuritySettings{}, fileService, dockerClient, unrestrictedNetworks)
	})
}

// Not parallel: it turns on the process-wide SSRF policy and sets process environment variables.
func TestValidateComposeURLs_SwarmStackIsCheckedAsSwarmLoadsIt(t *testing.T) {
	configureSSRF(t, portainer.SSRFModeEnforce, []string{"example.com", "docker.io"})
	t.Setenv("PROCESS_REGISTRY", "example.com")

	const blocked = "blocked by the SSRF policy"

	testCases := []stackFilesCase{
		{
			name:        "Swarm reads :- before - in an image",
			files:       []string{"services:\n  web:\n    image: ${UNSET-docker.io/library/nginx:-169.254.169.254/evil:latest}\n"},
			wantCompose: anyResult,
			wantSwarm:   blocked,
		},
		{
			name:      "Swarm reads only the first YAML document",
			files:     []string{"services:\n  web:\n    image: 169.254.169.254/image:latest\n---\nservices:\n  web:\n    image: nginx\n"},
			wantSwarm: blocked,
		},
		{
			name: "Swarm keeps an image tagged !reset",
			files: []string{
				"services:\n  web:\n    image: nginx\n    build: .\n",
				"services:\n  web:\n    image: !reset 169.254.169.254/image:latest\n",
			},
			wantSwarm: blocked,
		},
		{
			name:        "Swarm and compose do not read process variables",
			files:       []string{"services:\n  web:\n    image: ${PROCESS_REGISTRY:-169.254.169.254}/image:latest\n"},
			wantCompose: blocked,
			wantSwarm:   blocked,
		},
		{
			name: "an override can rely on the base file's image",
			files: []string{
				"services:\n  web:\n    image: nginx\n",
				"services:\n  web:\n    environment:\n      - MODE=override\n",
			},
		},
		{
			name: "a blocked registry in an override is caught",
			files: []string{
				"services:\n  web:\n    image: nginx\n",
				"services:\n  web:\n    image: 169.254.169.254/image:latest\n",
			},
			wantCompose: blocked,
			wantSwarm:   blocked,
		},
	}

	runStackFilesCases(t, testCases, func(t *testing.T, stack *portainer.Stack, fileService portainer.FileService) error {
		return ValidateComposeURLs(t.Context(), stack, fileService)
	})
}
