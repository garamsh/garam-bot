.PHONY: packages test-packages test-package-arch local-images lint format format-fix test test-privileged test-podworkspace test-containerworkspace test-claude-code build build-images toolchain-image proto proto-breaking generate ci hooks conformance-workspace conformance-bot-token conformance-workspace-access conformance-workspace-access-reference conformance-workspace-access-production conformance-hosting conformance-hosting-reference conformance-hosting-production conformance-model-gateway conformance-model-gateway-place conformance-model-gateway-model conformance-model-gateway-apart conformance-daemon conformance-daemon-reference conformance-daemon-production conformance-naru-live

# The toolchain floor every go command below runs under: `go install tool@version`
# and `go run tool@version` take the toolchain from the tool's own `go.mod` rather
# than from this module, so a tool whose directive the machine's base toolchain
# already satisfies is built by that base toolchain, and a binary built below this
# module's `go` directive refuses to load its packages at package-load time
# (stack-go.md §Verification commands). `+auto` makes the value a minimum rather
# than a pin, so a tool needing more still gets more. The version is read out of
# go.mod, which owns it, rather than written here a second time (#705): a `go`
# line this cannot parse yields `go+auto`, which every go command refuses by
# name, so a reshaped go.mod stops the run instead of dropping the floor to
# whatever is installed.
go_directive := $(shell sed -n 's/^go \([0-9][0-9.]*\)$$/\1/p' go.mod)
export GOTOOLCHAIN := go$(go_directive)+auto

# The revision the images are labelled and tagged with. CI passes the commit it
# built; the default is what a contributor's checkout is sitting on, and empty
# where there is no checkout to read. `build-images` reports that case itself,
# so git's message is dropped rather than repeated once per expansion.
REVISION ?= $(shell git rev-parse HEAD 2>/dev/null)

# Where `test-privileged` builds the test binary. Not under the repository:
# the file is written and run by root, and the worktree keeps no root-owned
# artifacts.
PRIVILEGED_TEST_BIN ?= /tmp/garam-bot-privileged.test
PRIVILEGED_BINARY_TEST_BIN ?= /tmp/garam-bot-privileged-binary.test
PRIVILEGED_GARAM_BOT_BIN ?= /tmp/garam-bot-privileged

# golangci-lint's cache is keyed on file content, not path, and replays a result
# with the paths of the checkout that recorded it. A cache shared between
# checkouts therefore reports findings at files that may no longer exist, and a
# `//nolint` it cannot read there does not suppress them (#1000). Inside the
# tree, the cache is only ever this checkout's and goes when the checkout does.
# Assigned rather than defaulted, so an inherited shared value cannot return.
export GOLANGCI_LINT_CACHE = $(CURDIR)/.cache/golangci-lint

# The build and test entry points, and the vet run inside lint, each run
# `go list ./...` first, print the number of packages it lists beside the
# selector, and fail where that number is zero (stack-go.md §Verification commands). `go list` exits 0 when it
# lists nothing, so the recipe compares the number itself, and a module go list
# cannot read fails here with its own error rather than as an empty tree. The
# number counts what `./...` selected, not what the command after it built,
# tested or vetted, and the message says so. `$$selected` is set for the rest of
# the recipe line that expands this.
go_packages = packages=$$(go list ./...) || exit $$?; \
	selected=$$(printf '%s' "$$packages" | awk 'END{print NR}'); \
	test "$$selected" -gt 0 || { echo "$@: ./... selected no packages under $$PWD; the run covered nothing"; exit 1; }; \
	echo "$@: ./... selected $$selected packages under $$PWD"

# The Go modules the build, test and vet entry points run in, each from its own
# directory: the shipped system at the root, and the published interfaces under
# api/ (ADR 0032). `./...` in one module never selects the other's packages, so
# each recipe runs once per module and `go_packages` counts each run.
go_modules = . api

# The API server and etcd binaries the interface conformance suites run against
# (api/declaration/v1alpha1/conformance), fetched once into the checkout's
# cache. setup-envtest is pinned by its module version under the checksum
# database, and the Kubernetes release by its exact number; both move with the
# Kubernetes libraries api/go.mod requires, by whoever moves those.
SETUP_ENVTEST = sigs.k8s.io/controller-runtime/tools/setup-envtest@v0.24.1
ENVTEST_K8S_VERSION = 1.36.2
envtest_assets = go run $(SETUP_ENVTEST) use $(ENVTEST_K8S_VERSION) --bin-dir $(CURDIR)/.cache/envtest -p path

# golangci-lint is built from source at the version tools.mk pins, into a
# directory named for that version, so a changed pin builds anew and no one's
# PATH decides what lint ran. `go install` takes its toolchain from the tool's
# own go.mod, and the GOTOOLCHAIN above makes this module's directive the floor.
include tools.mk
GOLANGCI_LINT_DIR = $(CURDIR)/.cache/golangci-lint-bin/$(GOLANGCI_LINT_VERSION)
GOLANGCI_LINT = $(GOLANGCI_LINT_DIR)/golangci-lint

$(GOLANGCI_LINT):
	GOBIN="$(GOLANGCI_LINT_DIR)" go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

lint: $(GOLANGCI_LINT)
	@for module in $(go_modules); do \
		(cd $$module && $(go_packages); echo "go vet ./... under $$PWD"; go vet ./...) || exit $$?; \
	done
	@for module in $(go_modules); do \
		(cd $$module && echo "golangci-lint $(GOLANGCI_LINT_VERSION) run ./... under $$PWD" && $(GOLANGCI_LINT) run ./...) || exit $$?; \
	done

# The Go files a commit could carry: tracked, plus untracked files git does not
# ignore, leaving out what .gitignore, .git/info/exclude and the global
# excludes remove. `gofmt -l .` walks the filesystem instead, ignored paths
# included, so a checkout holding an ignored tree such as .local/ failed where
# CI and a clean worktree pass, and `gofmt -w .` rewrote that tree (#879).
# Untracked files stay in, so a new file not yet added fails here and not first
# in CI. A tracked file deleted from the tree is dropped, since gofmt cannot open
# it. NUL-separated, so no name is split or quoted on the way to gofmt; -z
# changes only the separator, so the output names the selection without it.
go_selection = --cached --others --exclude-standard -- '*.go'
go_files = git ls-files -z $(go_selection) | xargs -0 -r sh -c 'for f; do test ! -e "$$f" || printf "%s\0" "$$f"; done' sh

# The guard keeps a checkout git cannot read from reporting as one with no Go
# files.
git_guard = git rev-parse --is-inside-work-tree >/dev/null || { echo "$@: git cannot read $(CURDIR), and the Go files $@ reads are the ones git selects"; exit 1; }

