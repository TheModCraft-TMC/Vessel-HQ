# Pin multi-platform indexes so amd64 and arm64 builds use reviewed bases.
FROM node:24.21.0-alpine@sha256:ebfe2f90462722a7a4de65e91990e97fe0d401c70e0e762c5b53302f905ec1c1 AS node-runtime

# Alpine's CA bundle minus the eMudhra emSign Root CA - G1 (related to the
# CVE-2026-111943 incident), matching the bundle portainer/base shipped.
# Filter by SHA-256 fingerprint so a renamed or reordered bundle cannot slip
# it back in; the build fails if the bundle comes out (nearly) empty.
FROM alpine:3.25.1@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e AS ca-bundle
ARG EXCLUDED_CA_SHA256="40:F6:AF:03:46:A9:9A:A1:CD:1D:55:5A:4E:9C:CE:62:C7:F9:63:46:03:EE:40:66:15:83:3D:C8:C8:D0:03:67"
RUN apk add --no-cache openssl \
  && mkdir /ca && cd /ca \
  && awk '/-----BEGIN CERTIFICATE-----/{n++; inside=1} inside{print > ("cert-" n ".pem")} /-----END CERTIFICATE-----/{inside=0; close("cert-" n ".pem")}' /etc/ssl/certs/ca-certificates.crt \
  && for cert in cert-*.pem; do \
       fingerprint=$(openssl x509 -in "$cert" -noout -fingerprint -sha256 | cut -d= -f2); \
       if [ "$fingerprint" = "$EXCLUDED_CA_SHA256" ]; then echo "Excluding $fingerprint"; else cat "$cert" >> /ca-certificates.crt; fi; \
     done \
  && test "$(grep -c 'BEGIN CERTIFICATE' /ca-certificates.crt)" -gt 100

# Security review (docker:S6471): root is intentional for existing /data volumes
# and local Docker/Podman sockets. A fixed non-root UID would break host socket
# access and upgrades. Deploy only with trusted sockets; --user may override it.
FROM alpine:3.25.1@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e AS production

ARG TARGETARCH
ARG COMPOSE_UNPACKER_IMAGE=themodcrafttmc/compose-unpacker:2.39.3.2.4
ENV COMPOSE_UNPACKER_IMAGE=${COMPOSE_UNPACKER_IMAGE}
ENV HOSTNAME=127.0.0.1 \
  PORT=8999 \
  PORTAINER_FRONTEND_ORIGIN=http://127.0.0.1:8999

LABEL org.opencontainers.image.title="Vessel HQ" \
  org.opencontainers.image.description="Vessel HQ container management for Docker, Kubernetes, and Swarm." \
  org.opencontainers.image.vendor="TheModCraft" \
  com.docker.desktop.extension.api.version=">= 0.2.2" \
  com.docker.extension.detailed-description="<p>Vessel HQ provides a focused interface for managing Docker, Kubernetes, and Swarm environments.</p><ul><li>Inspect containers and logs</li><li>Open container consoles</li><li>Deploy applications and stacks</li><li>Manage reusable templates</li></ul>"

COPY dist/mustache-templates /mustache-templates/
COPY --chmod=0755 dist/portainer-${TARGETARCH} /portainer
# Node is copied from the official image; its musl loader comes from Alpine
# itself, so only the C++ runtime libraries it links against are installed.
RUN apk add --no-cache libstdc++ libgcc
COPY --from=ca-bundle /ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=node-runtime /usr/local/bin/node /usr/local/bin/node
COPY dist/next /next/
COPY build/next-entrypoint.js /next-entrypoint.js

COPY build/docker-extension /

# storybook exists only in portainerci builds
COPY dist/storybook* /storybook/

VOLUME /data
WORKDIR /

EXPOSE 9000
EXPOSE 9443
EXPOSE 8000

ARG GIT_COMMIT=unspecified
ARG BUILD_DATE=unspecified
LABEL git_commit=$GIT_COMMIT \
  org.opencontainers.image.revision=$GIT_COMMIT \
  org.opencontainers.image.created=$BUILD_DATE \
  org.opencontainers.image.title="Vessel HQ" \
  org.opencontainers.image.description="Vessel HQ container management server." \
  org.opencontainers.image.vendor="TheModCraft" \
  io.portainer.server="true"

ENTRYPOINT ["/usr/local/bin/node", "/next-entrypoint.js"]
