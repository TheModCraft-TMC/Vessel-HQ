package deployments

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	sourceDS "github.com/portainer/portainer/api/dataservices/source"
	"github.com/portainer/portainer/api/gitops/secrets"
)

// ResolveStackSecrets returns a copy of the stack with its secret mappings resolved into Env.
// The copy has no secret mappings left, so the deployer does not resolve them again: validate
// the copy, pass it to the deployer, and never persist it.
func (d *stackDeployer) ResolveStackSecrets(ctx context.Context, stack *portainer.Stack) (*portainer.Stack, error) {
	return stackWithResolvedSecrets(ctx, d.dataStore, stack)
}

func stackWithResolvedSecrets(ctx context.Context, dataStore dataservices.DataStore, stack *portainer.Stack) (*portainer.Stack, error) {
	if stack == nil || len(stack.SecretMappings) == 0 {
		return stack, nil
	}

	resolvedEnv := append([]portainer.Pair{}, stack.Env...)
	indexByName := make(map[string]int, len(resolvedEnv))
	for i, pair := range resolvedEnv {
		indexByName[pair.Name] = i
	}

	// Read each Vault secret once per resolution, so mappings that share a path
	// cannot mix values from before and after a rotation
	type vaultSecretPath struct {
		sourceID portainer.SourceID
		path     string
	}
	readValues := make(map[vaultSecretPath]map[string]string)
	// What was read, in mapping order, for the deployer to record once the deployment worked
	var versions []portainer.StackSecretVersions
	resolveValues := func(src *portainer.Source, path string) (map[string]string, error) {
		cacheKey := vaultSecretPath{sourceID: src.ID, path: path}
		if values, ok := readValues[cacheKey]; ok {
			return values, nil
		}

		values, secretVersions, err := secrets.ResolveVaultSecretValuesWithVersions(ctx, src.Vault, path)
		if err != nil {
			return nil, err
		}

		readValues[cacheKey] = values
		read := portainer.StackSecretVersions{SourceID: src.ID, Path: SecretSyncPath(path), Versions: secretVersions}
		if secretVersions == nil {
			read.Fingerprint = secrets.FingerprintValues(values)
		}
		versions = append(versions, read)

		return values, nil
	}

	for _, mapping := range stack.SecretMappings {
		src, err := dataStore.Source().Read(sourceDS.InsecureNewAdminContext(), mapping.SourceID)
		if dataStore.IsErrObjectNotFound(err) {
			return nil, fmt.Errorf("secret source %d was not found", mapping.SourceID)
		} else if err != nil {
			return nil, fmt.Errorf("failed to read secret source %d: %w", mapping.SourceID, err)
		}

		if src.Type != portainer.SourceTypeVault || src.Vault == nil {
			return nil, fmt.Errorf("secret source %d is not a Vault source", mapping.SourceID)
		}

		key := strings.TrimSpace(mapping.Key)
		if key == "" {
			values, err := resolveValues(src, mapping.Path)
			if err != nil {
				return nil, fmt.Errorf("failed to resolve secrets from source %d: %w", mapping.SourceID, err)
			}

			keys := make([]string, 0, len(values))
			for name := range values {
				keys = append(keys, name)
			}
			sort.Strings(keys)

			for _, secretKey := range keys {
				name := strings.TrimSpace(secretKey)
				if name == "" {
					return nil, errors.New("secret mapping environment variable name is required")
				}
				upsertEnv(&resolvedEnv, indexByName, name, values[secretKey])
			}

			continue
		}

		name := strings.TrimSpace(mapping.Name)
		if name == "" {
			name = key
		}

		values, err := resolveValues(src, mapping.Path)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve secret %s from source %d: %w", name, mapping.SourceID, err)
		}

		value, ok := values[key]
		if !ok {
			return nil, fmt.Errorf("failed to resolve secret %s from source %d: vault secret key %q was not found", name, mapping.SourceID, key)
		}

		upsertEnv(&resolvedEnv, indexByName, name, value)
	}

	resolvedStack := *stack
	resolvedStack.Env = resolvedEnv
	resolvedStack.SecretMappings = nil
	resolvedStack.ResolvedSecretVersions = versions

	return &resolvedStack, nil
}

// SecretSyncPath is the form of a mapping's Vault path that sync status records use
func SecretSyncPath(path string) string {
	return strings.Trim(strings.TrimSpace(path), "/")
}

func upsertEnv(env *[]portainer.Pair, indexByName map[string]int, name, value string) {
	if idx, ok := indexByName[name]; ok {
		(*env)[idx].Value = value
		return
	}

	indexByName[name] = len(*env)
	*env = append(*env, portainer.Pair{Name: name, Value: value})
}
