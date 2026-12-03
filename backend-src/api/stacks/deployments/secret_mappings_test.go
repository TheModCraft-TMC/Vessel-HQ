package deployments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/datastore"
	"github.com/portainer/portainer/api/filesystem"
	"github.com/portainer/portainer/api/stacks/stackutils"
	"github.com/portainer/portainer/pkg/fips"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStackWithResolvedSecrets_ExpandsVaultPathMapping(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v1/secret/data/app", r.URL.Path)

		err := json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"data": map[string]any{
					"PASSWORD": "p@ss",
					"TOKEN":    "new-token",
				},
			},
		})
		assert.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	_, store := datastore.MustNewTestStore(t, false, true)

	src := &portainer.Source{
		Type: portainer.SourceTypeVault,
		Vault: &portainer.VaultConfig{
			Address:   server.URL,
			KVVersion: 2,
			Authentication: portainer.VaultAuthentication{
				Method: "token",
				Token:  "token-value",
			},
		},
	}
	require.NoError(t, store.Source().Create(adminUserContext, src))

	stack := &portainer.Stack{
		Env: []portainer.Pair{
			{Name: "TOKEN", Value: "old-token"},
		},
		SecretMappings: []portainer.StackSecretMapping{
			{
				SourceID: src.ID,
				Path:     "secret/app",
			},
		},
	}

	resolved, err := stackWithResolvedSecrets(t.Context(), store, stack)
	require.NoError(t, err)

	assert.ElementsMatch(t, []portainer.Pair{
		{Name: "PASSWORD", Value: "p@ss"},
		{Name: "TOKEN", Value: "new-token"},
	}, resolved.Env)
}

// newVaultSource serves secrets as a KV v2 Vault and counts the reads
func newVaultSource(t *testing.T, store *datastore.Store, secrets map[string]any) (*portainer.Source, *atomic.Int32) {
	t.Helper()

	fips.InitFIPS(false)

	var reads atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)

		err := json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": secrets}})
		assert.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	src := &portainer.Source{
		Type: portainer.SourceTypeVault,
		Vault: &portainer.VaultConfig{
			Address:        server.URL,
			KVVersion:      2,
			Authentication: portainer.VaultAuthentication{Method: "token", Token: "token-value"},
		},
	}
	require.NoError(t, store.Source().Create(adminUserContext, src))

	return src, &reads
}

type recordingComposeStackManager struct {
	portainer.ComposeStackManager
	deployed *portainer.Stack
	upErr    func(stack *portainer.Stack) error
}

func (m *recordingComposeStackManager) Up(_ context.Context, stack *portainer.Stack, _ *portainer.Endpoint, _ portainer.ComposeUpOptions) error {
	m.deployed = stack

	if m.upErr != nil {
		return m.upErr(stack)
	}

	return nil
}

func newComposeDeploymentConfig(t *testing.T, store *datastore.Store, composeFile string, stack *portainer.Stack) (*ComposeStackDeploymentConfig, *recordingComposeStackManager) {
	t.Helper()

	fileService, err := filesystem.NewService(t.TempDir(), "")
	require.NoError(t, err)

	stack.ProjectPath = t.TempDir()
	stack.EntryPoint = "docker-compose.yml"
	stack.Type = portainer.DockerComposeStack
	require.NoError(t, os.WriteFile(filesystem.JoinPaths(stack.ProjectPath, stack.EntryPoint), []byte(composeFile), 0o600))

	composeManager := &recordingComposeStackManager{}

	return &ComposeStackDeploymentConfig{
		stack:         stack,
		endpoint:      &portainer.Endpoint{ID: 1},
		user:          &portainer.User{ID: 2, Role: portainer.StandardUserRole},
		networkAccess: &stackutils.NetworkAccess{Unrestricted: true},
		FileService:   fileService,
		StackDeployer: NewStackDeployer(nil, composeManager, nil, nil, store),
	}, composeManager
}

func TestStackWithResolvedSecrets_ResolvedStackIsNotResolvedAgain(t *testing.T) {
	t.Parallel()

	_, store := datastore.MustNewTestStore(t, false, true)
	src, reads := newVaultSource(t, store, map[string]any{"TOKEN": "secret-token"})

	stack := &portainer.Stack{SecretMappings: []portainer.StackSecretMapping{{SourceID: src.ID, Path: "secret/app"}}}

	resolved, err := stackWithResolvedSecrets(t.Context(), store, stack)
	require.NoError(t, err)
	require.Empty(t, resolved.SecretMappings)
	require.NotEmpty(t, stack.SecretMappings, "the stored stack must keep its mappings")
	require.Empty(t, stack.Env, "the stored stack must not receive resolved values")

	again, err := stackWithResolvedSecrets(t.Context(), store, resolved)
	require.NoError(t, err)
	require.Same(t, resolved, again)
	require.Equal(t, int32(1), reads.Load())
}

