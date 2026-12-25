# Static gramcrew binary on an empty base image. See "Docker" in README.md.
# The MCP endpoint of `serve` listens on 127.0.0.1 inside the container on
# purpose; use `docker run -i ... mcp` to connect an AI app over stdio.
FROM --platform=$BUILDPLATFORM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=0.4.0-dev
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags "-s -w -X github.com/GramCrewHQ/telegram-mcp/core/config.Version=${VERSION}" \
      -o /out/gramcrew ./cmd/gramcrew
RUN mkdir -m 700 /out/data /out/keys

FROM gcr.io/distroless/static-debian12:nonroot
LABEL org.opencontainers.image.source="https://github.com/GramCrewHQ/telegram-mcp" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.description="Local-first safe multi-account Telegram MCP gateway with allowlist rules, read-receipt protection, draft-only defaults, and audit logs." \
      io.modelcontextprotocol.server.name="io.github.GramCrewHQ/telegram-mcp"
COPY --from=build /out/gramcrew /usr/local/bin/gramcrew
# Volumes take over the owner, so the unprivileged user can write to them.
COPY --from=build --chown=nonroot:nonroot /out/data /data
COPY --from=build --chown=nonroot:nonroot /out/keys /keys
ENV GRAMCREW_HOME=/data GRAMCREW_KEYRING_DIR=/keys
VOLUME ["/data", "/keys"]
ENTRYPOINT ["/usr/local/bin/gramcrew"]
CMD ["serve"]