# A file list holding no Go files prints nothing and exits zero, exactly like a
# clean run (#653). The count is what tells the two apart, and a count of zero
# is a failure. It counts the names go_files hands gofmt, so the number
# reported is the number gofmt read, and the output names how they were selected.
format:
	@$(git_guard); \
	checked=$$($(go_files) | tr -cd '\0' | wc -c | tr -d ' '); \
	test "$$checked" -gt 0 || { echo "format: no Go files in $(CURDIR), selected by: git ls-files $(go_selection); the check covered nothing"; exit 1; }; \
	unformatted=$$($(go_files) | xargs -0 -r gofmt -l); \
	test -z "$$unformatted" || { echo "$$unformatted"; echo "format: $$checked Go files checked, selected by: git ls-files $(go_selection); the files above are not formatted, run 'make format-fix'"; exit 1; }; \
	echo "format: $$checked Go files checked, selected by: git ls-files $(go_selection); all formatted"

format-fix:
	@$(git_guard); \
	$(go_files) | xargs -0 -r gofmt -w

test:
	@assets=$$($(envtest_assets)) || exit $$?; \
	for module in $(go_modules); do \
		(cd $$module && $(go_packages); echo "go test ./... under $$PWD"; KUBEBUILDER_ASSETS=$$assets go test ./...) || exit $$?; \
	done

# The capability list the tests below run under is read out of the deployment
# rather than repeated here (#620): it has one owner, `cap_add` in
# $(DEPLOYED_COMPOSE), and a second copy in this file or in the workflow would
# be the shape #591 and #589 record — a claim in one file about a value another
# file owns.
#
# `caps` reads one key's flow sequence and lowercases the names. It matches one
# line per occurrence, so `$(words …)` counts them: two services share that file
# and only the workspace drops capabilities, so a key found twice means the
# wrong service's list could be read. The guards are in the recipe, not here, so
# no other target pays for them.
DEPLOYED_COMPOSE = deploy/local/docker-compose.yml
COMMA := ,
caps = $(shell sed -n "s/^[[:space:]]*$(1):[[:space:]]*\[\(.*\)\][[:space:]]*$$/\1/p" $(DEPLOYED_COMPOSE) | tr -d " \"'" | tr 'A-Z' 'a-z')
DEPLOYED_CAP_ADD = $(call caps,cap_add)
DEPLOYED_CAP_DROP = $(call caps,cap_drop)
DEPLOYED_CAP_SET = -all,+$(subst $(COMMA),$(COMMA)+,$(DEPLOYED_CAP_ADD))

# The shell and shipped-binary privileged families assert the drop to the
# exec UID and the fresh network namespace, neither of which a process
# without privilege can reach (ADR 0008, ADR 0010). It is not one of the
# checks `make ci` runs, because `make ci` must run for a contributor who is
# not root; CI invokes this name in a job that is.
#
# The binary is built rather than run through `go test` because the child
# execs it: an untrusted child runs the platform binary as its resource-limit
# shim, and `go test` puts that binary in a private directory the child's own
# account cannot enter. GARAM_BOT_PRIVILEGED_TESTS then makes every guard in the
# family report an absent privilege instead of skipping past it, so a run
# that cannot reach the boundary says so.
#
# setpriv narrows the run to the deployment's capability set before a single
# case executes. A check that holds more privilege than the deployment cannot
# fail the way the deployment fails, which is how #612 was true in production
# and green in CI at once (#620). The narrowing only ever drops, so whatever
# the runner granted, what the tests see is the deployment's set — and
# GARAM_BOT_DEPLOYED_CAPS names it, so a run that skipped this line is a failure
# rather than a quieter pass.
#
# The workspace binary is built as build/workspace.Dockerfile builds it. That
# context holds no .git and stamps no VCS state; -buildvcs=false matches it
# here, where root's git refuses a checkout another account owns.
test-privileged:
	@test "$(words $(DEPLOYED_CAP_ADD)) $(words $(DEPLOYED_CAP_DROP))" = "1 1" || { echo "$(DEPLOYED_COMPOSE): want one cap_add and one cap_drop in the flow-sequence form, read $(words $(DEPLOYED_CAP_ADD)) and $(words $(DEPLOYED_CAP_DROP))"; exit 1; }
	@test "$(DEPLOYED_CAP_DROP)" = all || { echo "$(DEPLOYED_COMPOSE): cap_drop is [$(DEPLOYED_CAP_DROP)], not [ALL]: the capability set is only a whitelist while everything else is dropped"; exit 1; }
	@test "$$(id -u)" = 0 || { echo "test-privileged needs root: the drop to the exec UID is what it exercises (ADR 0008)"; exit 1; }
	go test -c -o $(PRIVILEGED_TEST_BIN) ./internal/workspace/shell/
	go test -c -o $(PRIVILEGED_BINARY_TEST_BIN) ./tests/
	CGO_ENABLED=0 go build -buildvcs=false -trimpath -ldflags="-s -w" -o $(PRIVILEGED_GARAM_BOT_BIN) ./cmd/garam-bot/
	@chmod 0755 $(PRIVILEGED_TEST_BIN) $(PRIVILEGED_BINARY_TEST_BIN) $(PRIVILEGED_GARAM_BOT_BIN)
	GARAM_BOT_PRIVILEGED_TESTS=1 GARAM_BOT_DEPLOYED_CAPS=$(DEPLOYED_CAP_ADD) \
		setpriv --bounding-set=$(DEPLOYED_CAP_SET) $(PRIVILEGED_TEST_BIN) -test.v
	GARAM_BOT_PRIVILEGED_TESTS=1 GARAM_BOT_DEPLOYED_CAPS=$(DEPLOYED_CAP_ADD) \
		GARAM_BOT_TEST_BINARY=$(PRIVILEGED_GARAM_BOT_BIN) \
		setpriv --bounding-set=$(DEPLOYED_CAP_SET) $(PRIVILEGED_BINARY_TEST_BIN) \
		-test.v -test.run='^TestEndToEnd_PrivilegedWorkspaceExec$$'

# The Pod workspace provider's conformance run (api/workspace/v1alpha1/conformance)
# against a kind cluster, as the namespaced ServiceAccount of
# pkg/podworkspace/testdata/rbac.yaml, so a right the provider uses and that
# Role omits fails the run. The kubelet pulls an image by digest, so the two
# images are pushed to a registry beside the cluster and referenced by the digest
# the push reports; the conformance image is built for this run only and no
# release carries it (build/conformance.Dockerfile). The cluster has its own
# kubeconfig under dist/, so nothing here writes the contributor's. Egress is
# true because kindnet enforces NetworkPolicy; the cluster has no snapshot
# controller, so the suite skips the snapshot cases as Capabilities says.
PODWORKSPACE_CLUSTER ?= garam-bot-podworkspace
PODWORKSPACE_REGISTRY ?= garam-bot-podworkspace-registry
PODWORKSPACE_REGISTRY_PORT ?= 5001
PODWORKSPACE_NAMESPACE = garam-bot-workspaces
PODWORKSPACE_ADMIN_KUBECONFIG = $(CURDIR)/dist/kubeconfig-$(PODWORKSPACE_CLUSTER)
PODWORKSPACE_KUBECONFIG = $(CURDIR)/dist/kubeconfig-$(PODWORKSPACE_CLUSTER)-provider
KIND = go run sigs.k8s.io/kind@v0.33.0