// A Vault value that turns a stored-safe stack into a privileged one must be caught,
// because validation now reads the same resolved content that is deployed
func TestComposeDeploy_ValidatesResolvedSecrets(t *testing.T) {
	t.Parallel()

	_, store := datastore.MustNewTestStore(t, false, true)
	src, _ := newVaultSource(t, store, map[string]any{"PRIVILEGED": "true"})

	config, composeManager := newComposeDeploymentConfig(t, store,
		"services:\n  web:\n    image: alpine\n    privileged: ${PRIVILEGED:-false}\n",
		&portainer.Stack{
			Name:           "app",
			Env:            []portainer.Pair{{Name: "PRIVILEGED", Value: "false"}},
			SecretMappings: []portainer.StackSecretMapping{{SourceID: src.ID, Path: "secret/app"}},
		})

	err := config.Deploy(t.Context())
	require.ErrorContains(t, err, "privileged mode disabled for non administrator users")
	require.Nil(t, composeManager.deployed, "a rejected stack must not reach the runtime")
}

func TestComposeDeploy_DeploysTheValidatedResolvedStackOnce(t *testing.T) {
	t.Parallel()

	_, store := datastore.MustNewTestStore(t, false, true)
	src, reads := newVaultSource(t, store, map[string]any{"TOKEN": "secret-token"})

	stack := &portainer.Stack{
		Name:           "app",
		Env:            []portainer.Pair{{Name: "MODE", Value: "safe"}},
		SecretMappings: []portainer.StackSecretMapping{{SourceID: src.ID, Path: "secret/app"}},
	}
	config, composeManager := newComposeDeploymentConfig(t, store,
		"services:\n  web:\n    image: alpine\n    environment:\n      TOKEN: ${TOKEN}\n", stack)

	require.NoError(t, config.Deploy(t.Context()))

	require.NotNil(t, composeManager.deployed)
	assert.ElementsMatch(t, []portainer.Pair{{Name: "MODE", Value: "safe"}, {Name: "TOKEN", Value: "secret-token"}}, composeManager.deployed.Env)
	assert.Equal(t, int32(1), reads.Load(), "secrets must be resolved once for validation and deployment")

	// The stack that is persisted after the deployment keeps only the stored values
	assert.Equal(t, []portainer.Pair{{Name: "MODE", Value: "safe"}}, stack.Env)
	assert.Len(t, stack.SecretMappings, 1)
}

func TestComposeDeploy_ValidationErrorsDoNotDiscloseSecrets(t *testing.T) {
	t.Parallel()

	_, store := datastore.MustNewTestStore(t, false, true)
	src, _ := newVaultSource(t, store, map[string]any{"CPUS": "vault-secret-value"})

	config, composeManager := newComposeDeploymentConfig(t, store,
		"services:\n  web:\n    image: alpine\n    cpus: ${CPUS}\n",
		&portainer.Stack{
			Name:           "app",
			SecretMappings: []portainer.StackSecretMapping{{SourceID: src.ID, Path: "secret/app"}},
		})

	err := config.Deploy(t.Context())
	require.Error(t, err)
	require.NotContains(t, err.Error(), "vault-secret-value")
	require.Contains(t, err.Error(), redactedSecretValue)
	require.Nil(t, composeManager.deployed)
}

func TestRedactResolvedSecrets(t *testing.T) {
	t.Parallel()

	stored := &portainer.Stack{Env: []portainer.Pair{{Name: "PUBLIC", Value: "visible"}}}
	resolved := &portainer.Stack{Env: []portainer.Pair{
		{Name: "PUBLIC", Value: "visible"},
		{Name: "SHORT", Value: "abcd"},
		{Name: "LONG", Value: "abcdef"},
	}}

	err := RedactResolvedSecrets(errors.New("visible abcdef abcd"), stored, resolved)
	require.EqualError(t, err, "visible [redacted] [redacted]")

	original := errors.New("unchanged abcd")
	require.Same(t, original, RedactResolvedSecrets(original, stored, stored))
	require.NoError(t, RedactResolvedSecrets(nil, stored, resolved))
}

