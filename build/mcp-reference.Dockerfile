# The reference MCP server's image (api/agent/v1alpha1/mcpfake/cmd/mcp-reference): mcpfake's echo tool
# behind a bearer token, over HTTPS or plain HTTP, to try a tool proxy against. It is built from the api module of
# this commit. The build context is the repository root, admitted by .dockerignore, and
# `make build-images` is the entry point that builds it.

FROM golang:1.27@sha256:5f1b98fa02fe396ebce2a0227a0e08309e11792915b9dd2e1f71053d7e7e6666 AS build
WORKDIR /src

# Layer caching: resolve dependencies before copying source.
COPY api/go.mod api/go.sum ./
RUN go mod download

COPY api/ .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/mcp-reference ./agent/v1alpha1/mcpfake/cmd/mcp-reference

# Nothing but the binary: the token, and the certificate and key where it serves TLS, are mounted.
FROM scratch
ARG REVISION=unknown
LABEL org.opencontainers.image.title="garam-bot-mcp-reference" \
      org.opencontainers.image.source="https://github.com/garamsh/garam-bot" \
      org.opencontainers.image.revision="${REVISION}"

COPY --from=build /out/mcp-reference /mcp-reference

# Numeric, so the kubelet can check runAsNonRoot against it. `make build-images`
# checks the built image's Config.User for this.
USER 65532:65532
ENTRYPOINT ["/mcp-reference"]
