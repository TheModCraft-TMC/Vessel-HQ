# Vessel HQ release cycle

Changes go through `develop`, then a beta release, then a stable release
after the beta has passed its runtime checks. We publish when the candidate
is ready. If testing finds a release-blocking issue, fix it on `develop` and
publish the next beta number.

[RELEASE_VERSION](RELEASE_VERSION) is the Vessel HQ application version. Update
it and add `docs/releases/<version>.md` in the release preparation commit. The
Portainer API and datastore compatibility version is tracked separately.

## 1. Integrate and verify on develop

- Merge reviewed fixes into `develop` after the relevant CI checks pass.
  Include the user-visible changes and any upgrade information in the release
  notes.
- Check the release commit's frontend, backend, and Linux image results. A
  successful PR or `develop` build confirms validation. Image publication
  runs as a separate release step.

## 2. Publish and test a beta

1. Set the next version in `RELEASE_VERSION`, such as `1.3.5-beta.6`. Run
   `bash scripts/check-release-version.sh` and merge the release preparation.
2. Push the matching Git tag, such as `v1.3.5-beta.6`, on the verified
   `develop` commit. The [prerelease workflow](.github/workflows/native-extension-prerelease.yml)
   validates the tag, builds and smoke-tests Linux AMD64 and ARM64, and
   publishes a GitHub prerelease with the Linux archives, `SHA256SUMS`, and
   `IMAGE.txt`. To publish under a maintainer's account, create a draft
   prerelease for the tag under that account. CI uploads the verified assets
   to the draft. Publish it from the same account after CI succeeds.
3. Verify that the versioned image and `beta` alias on Docker Hub and GHCR
   resolve to the image index in `IMAGE.txt`. The `beta` alias advances when
   publication succeeds. Every versioned image and Git tag keeps its original
   identity.
4. Deploy the pinned digest to the chosen beta environment when deployment is
   approved. Keep a datastore backup and the previous image for rollback.
   Verify the running Vessel version, login and API, then exercise the
   workflows affected by the release. Record fixture results and live
   acceptance separately.

## 3. Publish stable

Once the beta passes acceptance, set the suffix-free version in
`RELEASE_VERSION`, add its final notes, and verify the stable release commit
on `develop`. Create the matching stable Git tag on that commit.

Run [Build Linux image](.github/workflows/build-linux-image.yml) with
`workflow_dispatch` on the verified release ref. If a `version_tag` input is
supplied, it must match `RELEASE_VERSION`. The suffix-free version publishes
the immutable image and advances `latest` after registry verification.
Publish the stable GitHub release notes after the image is available, and
verify both registries and both Linux architectures before announcing it.

## Distribution and follow-up

- Docker Hub is [themodcrafttmc/vessel-hq](https://hub.docker.com/r/themodcrafttmc/vessel-hq).
  The GHCR mirror is `ghcr.io/themodcraft-tmc/vessel-hq`. Use a registry digest
  when reproducing a deployment or rolling back.
- Record the release commit, workflow result, image digest, and any deployment
  checks in the [handoff](docs/agent-handoff/README.md). A tag, published image,
  and running deployment are separate checkpoints.
- Extension packages follow their own release cycle in the
  [Vessel HQ Extensions repository](https://github.com/TheModCraft-TMC/Vessel-HQ-Extensions#releases).
