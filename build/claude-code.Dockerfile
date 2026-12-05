# The claude-code workspace image: the claude-code adapter of the agent interface (cmd/claude-adapter,
# api/agent/v1alpha1) beside the Claude Code CLI it runs. The adapter serves port 7700 and starts
# `claude -p` for each task. It carries codehub's CLI `ch` for the `codehub` service the adapter
# presents (ADR 0054). The build context is the repository root, admitted by .dockerignore,
# and `make build-images` is the entry point that builds it.

FROM golang:1.27@sha256:5f1b98fa02fe396ebce2a0227a0e08309e11792915b9dd2e1f71053d7e7e6666 AS build
WORKDIR /src

# Layer caching: resolve dependencies before copying source.
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/claude-adapter ./cmd/claude-adapter

# codehub publishes no `ch` binary yet, so it is built from codehub's source at one release: the
# commit v0.1.0-dev.4 names, with the Rust release its rust-toolchain.toml names, on the Debian
# release the image runs, so its libraries are the image's. Once codehub publishes `ch`, this stage
# gives way to a copy of that artifact by digest (ADR 0054 decision 6).
# No bot moves CODEHUB_REF: it is moved by hand, to the commit of a newer codehub release. Dependabot
# moves the base's digest as it does the other bases here.
FROM rust:1.100.0-bookworm@sha256:75d26c23c24cc6ea1cdabf0714a6bff8fd7bf3248716043fd7ae86dac7f41b94 AS ch
ARG CODEHUB_REF=a8d89d5760783df8ad8f6adb8a09d3f3fdace897
ADD https://github.com/garamsh/codehub.git#${CODEHUB_REF} /src
WORKDIR /src
RUN cargo build --release --locked -p ch && cp target/release/ch /ch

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
COPY --from=ch /ch /usr/local/bin/ch
# `ch` verifies codehub and its object store against the system's roots, which the base lacks.
RUN apt-get update \
 && apt-get install --yes --no-install-recommends ca-certificates \
 && rm -rf /var/lib/apt/lists/*

# The directory the Bot's process writes its token files under (interface 3, FILE-4: the file helper
# makes the directories below it). It is the image's, and /run is root's, so the user the adapter and
# the helper run as owns it.
RUN mkdir -p /run/garam-bot && chown 65532:65532 /run/garam-bot && chmod 0700 /run/garam-bot

# Numeric, so the kubelet can check runAsNonRoot against it. `make build-images` checks the built
# image's Config.User for this. The Claude Code CLI refuses to bypass permissions as root.
USER 65532:65532
EXPOSE 7700
ENTRYPOINT ["/usr/local/bin/claude-adapter"]