test-podworkspace:
	@mkdir -p dist
	@docker inspect $(PODWORKSPACE_REGISTRY) >/dev/null 2>&1 || docker run -d --restart=always -p 127.0.0.1:$(PODWORKSPACE_REGISTRY_PORT):5000 --name $(PODWORKSPACE_REGISTRY) registry:2
	@$(KIND) get clusters | grep -qx $(PODWORKSPACE_CLUSTER) || $(KIND) create cluster --name $(PODWORKSPACE_CLUSTER) --kubeconfig $(PODWORKSPACE_ADMIN_KUBECONFIG)
	@$(KIND) export kubeconfig --name $(PODWORKSPACE_CLUSTER) --kubeconfig $(PODWORKSPACE_ADMIN_KUBECONFIG)
	@docker network connect kind $(PODWORKSPACE_REGISTRY) 2>/dev/null || true
	@for node in $$($(KIND) get nodes --name $(PODWORKSPACE_CLUSTER)); do \
		docker exec $$node mkdir -p /etc/containerd/certs.d/localhost:$(PODWORKSPACE_REGISTRY_PORT) && \
		printf 'server = "http://%s:5000"\n' $(PODWORKSPACE_REGISTRY) | docker exec -i $$node tee /etc/containerd/certs.d/localhost:$(PODWORKSPACE_REGISTRY_PORT)/hosts.toml >/dev/null || exit $$?; \
	done
	$(BUILD_ENV) docker build -f build/conformance.Dockerfile -t localhost:$(PODWORKSPACE_REGISTRY_PORT)/conformance:test .
	$(BUILD_ENV) docker build -f $(WORKSPACEFILE_DOCKERFILE) -t localhost:$(PODWORKSPACE_REGISTRY_PORT)/workspacefile:test .
	@docker push -q localhost:$(PODWORKSPACE_REGISTRY_PORT)/conformance:test >/dev/null && docker push -q localhost:$(PODWORKSPACE_REGISTRY_PORT)/workspacefile:test >/dev/null
	KUBECONFIG=$(PODWORKSPACE_ADMIN_KUBECONFIG) kubectl apply -f pkg/podworkspace/testdata/rbac.yaml
	@server=$$(KUBECONFIG=$(PODWORKSPACE_ADMIN_KUBECONFIG) kubectl config view --minify -o jsonpath='{.clusters[0].cluster.server}') && \
	token=$$(KUBECONFIG=$(PODWORKSPACE_ADMIN_KUBECONFIG) kubectl -n $(PODWORKSPACE_NAMESPACE) create token pod-workspace-provider --duration=1h) && \
	printf 'apiVersion: v1\nkind: Config\nclusters:\n- name: kind\n  cluster: {server: "%s", insecure-skip-tls-verify: true}\nusers:\n- name: provider\n  user: {token: "%s"}\ncontexts:\n- name: provider\n  context: {cluster: kind, user: provider, namespace: $(PODWORKSPACE_NAMESPACE)}\ncurrent-context: provider\n' "$$server" "$$token" > $(PODWORKSPACE_KUBECONFIG) && chmod 0600 $(PODWORKSPACE_KUBECONFIG)
	@conformance=$$(docker inspect --format '{{index .RepoDigests 0}}' localhost:$(PODWORKSPACE_REGISTRY_PORT)/conformance:test) && \
	helper=$$(docker inspect --format '{{index .RepoDigests 0}}' localhost:$(PODWORKSPACE_REGISTRY_PORT)/workspacefile:test) && \
	echo "conformance image $$conformance, helper image $$helper" && \
	POD_WORKSPACE_KUBECONFIG=$(PODWORKSPACE_KUBECONFIG) POD_WORKSPACE_NAMESPACE=$(PODWORKSPACE_NAMESPACE) \
		POD_WORKSPACE_CONFORMANCE_IMAGE=$$conformance POD_WORKSPACE_HELPER_IMAGE=$$helper POD_WORKSPACE_EGRESS=true \
		go test -tags conformance -count=1 -timeout 30m -v ./pkg/podworkspace/ -run TestConformance

# The container workspace provider's conformance run (api/workspace/v1alpha1/conformance)
# against the host's own engine, Docker or Podman: CONTAINER_CLI builds and
# pushes the two images to a registry on loopback, whose digests the engine
# resolves from its own store, and CONTAINER_WORKSPACE_HOST names the engine's
# socket where the environment's is not the one (podman's, for instance). The
# conformance image is built for this run only and no release carries it
# (build/conformance.Dockerfile). Egress and snapshots are false, so the suite
# skips their cases as Capabilities says. It is not part of `make ci`: it builds
# two images and takes minutes.
CONTAINER_CLI ?= docker
CONTAINERWORKSPACE_REGISTRY ?= garam-bot-containerworkspace-registry
CONTAINERWORKSPACE_REGISTRY_PORT ?= 5002

test-containerworkspace:
	@$(CONTAINER_CLI) inspect $(CONTAINERWORKSPACE_REGISTRY) >/dev/null 2>&1 || $(CONTAINER_CLI) run -d --restart=always -p 127.0.0.1:$(CONTAINERWORKSPACE_REGISTRY_PORT):5000 --name $(CONTAINERWORKSPACE_REGISTRY) docker.io/library/registry:2
	$(BUILD_ENV) $(CONTAINER_CLI) build -f build/conformance.Dockerfile -t localhost:$(CONTAINERWORKSPACE_REGISTRY_PORT)/conformance:test .
	$(BUILD_ENV) $(CONTAINER_CLI) build -f $(WORKSPACEFILE_DOCKERFILE) -t localhost:$(CONTAINERWORKSPACE_REGISTRY_PORT)/workspacefile:test .
	@$(CONTAINER_CLI) push -q localhost:$(CONTAINERWORKSPACE_REGISTRY_PORT)/conformance:test >/dev/null && $(CONTAINER_CLI) push -q localhost:$(CONTAINERWORKSPACE_REGISTRY_PORT)/workspacefile:test >/dev/null
	@conformance=$$($(CONTAINER_CLI) inspect --format '{{index .RepoDigests 0}}' localhost:$(CONTAINERWORKSPACE_REGISTRY_PORT)/conformance:test) && \
	helper=$$($(CONTAINER_CLI) inspect --format '{{index .RepoDigests 0}}' localhost:$(CONTAINERWORKSPACE_REGISTRY_PORT)/workspacefile:test) && \
	root=$$($(CONTAINER_CLI) inspect --format '{{index .RepoDigests 0}}' docker.io/library/registry:2) && \
	echo "conformance image $$conformance, helper image $$helper, root image $$root" && \
	CONTAINER_WORKSPACE_CONFORMANCE_IMAGE=$$conformance CONTAINER_WORKSPACE_HELPER_IMAGE=$$helper CONTAINER_WORKSPACE_ROOT_IMAGE=$$root \
		go test -tags conformance -count=1 -timeout 30m -v ./pkg/containerworkspace/

