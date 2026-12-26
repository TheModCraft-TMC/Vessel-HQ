# Release and deployment

## Registry transition policy

The current stable Vessel HQ release is `1.3.3`; see its [release notes](../releases/1.3.3.md). Version `1.3.2` and its [release notes](../releases/1.3.2.md) retain the earlier release history. Version `1.3.1` and its [release notes](../releases/1.3.1.md) describe the dependency compatibility repairs and restored CSS Module styles. The [1.3.0 release notes](../releases/1.3.0.md) describe the component-scoped environment migration, refreshed control surfaces, and unified local development workflow. The [1.2.5 release notes](../releases/1.2.5.md) describe complete stale-session invalidation and corrected environment icons, the [1.2.4 release notes](../releases/1.2.4.md) describe the public login routing fix, the [1.2.3 release notes](../releases/1.2.3.md) describe the persistent navigation shell and stable table loading states, the [1.2.2 release notes](../releases/1.2.2.md) describe the Cloudflare streamed-HTML compatibility hotfix, the [1.2.1 release notes](../releases/1.2.1.md) describe the CSP and SSO hotfix, and the [1.2.0 release notes](../releases/1.2.0.md) describe the initial migration and verification scope. Keep the existing `themodcrafttmc/portainer` repository and its historical tags intact.

On October 16, 2026 the maintainer selected `themodcrafttmc/vessel-hq` on Docker Hub for new Vessel images. New releases also publish the identical OCI index to `ghcr.io/themodcraft-tmc/vessel-hq`. Historical `themodcrafttmc/portainer` tags stay intact. The build commands, workflows, update discovery, and UI links now target the selected Vessel repository. The experimental `1.3.1-beta.1` is described in the [native extension prerelease guide](../releases/native-extensions-prerelease.md); it does not replace stable `latest`.

The maintained Docker Hub overview source is [docs/dockerhub-overview.md](../dockerhub-overview.md). Its public overview uses the canonical `themodcrafttmc/vessel-hq` namespace and working `develop` asset URLs.

## One-time 1.3.0 replacement

On October 12, 2026 the maintainer explicitly requested replacing the existing
1.3.0 publication with the finalized frontend migration. Preserve the original
source/release as `v1.3.0-beta.1` and the original image as
`themodcrafttmc/portainer:1.3.0-beta.1` before moving stable references. Its OCI
index is `sha256:0dfafdaa5d3037c5eec78a23295411962fa4a57b53a0173bec87facc41a43d45`.
The archive keeps its original embedded version. See the
[prerelease notes](../releases/1.3.0-beta.1.md).

This specific replacement is an exception to the immutable-version rule below;
it does not authorize future tag reuse or registry changes. Publish the new
multi-architecture image, verify it, then move `latest` to that same digest.
Consumers must explicitly pull/recreate because the version string is unchanged.
The normal CI guard remains in place; perform this authorized replacement through
the local release publishing path.

Later on October 12, 2026 the maintainer explicitly authorized replacing 1.3.0
again with the table rendering fix and deploying it to Node4. This additional
exception applies only to that fix; preserve the existing beta archive and keep
the previous Node4 container available for rollback.

## Authorized 1.3.2 UI repair

On October 31, 2026 the maintainer requested repairing sidebar icon spacing and
white environment-statistics text while retaining `1.3.2`. The manual workflow's
`reissue_ui_digest` input accepts only the original index
`sha256:da06e29cafd61278ff86ef4a25b600199e5e914f085066e848ab2eee64999014`
and version `1.3.2`. Before overwriting the version, it archives that index as
`1.3.2-before-sidebar-stats-fix` in both maintained registries. It then verifies
the replacement in both registries before the normal publisher moves `latest`.
Unexpected current or archive digests fail closed. Ordinary releases still
refuse existing version tags. Preserve the original Git source under
`v1.3.2-before-sidebar-stats-fix` before aligning `v1.3.2` with the repaired source.
Existing installations require an explicit pull and recreation.

## Build and publish

The release source is `RELEASE_VERSION`. `scripts/build-release-context.sh` builds the frontend once and produces static Linux binaries for both AMD64 and ARM64 under `dist/release-context/`, with binary checksums in `SHA256SUMS`. Use Node 24.21.0 LTS, Bun 1.5.0, and the Go version in `backend-src/go.mod`.

Build, test, and publish release images locally from the committed source using the release context below. The native extension prerelease workflow handles `v*-beta.*` tags. Release tags do not trigger the separate Linux image workflow. Pushes to `develop` validate and build; the workflow also remains available for an explicitly requested manual dispatch, whose supplied version must match the version file. The workflow refuses an existing published tag or a failed registry lookup, publishes the immutable version, verifies its digest and both platforms, then promotes that digest to the matching channel alias and checks the alias digest. Beta versions ending in `-beta.N`, or `-beta.N.M` for a follow-up build of beta N such as `1.3.5-beta.7.2`, use `beta`; numeric stable versions use `latest`.

