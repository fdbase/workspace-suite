# ==============================================================================
# FDBase Official Workspace Suite Sidecar Images (Tier 3 OCI)
#   - Builds static CGO_ENABLED=0 plugin binaries against formal extsdk v0.10.0
#     with embedded Tone UI v1.3 static assets (/apps/<slug>/*) and L2-02 app_schema
#   - Minimal scratch runtime with CA certificates, running strictly as UID 10002
# ==============================================================================

FROM --platform=$BUILDPLATFORM golang:1.26-bookworm AS builder-base
WORKDIR /src
ENV GOPROXY=https://proxy.golang.org,direct

COPY go.mod go.sum ./
RUN go mod download

COPY . .

# Generic parameterized builder
FROM builder-base AS builder
ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG VERSION=0.9.1
ARG PLUGIN_PKG=./workspace-calendar/cmd
ARG PLUGIN_BIN=workspace-calendar

RUN mkdir -p /out && \
    CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" \
      go build -trimpath -buildvcs=false \
      -ldflags="-s -w -X main.Version=${VERSION}" \
      -o "/out/${PLUGIN_BIN}" "${PLUGIN_PKG}" && \
    chmod 0755 "/out/${PLUGIN_BIN}" && \
    cp "/out/${PLUGIN_BIN}" /out/fdbase-plugin

FROM scratch AS runtime-plugin
LABEL org.opencontainers.image.source="https://github.com/fdbase/workspace-suite" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.description="FDBase official Workspace Suite sidecar plugin (UID 10002)"
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=builder /out/fdbase-plugin /usr/local/bin/fdbase-plugin
USER 10002:10002
ENTRYPOINT ["/usr/local/bin/fdbase-plugin"]

# ==============================================================================
# Dedicated multi-arch targets for each standalone Workspace Suite plugin
# ==============================================================================

FROM builder-base AS builder-workspace-calendar
ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG VERSION=0.9.1
RUN mkdir -p /out && \
    CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" \
      go build -trimpath -buildvcs=false \
      -ldflags="-s -w -X main.Version=${VERSION}" \
      -o /out/fdbase-plugin ./workspace-calendar/cmd && \
    chmod 0755 /out/fdbase-plugin

FROM scratch AS workspace-calendar
LABEL org.opencontainers.image.source="https://github.com/fdbase/workspace-suite" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.description="FDBase official workspace-calendar sidecar plugin (UID 10002)"
COPY --from=builder-workspace-calendar /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=builder-workspace-calendar /out/fdbase-plugin /usr/local/bin/fdbase-plugin
USER 10002:10002
ENTRYPOINT ["/usr/local/bin/fdbase-plugin"]

FROM builder-base AS builder-workspace-meetings
ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG VERSION=0.9.1
RUN mkdir -p /out && \
    CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" \
      go build -trimpath -buildvcs=false \
      -ldflags="-s -w -X main.Version=${VERSION}" \
      -o /out/fdbase-plugin ./workspace-meetings/cmd && \
    chmod 0755 /out/fdbase-plugin

FROM scratch AS workspace-meetings
LABEL org.opencontainers.image.source="https://github.com/fdbase/workspace-suite" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.description="FDBase official workspace-meetings sidecar plugin (UID 10002)"
COPY --from=builder-workspace-meetings /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=builder-workspace-meetings /out/fdbase-plugin /usr/local/bin/fdbase-plugin
USER 10002:10002
ENTRYPOINT ["/usr/local/bin/fdbase-plugin"]

FROM builder-base AS builder-workspace-projects
ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG VERSION=0.9.1
RUN mkdir -p /out && \
    CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" \
      go build -trimpath -buildvcs=false \
      -ldflags="-s -w -X main.Version=${VERSION}" \
      -o /out/fdbase-plugin ./workspace-projects/cmd && \
    chmod 0755 /out/fdbase-plugin

FROM scratch AS workspace-projects
LABEL org.opencontainers.image.source="https://github.com/fdbase/workspace-suite" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.description="FDBase official workspace-projects sidecar plugin (UID 10002)"
COPY --from=builder-workspace-projects /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=builder-workspace-projects /out/fdbase-plugin /usr/local/bin/fdbase-plugin
USER 10002:10002
ENTRYPOINT ["/usr/local/bin/fdbase-plugin"]

FROM builder-base AS builder-workspace-hub-chat
ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG VERSION=0.9.1
RUN mkdir -p /out && \
    CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" \
      go build -trimpath -buildvcs=false \
      -ldflags="-s -w -X main.Version=${VERSION}" \
      -o /out/fdbase-plugin ./workspace-hub-chat/cmd && \
    chmod 0755 /out/fdbase-plugin

FROM scratch AS workspace-hub-chat
LABEL org.opencontainers.image.source="https://github.com/fdbase/workspace-suite" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.description="FDBase official workspace-hub-chat sidecar plugin (UID 10002)"
COPY --from=builder-workspace-hub-chat /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=builder-workspace-hub-chat /out/fdbase-plugin /usr/local/bin/fdbase-plugin
USER 10002:10002
ENTRYPOINT ["/usr/local/bin/fdbase-plugin"]