# The claude-code adapter's conformance run (api/agent/v1alpha1/conformance)
# against the built claude-code image, with the real Claude Code CLI in it. The
# model gateway and the one MCP server are stand-ins of
# internal/claudeadapter/claudetest, served by the test on the host and reached
# from the container as host.docker.internal, so the run needs docker and no
# API key, and it sends nothing off the machine. It also runs what the suite
# marks pending for MODEL-1 and TOOL-1. It is not part of `make ci`: it builds
# an image, pulls the Claude Code package, and takes minutes.
CLAUDE_CODE_IMAGE ?= garam-bot-claude-code:test

test-claude-code:
	$(BUILD_ENV) docker build -f $(CLAUDE_CODE_DOCKERFILE) -t $(CLAUDE_CODE_IMAGE) .
	@image=$$(docker image inspect --format '{{.Id}}' $(CLAUDE_CODE_IMAGE)) && \
	echo "claude-code image $$image" && \
	CLAUDE_ADAPTER_IMAGE=$$image go test -tags conformance -count=1 -timeout 30m -v ./internal/claudeadapter/ -run TestImage

# `go build ./...` prints nothing on success and reports an empty match as a
# stderr warning rather than an error, so a module holding no packages exits
# zero exactly like a run that compiled every one (#715, #653). The count
# `go_packages` prints is what tells the two apart.
build:
	@for module in $(go_modules); do \
		(cd $$module && $(go_packages); echo "go build ./... under $$PWD"; go build ./...) || exit $$?; \
	done

# Builds the workspace image (ADR 0010, ADR 0040) and the runtime image that
# runs one Bot (ADR 0033), with the other images; nothing is pushed and no
# registry is named here. Each build context is the repository root because
# each build stage copies the module; what each context holds is $(dockerignores).
#
# The tag is $(REVISION), the same value the revision label carries, so an
# image cannot be tagged one commit and labelled another. It is not `:latest`,
# which the immutable repositories these images require (deployment.md §Images
# and tags) take once and never again — leaving the tag to be invented at a
# push command line, which is where a wrong one enters (#692).
#
# The guard fails closed: an empty REVISION builds `garam-bot-workspace:`, and docker
# reports the reference it was handed rather than the metadata that is missing.
#
# The second guard is the tree the label claims. `REVISION` is the checked-out
# commit and marks nothing, so a dirty tree is labelled and tagged with a
# commit whose tree was not what was built, and an immutable repository takes
# that first push rather than refusing it (ADR 0020, #695).
#
# What the tree is measured over is what docker reads: the build contexts — the
# source the images are built from — together with the Dockerfiles it is handed
# and the ignore files that decide what each context holds. An edit to a
# document, a test, or this file does not fail the build. This file is the
# exception on purpose: it invokes docker rather than being read by it, and a
# guard that refused the build of its own repair is the override-in-a-shell-
# profile shape #695 names.
#
# A context is an allow-list, `*` and then re-includes, so the paths it admits
# are the paths its ignore file re-includes: read out of the file that owns
# that list rather than restated here (#591). A file of any other shape reads
# as no paths at all, and the recipe fails on that rather than checking a
# pathspec that is not the context.
#
# There is one ignore file, because the images share one context.
DOCKERIGNORE = .dockerignore
dockerignores = $(DOCKERIGNORE)
ignore_patterns = $(shell sed -e '/^[[:space:]]*\#/d' -e '/^[[:space:]]*$$/d' $(1) 2>/dev/null)
context_paths_of = $(if $(filter *,$(firstword $(call ignore_patterns,$(1)))),$(patsubst !%,%,$(filter !%,$(call ignore_patterns,$(1)))))
context_paths = $(sort $(foreach file,$(dockerignores),$(call context_paths_of,$(file))))
shapeless_ignores = $(strip $(foreach file,$(dockerignores),$(if $(call context_paths_of,$(file)),,$(file))))

# The inputs docker reads that no context holds. A Dockerfile is handed to
# `-f` rather than copied, and an ignore file decides what the context is, so
# an edit to either changes the image while leaving the context clean (#698).
# The Dockerfile names are the values the recipe passes to `-f`, so the guard
# and the build read one owner rather than two copies (#591), and a name the
# tree does not hold fails `docker build -f` immediately — which is why these
# are not in $(missing_paths) beside the context's paths, where a pathspec
# matching nothing would report clean instead.
#
# $(dockerignores) are checked for a second reason: the guard derives its own
# scope from those files, so leaving one out would let an uncommitted edit
# redefine what a context is for a build the guard then reports clean.
WORKSPACE_DOCKERFILE = build/workspace.Dockerfile
RUNTIME_DOCKERFILE = build/runtime.Dockerfile
WORKSPACEFILE_DOCKERFILE = build/workspacefile.Dockerfile
CLAUDE_CODE_DOCKERFILE = build/claude-code.Dockerfile
MCP_REFERENCE_DOCKERFILE = build/mcp-reference.Dockerfile
build_inputs = $(WORKSPACE_DOCKERFILE) $(RUNTIME_DOCKERFILE) $(WORKSPACEFILE_DOCKERFILE) $(CLAUDE_CODE_DOCKERFILE) $(MCP_REFERENCE_DOCKERFILE) $(dockerignores)
checked_paths = $(context_paths) $(build_inputs)

# Read paths that are not in the tree. They are handed to git as pathspecs,
# and one git cannot answer for — a leading `/`, a name that moved — matches
# nothing and reports a clean tree, so the recipe refuses them rather than
# checking less than it says it checked.
missing_paths = $(filter-out $(wildcard $(context_paths)),$(context_paths))

# The check runs on the default revision only. An explicit one is a claim its
# author made about what they are building, and CI makes it every run
# (.github/workflows/ci.yml); the default is a claim nobody made. Everything
# the check reads hangs off this, so a caller who passed a commit needs no git
# metadata and no readable ignore file to build.
revision_is_default = $(filter file,$(origin REVISION))

# The checked paths that differ from what REVISION names, status column cut
# off so the message names paths. Untracked files are among them: the context
# admits a path whether git tracks it or not. An empty REVISION is a checkout
# git could not read at all, which the guard below reports, so nothing asks it
# a second question here.
dirty_inputs = $(if $(and $(REVISION),$(revision_is_default),$(context_paths)),$(shell git status --porcelain -- $(checked_paths) | cut -c4-))

# BUILDX_NO_DEFAULT_ATTESTATIONS turns off the provenance and SBOM attestations
# buildx attaches by default. An attestation is carried as a manifest of its own
# beside the image's and referenced from an index, so attaching one makes the
# build export an index — and a consumer pinning the digest then pins that index
# rather than the image (ADR 0020, deployment.md §Images and tags). Whether the
# default applies at all depends on the host: a daemon on the classic image store
# cannot hold an index and drops them, one on the containerd store keeps them, so
# the same command produces different objects on two contributors' machines. It
# is set as an environment variable rather than as `--provenance=false
# --sbom=false` because a builder that does not know it ignores it, where the
# flags would fail the build.
BUILD_ENV = BUILDX_NO_DEFAULT_ATTESTATIONS=1

