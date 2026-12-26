package secrets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	portainer "github.com/portainer/portainer/api"
)

// ErrNoVaultVersions means Vault keeps no versions for the source (KV v1), so a change can only
// be seen by reading the values
var ErrNoVaultVersions = errors.New("the Vault source keeps no secret versions")

// VaultSecretDeletedError is a KV v2 secret whose current version was deleted or destroyed: a
// deployment can no longer read it
type VaultSecretDeletedError struct {
	Path string
}

func (err *VaultSecretDeletedError) Error() string {
	return fmt.Sprintf("the current version of Vault secret %q was deleted", err.Path)
}

// VaultStatusCode returns the HTTP status Vault answered with, if err comes from a Vault answer
func VaultStatusCode(err error) (int, bool) {
	for _, code := range []int{http.StatusForbidden, http.StatusNotFound} {
		if isVaultStatusError(err, code) {
			return code, true
		}
	}

	if statusErr, ok := errors.AsType[*vaultStatusError](err); ok {
		return statusErr.statusCode, true
	}

	return 0, false
}

// ReadVaultSecretVersions returns the current KV v2 version of the secret at secretPath, or of
// each secret of the folder at secretPath, keyed the same way as
// ResolveVaultSecretValuesWithVersions. It reads metadata only, never values. It returns
// ErrNoVaultVersions for KV v1, and a 403 status error when the token may not read metadata.
func ReadVaultSecretVersions(ctx context.Context, config *portainer.VaultConfig, secretPath string) (map[string]int, error) {
	if config == nil {
		return nil, errors.New("vault configuration is required")
	}

	if config.KVVersion != 2 {
		return nil, ErrNoVaultVersions
	}

	secretPath = normalizeVaultSecretPath(secretPath)
	if secretPath == "" {
		return nil, errors.New("vault secret path is required")
	}

	version, err := readVaultSecretVersion(ctx, config, secretPath)
	if err == nil {
		return map[string]int{secretPath: version}, nil
	}

	if !isVaultStatusError(err, http.StatusNotFound) {
		return nil, err
	}

	// Not a secret: a folder, as for deployments
	keys, listErr := listVaultSecretKeys(ctx, config, secretPath)
	if listErr != nil {
		return nil, fmt.Errorf("vault secret path %q was not found as a secret or a folder: %w", secretPath, listErr)
	}

	versions := make(map[string]int)
	for _, key := range keys {
		key = strings.TrimSpace(key)
		if key == "" || strings.HasSuffix(key, "/") {
			continue
		}

		childPath := vaultSecretChildPath(secretPath, key)
		version, err := readVaultSecretVersion(ctx, config, childPath)
		if err != nil {
			return nil, fmt.Errorf("failed to read the metadata of Vault secret %q: %w", childPath, err)
		}

		versions[childPath] = version
	}

	return versions, nil
}

func readVaultSecretVersion(ctx context.Context, config *portainer.VaultConfig, secretPath string) (int, error) {
	return tryVaultAddresses(config, func(address string) (int, error) {
		return readVaultSecretVersionAtAddress(ctx, config, address, secretPath)
	})
}

func readVaultSecretVersionAtAddress(ctx context.Context, config *portainer.VaultConfig, address, secretPath string) (int, error) {
	// The list path of KV v2 is the metadata path
	endpoint, err := vaultURL(address, vaultSecretListAPIPath(config.KVVersion, secretPath))
	if err != nil {
		return 0, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, err
	}
	applyVaultHeaders(req, config)

	resp, err := NewVaultClient(config.TLSSkipVerify).httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, &vaultStatusError{operation: "metadata read", statusCode: resp.StatusCode}
	}

	var payload struct {
		Data struct {
			CurrentVersion int `json:"current_version"`
			Versions       map[string]struct {
				DeletionTime string `json:"deletion_time"`
				Destroyed    bool   `json:"destroyed"`
			} `json:"versions"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return 0, err
	}

	current := payload.Data.CurrentVersion
	if current <= 0 {
		// Metadata without versions, such as a folder that also has a metadata entry
		return 0, &vaultStatusError{operation: "metadata read", statusCode: http.StatusNotFound}
	}

	if v, ok := payload.Data.Versions[strconv.Itoa(current)]; ok && (v.DeletionTime != "" || v.Destroyed) {
		return 0, &VaultSecretDeletedError{Path: normalizeVaultSecretPath(secretPath)}
	}

	return current, nil
}
