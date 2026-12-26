# Architecture and data flow

## Components

| Responsibility                                                | Primary files                                                                                                                                           |
| ------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Persistent source and stack mapping models                    | `api/portainer.go`                                                                                                                                      |
| Source type conversion and list filtering                     | `api/http/handler/gitops/sources/types.go`, `list.go`                                                                                                   |
| Create, update, read, redact, and connection-test handlers    | `api/http/handler/gitops/sources/create_vault.go`, `update_vault.go`, `get.go`, `source_connection.go`, `handler.go`                                    |
| Vault HTTP requests, KV path conversion, and folder expansion | `api/gitops/secrets/vault.go`                                                                                                                           |
| Periodic token renewal worker                                 | `api/gitops/secrets/renewer.go`                                                                                                                         |
| Deploy-time mapping resolution                                | `api/stacks/deployments/secret_mappings.go` and the deployer entry points in the same package                                                           |
| Source create/edit UI                                         | `app/react/portainer/gitops/sources/`                                                                                                                   |
| Stack mapping UI and payload conversion                       | `app/react/common/stacks/SecretMappingsFieldset.tsx`, `app/react/common/stacks/queries/useCreateStack/`, and `app/react/common/stacks/EditGitSettings/` |
| Generated API contract and runtime validators                 | `api/docs/swagger.yaml`, `api/docs/openapi.yaml`, and `app/react/portainer/generated-api/portainer/`                                                    |

Paths in the last row are generated artifacts. Change Go declarations and Swagger annotations, then regenerate them.

## Source lifecycle

1. An administrator creates or tests a Vault source through `/gitops/sources/vault` or `/gitops/sources/vault/test`.
2. `VaultSourceCreatePayload.Validate` currently allows only the `token` authentication method and requires a non-empty token.
3. `BuildVaultSource` defaults KV version `0` to version `2`, trims user-entered public address/internal address/namespace/name values, and stores the configuration as `portainer.SourceTypeVault`.
4. Read responses expose connection metadata but not the token. Create and update responses call `redactVaultSource` before serialization.
5. Updates and stored-source connection tests use the generic `/{id}` and `/{id}/test` routes, dispatching on the stored numeric `portainer.SourceType`.

Create and pre-save test routes are administrator-only. Other source routes use normal authenticated source access checks. Preserve that distinction deliberately if authorization changes.

## Deployment flow

1. A stack stores zero or more `StackSecretMapping` values: `sourceId`, `path`, optional `key`, and optional target `name`.
2. Each local or remote deployer calls `stackWithResolvedSecrets` before invoking the deployment implementation.
3. The resolver loads the referenced source and rejects non-Vault sources.
4. With a `key`, one Vault value is read and written to `name`; if `name` is empty, the key is used.
5. Without a `key`, all values at the path are injected. If a read returns 404, the backend lists direct children and reads each non-folder child.
6. Existing environment variables with the same name are replaced; new variables are appended.
7. The stored stack is not mutated. Resolution returns a shallow stack copy with a separate environment slice for that deployment.

Folder expansion names a child containing one value after the child secret. For a child with several values, it uses `<child>_<key>`. Nested folders are skipped rather than recursively expanded.

## Vault HTTP behavior

All requests use a dedicated client with a 15-second timeout. When an internal address is configured, the backend tries it first and falls back to the public/domain address if the request fails. This keeps secret resolution working while the public reverse proxy is being redeployed. `tlsSkipVerify` clones the default transport and disables certificate verification only for that client. Token and namespace headers are applied centrally by `applyVaultHeaders`.

For a mapping path such as `kv/app`:

| Operation   | KV v1        | KV v2                 |
| ----------- | ------------ | --------------------- |
| Read        | `/v1/kv/app` | `/v1/kv/data/app`     |
| List folder | `/v1/kv/app` | `/v1/kv/metadata/app` |

Folder listing first uses the Vault `LIST` method. A 405 or 501 response retries with `GET ...?list=true` for proxies that do not pass `LIST`.

## Periodic token renewal

Portainer starts one Vault token renewal worker with the application lifecycle. It checks all stored Vault sources immediately at startup and every hour afterward. For each source, it calls `auth/token/lookup-self`. Renewable periodic tokens are renewed through `auth/token/renew-self` when their remaining TTL is at or below half of their configured period. Non-periodic and non-renewable tokens are left unchanged. Lookup and renewal use the same internal-first address fallback, namespace, TLS, and token-header behavior as secret reads. Logs identify only the source and renewed TTL; they never include the token.

## Background secret sync

`gitops/secretsync.Reconciler` checks the secret mappings of every stack on an interval (`--secret-sync-interval`, default `5m`, at least `30s`) and records whether the secrets changed since the stack was deployed. It delivers nothing and redeploys nothing: phases #427 to #429 build delivery on the state it keeps.

**What is compared.** Each successful deployment that resolved mappings records what it read. The resolved stack copy carries `ResolvedSecretVersions` (never stored), and the deployer passes them to the reconciler only after the deployment worked, including starts and remote (compose-unpacker) deployments. For KV v2 that is the version of each secret read, taken from the data response's `metadata.version`: the mapped path itself, or every secret of a mapped folder. For KV v1, which has no versions, it is an HMAC of the values. The HMAC key is random per process, and the fingerprint lives only in memory.

**How a check reads Vault.** For KV v2 it reads metadata only: `GET <mount>/metadata/<path>` for `current_version`, and for a folder `LIST` plus a metadata read of each secret. It never reads values. If the token may not read metadata (403), or for KV v1, it reads the values and compares fingerprints without keeping the values.

**States**, per Vault source and path (mappings that share a path share an entry):

| State | Meaning |
| --- | --- |
| `pending` | Not checked yet |
| `synced` | Vault holds what the stack was deployed with |
| `changed` | A secret was rotated, added to or removed from a mapped folder since the deployment |
| `error` | The check failed for a reason that may pass (network, 5xx, sealed Vault). The last good versions are kept and the stack is retried with backoff: 15 s doubling up to the interval, ±20 % jitter |
| `revoked` | Vault answers 403 or 404, or the current KV v2 version was deleted or destroyed. The next deployment will fail. Not retried faster |
| `denied` | The user who last changed the stack (`UpdatedBy`, else `CreatedBy`) may no longer use the Vault source in Vessel. The same check as on save runs on every pass, and Vault is not read |

**Baseline.** `deploy` means a deployment recorded the versions. `first-check` means no deployment was recorded since sync started (stacks deployed before the upgrade, or KV v1 stacks after a restart), so the first check is taken as deployed. A rotation that happened before that check is not seen until the next deployment.

**Storage.** One record per stack in the `stack_secret_sync` bucket holds versions, states, timestamps and redacted errors (at most 300 characters), never values or fingerprints. Records of deleted stacks and stacks without mappings are removed at the next pass. The bucket is not part of the backup export: it is rebuilt by checks and deployments.

**Triggers.** Besides the interval, a committed Vault source change (`SourceChanged`) checks every stack that uses the source, a mapping added to a stack is checked at the next pass, and `POST /stacks/{id}/secret_sync` checks one stack at once (at most every 10 seconds). `GET /stacks/{id}/secret_sync` returns the status, and the stack page shows it under **Vault secret sync**.