# The images that run as a non-root user, each checked after the build for a
# numeric Config.User: the kubelet checks `runAsNonRoot` against the image's
# user and refuses a name it cannot resolve. The workspace image runs as root
# in the privileged shape and is not one of them.
non_root_images = garam-bot-runtime garam-bot-workspacefile garam-bot-claude-code garam-bot-mcp-reference

build-images:
	@test -n "$(REVISION)" || { echo "build-images: REVISION is empty, and it is both the tag and the label; the default reads 'git rev-parse HEAD', which a checkout with no git metadata does not answer - pass one: make build-images REVISION=<commit>"; exit 1; }
	@test -z "$(revision_is_default)" || test -z "$(shapeless_ignores)" || { echo "[$(shapeless_ignores)]: want '*' and then one '!<path>' per admitted path: the tree is checked over the paths these files re-include, which are the build contexts only while everything is excluded first"; exit 1; }
	@test -z "$(revision_is_default)" || test -z "$(missing_paths)" || { echo "[$(dockerignores)]: re-include [$(missing_paths)], which $(CURDIR) does not hold: every admitted path is read as a git pathspec and one that matches nothing reports a clean tree"; exit 1; }
	@test -z "$(dirty_inputs)" || { echo "build-images: what docker reads differs from $(REVISION), which every image built here is labelled and tagged with, at [$(dirty_inputs)]. Commit those paths, or name what you are building: make build-images REVISION=<commit>"; exit 1; }
	@echo "build-images: $(if $(revision_is_default),what docker reads [$(checked_paths)] matches $(REVISION),REVISION=$(REVISION) was passed in and what docker reads is not checked against it)"
	$(BUILD_ENV) docker build -f $(WORKSPACE_DOCKERFILE) --build-arg REVISION="$(REVISION)" -t garam-bot-workspace:$(REVISION) .
	$(BUILD_ENV) docker build -f $(RUNTIME_DOCKERFILE) --build-arg REVISION="$(REVISION)" -t garam-bot-runtime:$(REVISION) .
	$(BUILD_ENV) docker build -f $(WORKSPACEFILE_DOCKERFILE) --build-arg REVISION="$(REVISION)" -t garam-bot-workspacefile:$(REVISION) .
	$(BUILD_ENV) docker build -f $(CLAUDE_CODE_DOCKERFILE) --build-arg REVISION="$(REVISION)" -t garam-bot-claude-code:$(REVISION) .
	$(BUILD_ENV) docker build -f $(MCP_REFERENCE_DOCKERFILE) --build-arg REVISION="$(REVISION)" -t garam-bot-mcp-reference:$(REVISION) .
	@for image in $(non_root_images); do user=$$(docker image inspect --format '{{.Config.User}}' $$image:$(REVISION)) && printf '%s' "$$user" | grep -Eq '^[0-9]+(:[0-9]+)?$$' || { echo "$$image:$(REVISION): Config.User is [$$user], want a numeric uid or uid:gid, which the kubelet can check runAsNonRoot against"; exit 1; }; done

# The toolchain image the privileged CI job runs in, read out of the
# Dockerfile that owns the pin rather than restated in the workflow (#633).
# It is read out of $(WORKSPACE_DOCKERFILE) rather than a second literal
# naming that file (#705), because the family that job runs is the
# workspace's boundary (#620) and the toolchain it is checked under should
# be the toolchain that image is built with.
#
# One owner means one thing to move: Dependabot's docker ecosystem covers
# /build, so the digest bump it proposes carries the workflow with it and
# there is no second copy left behind (#589, #575).
#
# `=` rather than `:=` so no other target pays for the sed, and the guard
# sits in the recipe for the same reason. It fails closed: an empty read
# would otherwise hand the job an image field that resolves to something
# else, and a doubled one would hand it two names.
TOOLCHAIN_DOCKERFILE = $(WORKSPACE_DOCKERFILE)
toolchain_image = $(shell sed -n 's/^FROM \([^ ]*\) AS build$$/\1/p' $(TOOLCHAIN_DOCKERFILE))

toolchain-image:
	@test "$(words $(toolchain_image))" = 1 || { echo "$(TOOLCHAIN_DOCKERFILE): want exactly one 'FROM <image> AS build' line, read [$(toolchain_image)]"; exit 1; }
	@echo "$(toolchain_image)"

# Interface 6's server suite against its reference server
# (api/bot-token/v1alpha1/conformance.md), which serves from a directory of
# its own and is stopped when the suite ends. The count is read off the suite's
# verbose output, so a run that reached no test says so rather than passing.
BOT_TOKEN_REFERENCE = $(CURDIR)/.cache/bot-token-reference

conformance-bot-token:
	cd api && go build -o "$(BOT_TOKEN_REFERENCE)" ./bot-token/v1alpha1/reference/cmd/bot-token-reference
	@dir=$$(mktemp -d); status=0; \
	"$(BOT_TOKEN_REFERENCE)" --dir "$$dir" serve >"$$dir/ready" 2>"$$dir/server.log" & pid=$$!; \
	trap 'kill $$pid 2>/dev/null; rm -r -- "$${dir:?}"' EXIT; \
	for _ in $$(seq 100); do [ -s "$$dir/ready" ] && break; sleep 0.1; done; \
	[ -s "$$dir/ready" ] || { cat "$$dir/server.log" >&2; exit 1; }; \
	cd api || exit 1; \
	CONFORMANCE_BASE_URL="$$(cat "$$dir/url")" CONFORMANCE_TRUST_FILE="$$dir/ca.pem" \
	CONFORMANCE_FIXTURE="$(BOT_TOKEN_REFERENCE) --dir $$dir" \
		go test -tags=conformance ./bot-token/v1alpha1/conformance/server/ -v -count=1 >"$$dir/log" 2>&1 || status=$$?; \
	cat "$$dir/log"; \
	passed=$$(grep -c '^    --- PASS' "$$dir/log"); \
	echo "conformance-bot-token: conformance.md's server suite against the reference server:" \
		"$$passed passed, $$(grep -c '^    --- FAIL' "$$dir/log") failed"; \
	test "$$passed" -gt 0 || exit 1; \
	exit $$status

