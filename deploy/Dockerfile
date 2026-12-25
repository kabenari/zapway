# syntax=docker/dockerfile:1
#
# zapway gateway image: Node builds the admin UI, Go builds a static binary,
# the result runs as a non-root user on distroless (no shell, no package
# manager, no libc). Build from the repo root:
#
#   docker build -f deploy/Dockerfile -t zapway/gateway:dev .
#
# The file uses no BuildKit-only syntax (no RUN --mount cache), so it also
# builds with the classic builder on hosts that have no buildx. Layer caching
# still skips npm ci and go mod download until package-lock.json or go.mod change.
#
# Base images are pinned by multi-arch index digest; the tag is there for
# readers. To update, change both together (check that Dependabot's pull
# requests do, since these are ARG defaults rather than FROM lines). Distroless
# publishes only a rolling `nonroot` tag per Debian release.
ARG NODE_IMAGE=node:22.23.5-bookworm@sha256:452a97b71465cc1dfb61eddf8e5f3b6f156bab7de21f37d25d8a61eaccc24844
ARG GO_IMAGE=golang:1.25.14-bookworm@sha256:3b4a11519ad929d1e1d261a12cff056f0c85b735253d7d861346b9c6f8b36437
ARG RUNTIME_IMAGE=gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab

# ---- Stage 1: the admin UI ---------------------------------------------------
# `make ui` is the single source of truth for the UI build (same flags as the
# CI ui job). Skipping it would leave the 503 "UI not built" notice embedded.
FROM ${NODE_IMAGE} AS ui
WORKDIR /src
COPY Makefile ./
COPY ui/ ui/
COPY internal/admin/dist/.gitkeep internal/admin/dist/.gitkeep
RUN make ui NPM_CI_FLAGS="--ignore-scripts --engine-strict"

# ---- Stage 2: the static Go binary -------------------------------------------
FROM ${GO_IMAGE} AS build
ENV CGO_ENABLED=0 GOFLAGS=-trimpath GOTOOLCHAIN=local
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
COPY pkg/ pkg/
COPY providers/ providers/
COPY configs/ configs/
COPY ee/ ee/
COPY --from=ui /src/internal/admin/dist/ internal/admin/dist/
ARG VERSION=dev
ARG COMMIT=none
RUN go build -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT}" \
      -o /out/gateway ./cmd/gateway
# An empty /data to copy into the final stage, so that it can be owned by the
# runtime user.
RUN mkdir /data-skel

# ---- Stage 3: runtime --------------------------------------------------------
FROM ${RUNTIME_IMAGE}
ARG VERSION=dev
ARG COMMIT=none
LABEL org.opencontainers.image.title="zapway gateway" \
      org.opencontainers.image.description="Self-hosted, OpenAI-compatible AI gateway with an embedded admin UI" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${COMMIT}"
COPY --from=build /out/gateway /gateway
# A new named volume mounted at /data inherits this ownership, so the non-root
# user can create zapway.db and its -wal and -shm files on a fresh volume.
COPY --from=build --chown=65532:65532 /data-skel /data
COPY LICENSE THIRD_PARTY_NOTICES /licenses/
# The only ENVs. Secrets (GW_MASTER_KEY, GW_ADMIN_PASSWORD) are supplied at
# run time and are never baked into a layer.
ENV GW_DB_PATH=/data/zapway.db \
    GW_DATA_ADDR=:8080 \
    GW_ADMIN_ADDR=:8081 \
    GW_LOG_FORMAT=json
VOLUME ["/data"]
EXPOSE 8080 8081
USER 65532:65532
# Distroless has no curl or wget, so the binary probes its own /readyz.
HEALTHCHECK --interval=10s --timeout=4s --start-period=15s --retries=3 \
  CMD ["/gateway", "-healthcheck"]
# No CMD: flags append, e.g. `docker run image -log-level debug`.
ENTRYPOINT ["/gateway"]