Commit the release changes before tagging or generating the final publication context so that the embedded Git revision identifies the released source. Never reuse an existing published version tag.

The generated `BUILD-IMAGE.txt` contains the exact commands for the release:

```sh
./scripts/build-release-context.sh
cd dist/release-context
docker buildx build --platform linux/amd64,linux/arm64 \
  -t themodcrafttmc/vessel-hq:1.3.3 --push .
docker buildx imagetools create \
  -t themodcrafttmc/vessel-hq:latest \
  themodcrafttmc/vessel-hq:1.3.3
```

The immutable version is published and verified before the channel alias is moved. The workflows use `scripts/publish-release-mirrors.sh` with Skopeo to copy all manifests and blobs while preserving the index digest across both registries. Both registry references and channel aliases must resolve to the same OCI index digest and contain `linux/amd64` and `linux/arm64` manifests. `DOCKERHUB_USERNAME` and `DOCKERHUB_TOKEN` repository secrets authorize Docker Hub; Actions uses `GITHUB_TOKEN` for GHCR. The Linux image workflow also accepts `mirror_source_digest` with a beta `version_tag` to mirror an already successful canonical tagged prerelease without rebuilding. This mode verifies the successful release workflow and refuses conflicting immutable destination tags.

## Upgrade to the non-root runtime

Starting with 1.3.5-beta.6, Vessel runs as UID and GID `10001`. Fresh Docker
named volumes inherit the image's `/data` ownership. On first start Vessel creates
its database and data directories in an empty volume and opens the setup
screen; later starts reuse them. If `/data` cannot be written, Vessel stops
before opening the database, names the UID and GID it runs as, and changes no
existing data. For an existing volume or
bind mount, stop Vessel, archive the data with its original ownership and modes,
and change the data tree's ownership to `10001:10001` without following
symlinks. For Kubernetes, ensure the mounted PVC supports the same ownership
and that any separately mounted certificate or configuration is readable by
UID `10001`.

If the container uses a local Docker or Podman socket, add the socket's
numeric group to the container's supplementary groups. Use
`stat -c %g /var/run/docker.sock` on the Docker host to get the GID for
`docker run --group-add` or Compose `group_add`. Check that the socket allows
its group to connect and that its group is limited to users trusted to
administer the engine. Agent-based and remote API connections need no socket
group change.

## Migrate from upstream Portainer

Vessel HQ opens a Portainer CE data volume whose schema is Portainer 2.45.0 or
older. On first start it backs up the database, runs the standard migrations
and restores the backup if a migration fails; users, environments, stacks and
settings are kept.

Vessel refuses, before writing anything:

- a volume from a newer Portainer (2.45.1 and later, including 3.x): the log
  names the version found and the version supported;
- a Portainer Business Edition volume.

To migrate:

1. Stop the Portainer container and archive the volume with its ownership and
   modes, for example
   `docker run --rm -v portainer_data:/data -v "$PWD":/backup alpine tar -C /data -czpf /backup/portainer_data.tar.gz .`.
2. Upstream Portainer runs as root, Vessel as UID and GID `10001`: change the
   ownership of the volume's files, for example
   `docker run --rm -v portainer_data:/data alpine chown -R 10001:10001 /data`.
3. Start Vessel with the same volume at `/data`, and add the Docker socket's
   group as described in [the non-root runtime](#upgrade-to-the-non-root-runtime).
4. Sign in with an existing user. A second start keeps the migrated data.

To go back, stop Vessel, restore the archive into the volume with its original
ownership, and start Portainer again.

## Node 4 deployment

Node 4 runs the AMD64 image as a standalone Docker container named `portainer`. Preserve these runtime settings during replacement:

- restart policy `always`;
- host ports 8000 and 9443;
- volume `portainer_data:/data`;
- bind `/var/run/docker.sock:/var/run/docker.sock`;
- bridge networking.

Credentials stay outside this repository. The service-account descriptor refers to a macOS Keychain entry; never copy the password into scripts, documentation, shell history, or environment files.

Before replacement, pull the immutable image digest and verify its selected
architecture. Stop the prior container and back up the volume. Apply the
ownership migration when upgrading from a root-based release. Rename the prior
container to `portainer-rollback-<version>` and start the replacement with the
socket's supplementary group. Verify `https://127.0.0.1:9443/api/status`,
login, local Docker access, the running image digest, restart policy and startup
logs.

## Rollback

If startup or the HTTPS check fails:

1. stop and remove only the failed new `portainer` container;
2. restore the pre-upgrade datastore backup with its original ownership and permissions if the replacement migrated or opened the data;
3. rename the retained rollback container to `portainer`;
4. start it and verify `/api/status`.

The named `portainer_data` volume is never removed during deployment or rollback.