# Interface 7's server suite (api/workspace-access/v1alpha1/conformance.md),
# served and counted as interface 6's is above. It runs once against the
# reference server and once against garam-bot's daemon, which cmd/garam-bot's
# test binary serves as `access-fixture` over the daemon's own service and
# workspace server. The daemon's run leaves out the check that a Bot made
# again under its name no longer has its old workspace, and the case of a gone
# Bot's workspace: the daemon deletes no gone Bot's workspaces yet
# (garam-bot#1439).
WORKSPACE_ACCESS_REFERENCE = $(CURDIR)/.cache/workspace-access-reference
WORKSPACE_ACCESS_FIXTURE = $(CURDIR)/.cache/workspace-access-fixture
workspace_access_build_reference = cd api && go build -o "$(WORKSPACE_ACCESS_REFERENCE)" ./workspace-access/v1alpha1/reference/cmd/workspace-access-reference
workspace_access_build_production = go test -c -o "$(WORKSPACE_ACCESS_FIXTURE)" ./cmd/garam-bot
workspace_access_command_reference = $(WORKSPACE_ACCESS_REFERENCE)
workspace_access_command_production = $(WORKSPACE_ACCESS_FIXTURE) access-fixture
workspace_access_skip_production = -skip 'TestServer/BOT-1/a_bot_made_again_under_its_name/the_old_bot|TestServer/WS-1/a_workspace_whose_bot_is_gone'
workspace_access_served_reference = the reference server
workspace_access_served_production = garam-bot's daemon

conformance-workspace-access: conformance-workspace-access-reference conformance-workspace-access-production

conformance-workspace-access-reference conformance-workspace-access-production: conformance-workspace-access-%:
	$(workspace_access_build_$*)
	@dir=$$(mktemp -d); status=0; \
	$(workspace_access_command_$*) --dir "$$dir" serve >"$$dir/ready" 2>"$$dir/server.log" & pid=$$!; \
	trap 'kill $$pid 2>/dev/null; rm -r -- "$${dir:?}"' EXIT; \
	for _ in $$(seq 100); do [ -s "$$dir/ready" ] && break; sleep 0.1; done; \
	[ -s "$$dir/ready" ] || { cat "$$dir/server.log" >&2; exit 1; }; \
	cd api || exit 1; \
	CONFORMANCE_BASE_URL="$$(cat "$$dir/url")" CONFORMANCE_TRUST_FILE="$$dir/ca.pem" \
	CONFORMANCE_FIXTURE="$(workspace_access_command_$*) --dir $$dir" \
		go test -tags=conformance ./workspace-access/v1alpha1/conformance/server/ $(workspace_access_skip_$*) -v -count=1 >"$$dir/log" 2>&1 || status=$$?; \
	cat "$$dir/log"; \
	passed=$$(grep -c '^    --- PASS' "$$dir/log"); \
	echo "conformance-workspace-access: conformance.md's server suite against $(workspace_access_served_$*):" \
		"$$passed passed, $$(grep -c '^    --- FAIL' "$$dir/log") failed"; \
	test "$$passed" -gt 0 || exit 1; \
	exit $$status

# Interface 9's server suite (api/hosting/v1alpha1/conformance.md), served and
# counted as interface 6's is above. It runs once against the reference server
# and once against garam-bot's daemon, which cmd/garam-bot's test binary serves
# as `hosting-fixture` over the daemon's own service and hosting server.
HOSTING_REFERENCE = $(CURDIR)/.cache/hosting-reference
HOSTING_FIXTURE = $(CURDIR)/.cache/hosting-fixture
hosting_build_reference = cd api && go build -o "$(HOSTING_REFERENCE)" ./hosting/v1alpha1/reference/cmd/hosting-reference
hosting_build_production = go test -c -o "$(HOSTING_FIXTURE)" ./cmd/garam-bot
hosting_command_reference = $(HOSTING_REFERENCE)
hosting_command_production = $(HOSTING_FIXTURE) hosting-fixture
hosting_served_reference = the reference server
hosting_served_production = garam-bot's daemon

conformance-hosting: conformance-hosting-reference conformance-hosting-production

conformance-hosting-reference conformance-hosting-production: conformance-hosting-%:
	$(hosting_build_$*)
	@dir=$$(mktemp -d); status=0; \
	$(hosting_command_$*) --dir "$$dir" serve >"$$dir/ready" 2>"$$dir/server.log" & pid=$$!; \
	trap 'kill $$pid 2>/dev/null; rm -r -- "$${dir:?}"' EXIT; \
	for _ in $$(seq 100); do [ -s "$$dir/ready" ] && break; sleep 0.1; done; \
	[ -s "$$dir/ready" ] || { cat "$$dir/server.log" >&2; exit 1; }; \
	cd api || exit 1; \
	CONFORMANCE_BASE_URL="$$(cat "$$dir/url")" CONFORMANCE_TRUST_FILE="$$dir/ca.pem" \
	CONFORMANCE_FIXTURE="$(hosting_command_$*) --dir $$dir" \
		go test -tags=conformance ./hosting/v1alpha1/conformance/server/ -v -count=1 >"$$dir/log" 2>&1 || status=$$?; \
	cat "$$dir/log"; \
	passed=$$(grep -c '^    --- PASS' "$$dir/log"); \
	echo "conformance-hosting: conformance.md's server suite against $(hosting_served_$*):" \
		"$$passed passed, $$(grep -c '^    --- FAIL' "$$dir/log") failed"; \
	test "$$passed" -gt 0 || exit 1; \
	exit $$status

# Interface 5's server suite against gatewayfake, its reference gateway
# (api/model-gateway/v1alpha1/conformance.md), served and counted as
# interface 7's is above. It runs once per profile (PRO-1, PRO-2): the place
# profile with the gateway's base URL below a path of its own, and the model
# profile at the root (T-2). A third run is the place profile again, with the
# issue surface served apart, on a base URL of its own (T-2).
MODEL_GATEWAY_REFERENCE = $(CURDIR)/.cache/model-gateway-reference
model_gateway_base_place = /gateway
model_gateway_base_model =
model_gateway_base_apart = /gateway
model_gateway_profile_place = place
model_gateway_profile_model = model
model_gateway_profile_apart = place
model_gateway_serve_apart = --issue-apart

conformance-model-gateway: conformance-model-gateway-place conformance-model-gateway-model conformance-model-gateway-apart

conformance-model-gateway-place conformance-model-gateway-model conformance-model-gateway-apart: conformance-model-gateway-%:
	cd api && go build -o "$(MODEL_GATEWAY_REFERENCE)" ./model-gateway/v1alpha1/gatewayfake/cmd/model-gateway-reference
	@dir=$$(mktemp -d); status=0; \
	"$(MODEL_GATEWAY_REFERENCE)" --dir "$$dir" serve --base-path "$(model_gateway_base_$*)" $(model_gateway_serve_$*) >"$$dir/ready" 2>"$$dir/server.log" & pid=$$!; \
	trap 'kill $$pid 2>/dev/null; rm -r -- "$${dir:?}"' EXIT; \
	for _ in $$(seq 100); do [ -s "$$dir/ready" ] && break; sleep 0.1; done; \
	[ -s "$$dir/ready" ] || { cat "$$dir/server.log" >&2; exit 1; }; \
	cd api || exit 1; \
	CONFORMANCE_PROFILE=$(model_gateway_profile_$*) CONFORMANCE_BASE_URL="$$(cat "$$dir/url")" CONFORMANCE_TRUST_FILE="$$dir/ca.pem" \
	CONFORMANCE_ISSUE_BASE_URL="$$(cat "$$dir/issue-url" 2>/dev/null)" CONFORMANCE_FIXTURE="$(MODEL_GATEWAY_REFERENCE) --dir $$dir" \
		go test -tags=conformance ./model-gateway/v1alpha1/conformance/server/ -v -count=1 >"$$dir/log" 2>&1 || status=$$?; \
	cat "$$dir/log"; \
	passed=$$(grep -c '^    --- PASS' "$$dir/log"); \
	echo "conformance-model-gateway: conformance.md's server suite against gatewayfake, run $*, profile $(model_gateway_profile_$*), base path '$(model_gateway_base_$*)':" \
		"$$passed passed, $$(grep -c '^    --- FAIL' "$$dir/log") failed, $$(grep -c '^    --- SKIP' "$$dir/log") skipped"; \
	test "$$passed" -gt 0 || exit 1; \
	exit $$status

