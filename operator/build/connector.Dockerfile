# Build the connector binary (cmd/connector). The build context is the module root, operator/.
# Both digests are the multi-platform index, not one platform's manifest, so the
# build's target platform still selects each base.
# Dependabot moves both lines (`.github/dependabot.yml`, the `/build` entry), rewriting
# tag and digest together.
# go.mod's go directive is 1.27.4 (the api module it requires is), so the builder is that release.
FROM mirror.gcr.io/library/golang:1.27.4-alpine3.24@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS builder
ARG TARGETOS
ARG TARGETARCH
# The end-to-end suite builds with GOTAGS=e2e, which adds its stub model issuer; a release leaves it empty.
ARG GOTAGS=

WORKDIR /workspace
COPY go.mod go.mod
COPY go.sum go.sum
RUN go mod download

# .dockerignore at the repository root filters the source.
COPY . .

RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -a -tags "${GOTAGS}" -o connector ./cmd/connector

FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
# The Makefile's docker target passes the commit checked out; nothing checks it against the tree.
ARG REVISION=unknown
LABEL org.opencontainers.image.title="garam-bot-operator-connector" \
      org.opencontainers.image.source="https://github.com/garamsh/garam-bot" \
      org.opencontainers.image.revision="${REVISION}"
WORKDIR /
COPY --from=builder /workspace/connector .
USER 65532:65532

ENTRYPOINT ["/connector"]
