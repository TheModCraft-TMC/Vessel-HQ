package deployments

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/dataservices"
	sourceDS "github.com/portainer/portainer/api/dataservices/source"
	"github.com/portainer/portainer/api/gitops/secrets"
)

// redactedSecretValue replaces resolved secret values in messages that leave the deployment.
const redactedSecretValue = "[redacted]"

// ResolveStackSecrets returns a copy of the stack with its secret mappings resolved into Env.
// The copy has no secret mappings left, so the deployer does not resolve them again: validate
// the copy, pass it to the deployer, and never persist it.
func (d *stackDeployer) ResolveStackSecrets(ctx context.Context, stack *portainer.Stack) (*portainer.Stack, error) {
	return stackWithResolvedSecrets(ctx, d.dataStore, stack)
}

// RedactResolvedSecrets removes from err the secret values that resolving the stack added to
// its environment, so validation errors on resolved content cannot disclose them.
func RedactResolvedSecrets(err error, stack, resolvedStack *portainer.Stack) error {
	if err == nil || stack == nil || resolvedStack == nil || stack == resolvedStack {
		return err
	}

	stored := make(map[portainer.Pair]struct{}, len(stack.Env))
	for _, pair := range stack.Env {
		stored[pair] = struct{}{}
	}

	var secretValues []string
	for _, pair := range resolvedStack.Env {
		if _, ok := stored[pair]; !ok && pair.Value != "" {
			secretValues = append(secretValues, pair.Value)
		}
	}

	if len(secretValues) == 0 {
		return err
	}

	// Replace longer values first so a value that contains another is not partially kept
	slices.SortFunc(secretValues, func(a, b string) int { return len(b) - len(a) })

	message := err.Error()
	for _, value := range secretValues {
		message = strings.ReplaceAll(message, value, redactedSecretValue)
	}

	return errors.New(message)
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
	resolveValues := func(src *portainer.Source, path string) (map[string]string, error) {
		cacheKey := vaultSecretPath{sourceID: src.ID, path: path}
		if values, ok := readValues[cacheKey]; ok {
			return values, nil
		}

		values, err := secrets.ResolveVaultSecretValues(ctx, src.Vault, path)
		if err != nil {
			return nil, err
		}

		readValues[cacheKey] = values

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

	return &resolvedStack, nil
}

func upsertEnv(env *[]portainer.Pair, indexByName map[string]int, name, value string) {
	if idx, ok := indexByName[name]; ok {
		(*env)[idx].Value = value
		return
	}

	indexByName[name] = len(*env)
	*env = append(*env, portainer.Pair{Name: name, Value: value})
}