# Interface 12's server suite (api/daemon/v1alpha1/conformance.md), served
# and counted as interface 6's is above, once against its reference daemon and
# once against garam-bot's own daemon (internal/daemon). The daemon serves Unix
# sockets under its directory, and the suite reaches the fixture subcommands
# through the same directory. garam-bot's run is through its test binary, whose
# daemon-fixture verb serves the daemon's place and hands every other fixture
# subcommand to the reference's (cmd/garam-bot/daemon_fixture_test.go).
DAEMON_REFERENCE = $(CURDIR)/.cache/daemon-reference
DAEMON_FIXTURE = $(CURDIR)/.cache/daemon-fixture
daemon_build_reference = cd api && go build -o "$(DAEMON_REFERENCE)" ./daemon/v1alpha1/reference/cmd/daemon-reference
daemon_build_production = go test -c -o "$(DAEMON_FIXTURE)" ./cmd/garam-bot
daemon_command_reference = $(DAEMON_REFERENCE)
daemon_command_production = $(DAEMON_FIXTURE) daemon-fixture
# The reference daemon names the person running the suite as the place's login (T-5), as the
# package's daemon names an admitted person; the production daemon serves no login to name.
daemon_serve_reference = serve --login-uid=$$(id -u)
daemon_serve_production = serve
daemon_served_reference = the reference daemon
daemon_served_production = garam-bot's daemon

conformance-daemon: conformance-daemon-reference conformance-daemon-production

conformance-daemon-reference conformance-daemon-production: conformance-daemon-%:
	$(daemon_build_$*)
	@dir=$$(mktemp -d); status=0; \
	$(daemon_command_$*) --dir "$$dir" $(daemon_serve_$*) >"$$dir/ready" 2>"$$dir/server.log" & pid=$$!; \
	trap 'kill $$pid 2>/dev/null; rm -r -- "$${dir:?}"' EXIT; \
	for _ in $$(seq 100); do [ -s "$$dir/ready" ] && break; sleep 0.1; done; \
	[ -s "$$dir/ready" ] || { cat "$$dir/server.log" >&2; exit 1; }; \
	cd api || exit 1; \
	CONFORMANCE_SOCKET="$$dir/run/api.sock" CONFORMANCE_FIXTURE="$(daemon_command_$*) --dir $$dir" \
		go test -tags=conformance ./daemon/v1alpha1/conformance/server/ -v -count=1 >"$$dir/log" 2>&1 || status=$$?; \
	cat "$$dir/log"; \
	passed=$$(grep -c '^    --- PASS' "$$dir/log"); \
	echo "conformance-daemon: conformance.md's server suite against $(daemon_served_$*):" \
		"$$passed passed, $$(grep -c '^    --- FAIL' "$$dir/log") failed"; \
	test "$$passed" -gt 0 || exit 1; \
	exit $$status

ci: lint format generate proto-breaking test build conformance-bot-token conformance-workspace-access conformance-hosting conformance-model-gateway conformance-daemon

proto:
	buf lint
	buf generate
# Scoped to the generated stubs, so unrelated uncommitted work does not fail the
# target, and read from status rather than diff, so a stub that appeared counts as
# one that moved. A stub named here is not committed; committing it clears this.
	@test -z "$$(git status --porcelain -- '*.pb.go')" || { git status --porcelain -- '*.pb.go'; exit 1; }

# `buf breaking` over the .proto files under api/, the published interfaces, against the newest released api/ tag, or
# against PROTO_BASE where it is set. A shallow checkout holds no tag, so the
# api/ tags are fetched then, and no tag at all fails. The base is unpacked
# rather than read through buf's git input, which a linked worktree's .git file
# is not. Each side is built to an image in its own tree, since `--path` takes no
# path of the other. A base that holds none leaves nothing to compare, and says so.
# buf is pinned at the version ci.yml's buf-action installs.
BUF = github.com/bufbuild/buf/cmd/buf@v1.72.0
PROTO_BASE ?=
newest_api_tag = git tag --list 'api/v*' --sort=-v:refname | head -n 1

proto-breaking:
	@base="$(PROTO_BASE)"; \
	if [ -z "$$base" ]; then base=$$($(newest_api_tag)); fi; \
	if [ -z "$$base" ]; then \
		git fetch --quiet --depth=1 origin 'refs/tags/api/v*:refs/tags/api/v*' || exit $$?; \
		base=$$($(newest_api_tag)); \
	fi; \
	test -n "$$base" || { echo "$@: no api/v* tag to compare against"; exit 1; }; \
	files=$$(git ls-tree -r --name-only "$$base" -- api) || exit $$?; \
	protos=$$(printf '%s\n' "$$files" | grep -c '\.proto$$'); \
	if [ "$$protos" -eq 0 ]; then echo "$@: $$base holds no .proto file under api/; nothing is compared"; exit 0; fi; \
	dir=$$(mktemp -d) || exit $$?; trap 'rm -r -- "$${dir:?}"' EXIT; \
	git archive -o "$$dir/base.tar" "$$base" && mkdir "$$dir/base" && tar -xf "$$dir/base.tar" -C "$$dir/base" || exit $$?; \
	echo "$@: comparing against the $$protos .proto files under api/ at $$base"; \
	go run $(BUF) build --path api -o "$$dir/head.binpb" && \
	(cd "$$dir/base" && go run $(BUF) build --path api -o "$$dir/base.binpb") && \
	go run $(BUF) breaking "$$dir/head.binpb" --against "$$dir/base.binpb"

# Interface 3's suite over the wire against the provider at ENDPOINT
# (api/workspace/v1alpha1/conformance.md). `make test` runs it against the
# reference provider; this is for any other. The image and resources come from
# the WORKSPACE_PROVIDER_* environment conformance.md names.
conformance-workspace:
	@test -n "$(ENDPOINT)" || { echo "$@: set ENDPOINT=unix://<absolute path>.sock"; exit 1; }
	cd api && WORKSPACE_PROVIDER_ENDPOINT="$(ENDPOINT)" go test ./workspace/v1alpha1/workspacewire -run '^TestConformance$$' -v -count=1

