# The claude-code workspace image: the claude-code adapter of the agent interface (cmd/claude-adapter,
# api/agent/v1alpha1) beside the Claude Code CLI it runs. The adapter serves port 7700 and starts
# `claude -p` for each task. The build context is the repository root, admitted by .dockerignore,
# and `make build-images` is the entry point that builds it.

FROM golang:1.27@sha256:5f1b98fa02fe396ebce2a0227a0e08309e11792915b9dd2e1f71053d7e7e6666 AS build
WORKDIR /src

# Layer caching: resolve dependencies before copying source.
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/claude-adapter ./cmd/claude-adapter

FROM node:26-bookworm-slim@sha256:0042e17d232a87a2cd485be1da7900fca4d10a4ad11b29e9285da1d2e54798c9
ARG REVISION=unknown
LABEL org.opencontainers.image.title="garam-bot-claude-code" \
      org.opencontainers.image.source="https://github.com/garamsh/garam-bot" \
      org.opencontainers.image.revision="${REVISION}"

# The CLI as Anthropic publishes it, at one version and unmodified: its own authentication and
# its updater stay as they are, and the adapter turns the updater off for each run it starts. A
# new version is a change to this line, made on purpose.
RUN npm install --global --no-fund --no-audit @anthropic-ai/claude-code@2.1.329 \
 && npm cache clean --force

COPY --from=build /out/claude-adapter /usr/local/bin/claude-adapter

# The directory the Bot's process writes its token files under (interface 3, FILE-4: the file helper
# makes the directories below it). It is the image's, and /run is root's, so the user the adapter and
# the helper run as owns it.
RUN mkdir -p /run/garam-bot && chown 65532:65532 /run/garam-bot && chmod 0700 /run/garam-bot

# Numeric, so the kubelet can check runAsNonRoot against it. `make build-images` checks the built
# image's Config.User for this. The Claude Code CLI refuses to bypass permissions as root.
USER 65532:65532
EXPOSE 7700
ENTRYPOINT ["/usr/local/bin/claude-adapter"]
