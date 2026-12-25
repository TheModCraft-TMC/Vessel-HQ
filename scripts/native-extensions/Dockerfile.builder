# Build this separately reviewed toolchain image before accepting extension code.
# NODE_IMAGE must be a vetted Node 24.21+ image pinned with @sha256:... .
# BUN_IMAGE must be the glibc (Debian) Bun image matching packageManager, pinned
# with @sha256:... ; only its single static-glibc executable is copied.
ARG NODE_IMAGE=node:24.21.0-bookworm@sha256:3d27e5c11e5786e309ec3e03f93ae536eb36e6e5eb3714d5eb3300a36157add0
ARG BUN_IMAGE=oven/bun:1.5.0-debian@sha256:5093ee12bc622d7a9bff71ead39a6f248e68d4161646ed6a208daa9464464709
FROM ${BUN_IMAGE} AS bun
FROM ${NODE_IMAGE}
USER root
RUN apt-get update && apt-get install -y --no-install-recommends git ripgrep && rm -rf /var/lib/apt/lists/*
COPY --from=bun /usr/local/bin/bun /usr/local/bin/bun
WORKDIR /opt/vessel
# Context contains only reviewed root dependency inputs, never extension sources.
# Install Linux-native packages in Linux; Darwin node_modules cannot be reused.
COPY package.json bun.lock bunfig.toml ./
COPY patches/ ./patches/
# No package lifecycle scripts run. The native packages (esbuild, @swc/core,
# unrs-resolver) resolve their Linux binaries from the platform-specific
# optional packages pinned in bun.lock, so they need no install hooks.
RUN bun install --frozen-lockfile --ignore-scripts
COPY lock.sha256 validate.mjs ./
RUN mkdir -p /opt/vessel/node_modules/.cache /opt/vessel/node_modules/.vite /opt/vessel/node_modules/.vite-temp \
    && chown -R node:node /opt/vessel/node_modules/.cache /opt/vessel/node_modules/.vite /opt/vessel/node_modules/.vite-temp
WORKDIR /workspace
USER node