# The naru Machine provider against a real naru fleet: its lifecycle check and
# interface 3's suite, from the NARU_LIVE_* environment that
# pkg/naruworkspace/README.md names. Without it the run skips and says so. It is
# not one of `make ci`'s checks, since it needs a fleet.
conformance-naru-live:
	@dir=$$(mktemp -d) || exit $$?; trap 'rm -r -- "$${dir:?}"' EXIT; \
	{ go test ./pkg/naruworkspace/ -run '^TestLive$$' -v -count=1 -timeout 90m 2>&1; echo $$? >"$$dir/status"; } | tee "$$dir/log"; \
	echo "$@: the cases of go test -run '^TestLive$$' ./pkg/naruworkspace/:" \
		"$$(grep -c '^ *--- PASS' "$$dir/log") passed, $$(grep -c '^ *--- FAIL' "$$dir/log") failed," \
		"$$(grep -c '^ *--- SKIP' "$$dir/log") skipped"; \
	exit $$(cat "$$dir/status")

# Regenerates the interface packages' deep-copy methods and
# CustomResourceDefinitions from their Go types, then fails where that moved a
# generated file, scoped and read from status as proto is. It is a stage of
# `make ci`, so a marker edited without regenerating fails the run rather than
# leaving the definitions behind the Go types. controller-gen is
# pinned by its module version under the checksum database, and moves with the
# Kubernetes libraries api/go.mod requires.
CONTROLLER_GEN = sigs.k8s.io/controller-tools/cmd/controller-gen@v0.21.0
generated = api/declaration/v1alpha1/zz_generated.deepcopy.go api/declaration/v1alpha1/crds

generate:
	cd api && go run $(CONTROLLER_GEN) object paths=./... crd:crdVersions=v1 output:crd:dir=./declaration/v1alpha1/crds
	@test -z "$$(git status --porcelain -- $(generated))" || { git status --porcelain -- $(generated); exit 1; }

hooks:
	@lefthook install

# The .deb, .rpm and Arch package of `garam-bot daemon` (packaging/nfpm.yaml),
# built into dist/packages/ and uploaded nowhere
# (docs/operations/daemon-linux.md). The version counts the commits behind HEAD,
# so a later build upgrades an earlier one. The PM moves the nfpm pin and the
# three test images' digests; nothing proposes their bumps.
PACKAGE_VERSION ?= 0.0.0+$(shell git rev-list --count HEAD).$(shell git rev-parse --short=12 HEAD)
PACKAGE_DIR = dist/packages
NFPM = go run github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.49.0

packages:
	rm -rf $(PACKAGE_DIR)
	mkdir -p $(PACKAGE_DIR)
	CGO_ENABLED=0 GOOS=linux go build -buildvcs=false -trimpath -ldflags="-s -w -X main.version=$(PACKAGE_VERSION)" -o $(PACKAGE_DIR)/garam-bot ./cmd/garam-bot
	@arch=$$(go env GOARCH) && for format in deb rpm archlinux; do \
		VERSION='$(PACKAGE_VERSION)' ARCH=$$arch $(NFPM) package --config packaging/nfpm.yaml --packager $$format --target $(PACKAGE_DIR)/ || exit $$?; \
	done
	@ls -l $(PACKAGE_DIR)/*.deb $(PACKAGE_DIR)/*.rpm $(PACKAGE_DIR)/*.pkg.tar.zst

# Installs the .deb and .rpm in a container booted with systemd and runs
# packaging/test/install.sh there. The container is privileged, which systemd
# needs, and is removed afterwards. It is not part of `make ci`: it pulls two
# images and their packages.
DEBIAN_TEST_IMAGE = debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
FEDORA_TEST_IMAGE = fedora:44@sha256:15da97ed9aa94dd3d92c3925eb89520f6c80e07ea7ee24cba848d1f8b6912b3e
DEBIAN_TEST_SETUP = apt-get update -q && apt-get install -y -q --no-install-recommends systemd curl dbus pkexec polkitd && exec /lib/systemd/systemd
FEDORA_TEST_SETUP = dnf install -y -q systemd curl util-linux polkit && exec /usr/lib/systemd/systemd

# install_test <image> <setup> <package suffix>
install_test = set -e; \
	package=$$(cd $(PACKAGE_DIR) && ls *.$(3)); \
	container=$$(docker run -d --privileged --cgroupns=private --tmpfs /run --tmpfs /run/lock -e container=docker \
		-v '$(CURDIR)/$(PACKAGE_DIR):/packages:ro' -v '$(CURDIR)/packaging/test:/test:ro' $(1) sh -c '$(2)'); \
	trap 'docker rm -f -v $$container >/dev/null' EXIT; \
	for _ in $$(seq 180); do \
		state=$$(docker exec $$container systemctl is-system-running 2>/dev/null || true); \
		case $$state in running|degraded) break ;; esac; \
		test "$$(docker inspect --format '{{.State.Running}}' $$container)" = true || { docker logs $$container; exit 1; }; \
		sleep 2; \
	done; \
	docker exec $$container /test/install.sh "/packages/$$package"

test-packages: packages
	@$(call install_test,$(DEBIAN_TEST_IMAGE),$(DEBIAN_TEST_SETUP),deb)
	@$(call install_test,$(FEDORA_TEST_IMAGE),$(FEDORA_TEST_SETUP),rpm)

# Installs the Arch package in an unprivileged container that runs no systemd and
# runs packaging/test/install-arch.sh there. A privileged Arch container, or
# systemd inside one, crashed this host (sauce, 2026-12-08), and neither is
# needed to install with pacman and read the files, the account systemd-sysusers
# makes and the unit. It is not part of `make ci` either.
ARCH_TEST_IMAGE = archlinux:base@sha256:7ce4d7b3fadf988721f261c0905557907eaa30f6edc3ada279b0515cdfe567bc

test-package-arch: packages
	@package=$$(cd $(PACKAGE_DIR) && ls *.pkg.tar.zst); \
	docker run --rm \
		-v '$(CURDIR)/$(PACKAGE_DIR):/packages:ro' -v '$(CURDIR)/packaging/test:/test:ro' \
		$(ARCH_TEST_IMAGE) /test/install-arch.sh "/packages/$$package"

# Builds the images on this machine's engine (build-images) and prints the line
# of /etc/garam-bot/daemon.env that names them. Both are named by digest, as
# interface 3 requires, which an image that was never pushed has only on
# Docker's containerd image store.
local-images: build-images
	@digest() { ref=$$(docker image inspect --format '{{join .RepoDigests "\n"}}' $$1:$(REVISION) | head -n 1); \
		test -n "$$ref" || { echo "local-images: $$1:$(REVISION) has no digest; Docker needs its containerd image store (docs/operations/daemon-linux.md)" >&2; return 1; }; \
		echo "$$ref"; }; \
	helper=$$(digest garam-bot-workspacefile) && harness=$$(digest garam-bot-claude-code) && \
	echo "Put this line in /etc/garam-bot/daemon.env:" && \
	echo "DAEMON_WORKSPACE_FLAGS=\"--container-host=unix:///run/docker.sock --workspace-helper-image=$$helper --workspace-image=claude-code=$$harness\""
