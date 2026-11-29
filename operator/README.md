# garam-bot-operator

Runs bots in a Kubernetes cluster: a manager reconciles each `Bot` into a workload, and the connector, the model gateway and the tool proxy serve it.

## Contents
- Scope
- What it does
- Status
- Images
- Requirements
- Running the checks
- Running the operator
- Rules

## Scope

This project runs only on our own system. It is not a product customers install, and nothing in this file is install instructions for one. BYO operator is on hold ([ADR 0079](docs/architecture/adr/0079-run-only-on-our-own-system-and-keep-the-seams-that-allow-a-bring-your-own-operator.md)), and the seams it kept are removed ([ADR 0102](docs/architecture/adr/0102-remove-the-agent-kind-the-control-service-and-the-managers-garam-identity.md)). The connector chart is the exception: users install it (`docs/architecture/connector.md`).

## What it does

The repository builds four binaries:

| Binary | Code | What it does |
|---|---|---|
| Manager | `cmd/main.go`, `internal/controller/`, `internal/workload/` | Reconciles each `Bot` into a StatefulSet of one in the cluster |
| Connector | `cmd/connector/` | Holds the cluster's identity, syncs declarations with `garam`, and serves every Bot's workspace |
| Model gateway | `cmd/model-gateway/` | Serves the bots' model calls |
| Tool proxy | `cmd/tool-proxy/` | Serves the bots' tools |

`docs/architecture/connector.md` is the record of the manager and the connector. The manager holds no `garam` identity and calls no `garam` route; the connector is the only program that talks to `garam`.

It is not the agent. The in-house agent it was built for, of the `sherlock` type, was removed by root ADR 0040, and its `Agent` kind by [ADR 0102](docs/architecture/adr/0102-remove-the-agent-kind-the-control-service-and-the-managers-garam-identity.md).

## Status

The manager reconciles `Bot`, interface 1 (`bot.garam.sh`), whose Go types come from garam-bot's `api/declaration/v1alpha1`. This module defines no API kind of its own. `internal/controller/` reconciles a `Bot` into a StatefulSet it owns and records the outcome on the Bot's `Running` condition.

## Images

Each image is published to one repository, holding its release and development images told apart by tag ([ADR 0078](docs/architecture/adr/0078-publish-each-image-to-one-repository-and-tell-release-from-development-by-tag.md)):

| Image | Dockerfile | Repository |
|---|---|---|
| Manager | `Dockerfile` | `garam-bot/operator-manager` |
| Connector | `build/connector.Dockerfile` | `garam-bot/operator-connector` |
| Model gateway | `build/model-gateway.Dockerfile` | `garam-bot/operator-model-gateway` |
| Tool proxy | `build/tool-proxy.Dockerfile` | `garam-bot/operator-tool-proxy` |

A deployment references an image as `<repository>:<tag>@sha256:<digest>`. `docs/architecture/delivery.md` states the tag forms, how each image is published, and whether these repositories exist yet. This file claims no tag in them. `gh release list -R garamsh/garam-agent-operator` lists the releases.

## Requirements

- Go — the version in `go.mod`
- Docker, or another container tool set through `CONTAINER_TOOL`
- `kubectl` and access to a cluster, for the deploy targets
- Kind, for `make test-e2e`

The Makefile downloads controller-gen, kustomize, setup-envtest, and golangci-lint into `bin/` on first use; they are not installed system-wide.

## Running the checks

`make ci` runs the whole check set — module tidiness, the lint configuration, lint, format, test, build, the image build context, and the action pins. An untidy `go.mod` or `go.sum` fails it first, with the fix named: run `go mod tidy` and commit what it changes. It is what CI invokes, and what to run before pushing. `make help` lists every target.

End-to-end tests need Docker and a cluster and are not part of that set: `make test-e2e` creates a Kind cluster, runs the manager's suite against it, and tears it down.

CI runs neither on `dev`: a pull request into `dev` gets no automated check, and both run only on the promotion of `dev` to `main`. So run `make ci` and `make test-e2e` before pushing, and report what ran in the pull request — that report is what a reviewer reads. `docs/architecture/integration.md` states which checks run where.

## Running the operator

These commands are for a contributor working against a development cluster. Our own deployment is not made from them: the manager's values belong to the environment repository (`docs/architecture/configuration.md`, `docs/architecture/delivery.md`).

Against the cluster in the current kubecontext, with the manager on your machine:

```sh
go run ./cmd/main.go     # run the manager locally
```

`make run` runs the same program after the code generators, `fmt` and `vet`. Where the cluster serves `Bot`, the manager also needs `--bot-image`, `--release-namespace` and `--release-name`, and stops saying so without them.

The manager deployed into the cluster instead:

```sh
make docker-build docker-push IMG=<registry>/<repository>:<tag>
make deploy IMG=<registry>/<repository>:<tag>
```

`docker-push` runs `make verify-image-ref` first, which, outside a release run, refuses a reference under `garam-bot/operator-<image>` unless its tag is a 12-hex commit hash. `make build-installer IMG=<image>` writes a single applyable YAML to `dist/install.yaml`. `docs/architecture/delivery.md` states the procedure for publishing a development image.

`make build` builds `bin/manager`, `bin/connector`, `bin/model-gateway` and `bin/tool-proxy`.

## Rules

This directory is garam-bot's operator, a Go module of its own (`github.com/garamsh/garam-bot/operator`). Contributing to it means following the repository's conventions, not general practice.

- `../AGENTS.md` — the contribution contract, and who may change what
- `../docs/convention/README.md` — the index of every rule that governs code, tests, commits, and documents, `stack-kubebuilder.md` among them
- `docs/architecture/README.md` — how the operator is shaped now, and the decisions behind it