func TestRedactResolvedSecrets_TransformedForms(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		value   string
		message string
		secrets []string
	}{
		{
			name:    "dotenv strips quotes",
			value:   `'vault-secret-value'`,
			message: `cpus: invalid value vault-secret-value`,
			secrets: []string{"vault-secret-value"},
		},
		{
			name:    "dotenv strips a trailing comment",
			value:   `vault-secret-value # rotated monthly`,
			message: `restart policy "vault-secret-value" is invalid`,
			secrets: []string{"vault-secret-value"},
		},
		{
			name:    "Go quoting escapes a double quote",
			value:   `s"ecret`,
			message: fmt.Sprintf("invalid value %q", `s"ecret`),
			secrets: []string{`s"ecret`, `s\"ecret`},
		},
		{
			name:    "Go quoting escapes a backslash",
			value:   `secret\value`,
			message: fmt.Sprintf("invalid value %q", `secret\value`),
			secrets: []string{`secret\value`, `secret\\value`},
		},
		{
			name:    "each line of a multi-line value",
			value:   "first-line-secret\nsecond-line-secret",
			message: `parse error near "second-line-secret"`,
			secrets: []string{"second-line-secret"},
		},
		{
			name:    "host of an image reference in an SSRF error",
			value:   "10.11.12.13:5000/team/app:1.0",
			message: `service "web": image registry "10.11.12.13:5000" blocked: destination 10.11.12.13 is not allowed`,
			secrets: []string{"10.11.12.13:5000", "10.11.12.13"},
		},
		{
			name:    "host of a URL",
			value:   "https://user:pw@vault.internal.example:8200/v1/x",
			message: `dial tcp vault.internal.example:8200: refused (vault.internal.example)`,
			secrets: []string{"vault.internal.example"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			resolved := &portainer.Stack{Env: []portainer.Pair{{Name: "SECRET", Value: test.value}}}

			err := RedactResolvedSecrets(errors.New(test.message), &portainer.Stack{}, resolved)
			for _, secret := range test.secrets {
				require.NotContains(t, err.Error(), secret)
			}
			require.Contains(t, err.Error(), redactedSecretValue)
		})
	}
}

func TestRedactResolvedSecrets_KeepsShortValuesAndSentinels(t *testing.T) {
	t.Parallel()

	resolved := &portainer.Stack{Env: []portainer.Pair{{Name: "FLAG", Value: "e"}, {Name: "TOKEN", Value: "vault-secret-value"}}}

	short := errors.New("privileged mode disabled for non administrator users")
	require.Same(t, short, RedactResolvedSecrets(short, &portainer.Stack{}, resolved), "values shorter than 4 characters are not replaced")

	err := RedactResolvedSecrets(rejected(errors.New("invalid token vault-secret-value")), &portainer.Stack{}, resolved)
	require.ErrorIs(t, err, ErrDeployRejected)
	require.NotContains(t, err.Error(), "vault-secret-value")
}

// An admin skips validation, so the deployment itself is where compose quotes a resolved value
func TestComposeDeploy_AdminDeployErrorsDoNotDiscloseSecrets(t *testing.T) {
	t.Parallel()

	_, store := datastore.MustNewTestStore(t, false, true)
	src, _ := newVaultSource(t, store, map[string]any{"CPUS": "vault-secret-value"})

	errComposeLoad := errors.New("failed to load the compose file")
	config, composeManager := newComposeDeploymentConfig(t, store,
		"services:\n  web:\n    image: alpine\n",
		&portainer.Stack{
			Name:           "app",
			SecretMappings: []portainer.StackSecretMapping{{SourceID: src.ID, Path: "secret/app"}},
		})
	config.user = &portainer.User{ID: 1, Role: portainer.AdministratorRole}
	composeManager.upErr = func(stack *portainer.Stack) error {
		return fmt.Errorf("%w: services.web.cpus: invalid value %q", errComposeLoad, stack.Env[0].Value)
	}

	err := config.Deploy(t.Context())
	require.ErrorIs(t, err, errComposeLoad)
	require.NotContains(t, err.Error(), "vault-secret-value")
	require.Contains(t, err.Error(), redactedSecretValue)
}

func TestStackWithResolvedSecrets_ReadsEachVaultPathOnce(t *testing.T) {
	t.Parallel()

	_, store := datastore.MustNewTestStore(t, false, true)
	src, reads := newVaultSource(t, store, map[string]any{"USER": "app-user", "PASSWORD": "app-password"})

	stack := &portainer.Stack{SecretMappings: []portainer.StackSecretMapping{
		{SourceID: src.ID, Path: "secret/app", Key: "USER", Name: "DB_USER"},
		{SourceID: src.ID, Path: "secret/app", Key: "PASSWORD", Name: "DB_PASSWORD"},
		{SourceID: src.ID, Path: "secret/app"},
	}}

	resolved, err := stackWithResolvedSecrets(t.Context(), store, stack)
	require.NoError(t, err)
	assert.ElementsMatch(t, []portainer.Pair{
		{Name: "DB_USER", Value: "app-user"},
		{Name: "DB_PASSWORD", Value: "app-password"},
		{Name: "PASSWORD", Value: "app-password"},
		{Name: "USER", Value: "app-user"},
	}, resolved.Env)
	assert.Equal(t, int32(1), reads.Load(), "mappings that share a Vault path must use one read")

	stack.SecretMappings = append(stack.SecretMappings, portainer.StackSecretMapping{SourceID: src.ID, Path: "secret/app", Key: "MISSING"})
	_, err = stackWithResolvedSecrets(t.Context(), store, stack)
	require.EqualError(t, err, fmt.Sprintf(`failed to resolve secret MISSING from source %d: vault secret key "MISSING" was not found`, src.ID))
}
