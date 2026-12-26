# Troubleshooting

## `expected one of "git"|"helm"|"oci"`

The generated API contract is stale. Confirm `SourceTypeVault` exists in `api/http/handler/gitops/sources/types.go`, run `make generate-api`, and commit the Swagger, OpenAPI, generated TypeScript, SDK, and Zod changes. Do not add `vault` only to `zod.gen.ts`.

## Connection test succeeds but secret reads fail

The connection test accepts healthy, standby, and replication-mode Vault health responses and validates the token with `lookup-self`; it does not prove the token can read a particular mount or path. Check the token policy, namespace, KV version, and secret mapping path. The mapping path must include the mount and must not include `/v1/`.

For a KV v2 mount named `kv`, whole-mount read access requires `read` on `kv/data/*`; folder expansion also requires `list` on `kv/metadata` and `read,list` on `kv/metadata/*`. A token that names a policy which does not exist can pass `lookup-self` and still receive 403 responses on secret reads.

## A periodic token is not renewed

Automatic renewal applies only when `lookup-self` reports both `renewable: true` and a positive `period`. Portainer checks at startup and hourly, and renews when TTL is at or below half the period. Verify the token was created with `-period`, that its policy is still present, and that either the internal or public Vault address is reachable. Portainer logs renewal failures by source ID without logging the credential.

## Vault becomes unavailable while the reverse proxy redeploys

Set the source's public address to the stable Vault domain and set **Internal Vault Address** to a direct URL reachable from the Portainer container or host. Portainer tries the internal address first and falls back to the public address. A Docker service name only works when Portainer and Vault share a Docker network; otherwise use a directly reachable private IP and port.

## KV v2 returns 404

Verify the configured KV version and mount name. Portainer converts `kv/app` to `/v1/kv/data/app`. Supplying a Vault UI path or omitting the mount produces the wrong API URL.

## Folder mappings fail behind a proxy

Portainer tries `LIST` first and retries with `GET ?list=true` only after 405 or 501. Check whether the proxy forwards one of those methods and preserves the query string and Vault headers. Other status codes are returned as folder-list failures.

## A folder mapping creates unexpected names

Only direct, non-folder children are expanded. A child with one value becomes `<child>`; a child with multiple values becomes `<child>_<key>`. Nested folders are skipped. Use explicit keyed mappings when stable custom names are required.

## Updating a source loses or exposes a token

The edit form should omit an unchanged token. The pointer-based update payload must leave stored authentication untouched when the token field is absent. Every response must pass through a sanitized DTO or `redactVaultSource`; add a regression test before changing this behavior.

## No Vault providers appear in stack creation

Check that the list request uses `type=vault`, that `sources.SourceType` accepts it, and that the response source has public type `"vault"`. Then inspect the generated Zod list query and response schemas. Finally verify the current user can read the source under its source access-control settings.

## Vault secret sync shows "Changed in Vault"

A mapped secret was rotated, or a secret was added to or removed from a mapped folder, since the stack was deployed. Vessel does not redeploy on its own yet (#427 to #429). Redeploy the stack, and the next check shows `synced` with baseline `deploy`.

## Vault secret sync shows "Revoked" or "Access denied"

`revoked` comes from Vault: the token gets 403 for the path, the path is gone (404), or its current KV v2 version was deleted or destroyed. Fix the policy or restore the secret. `denied` comes from Vessel: the user who last changed the stack (or created it, if nobody changed it since) may no longer use the Vault source, or was deleted. Share the source with them again, or have someone who may use it save the stack. Running containers are not affected by either state, but the next deployment fails.

## Vault secret sync only reads values for a KV v2 source

The token cannot read `<mount>/metadata/<path>` (and, for folders, `LIST` it), so the check falls back to reading the values. Grant `read` on `kv/metadata/<path>` (`read,list` for folders) to let it compare versions only.
