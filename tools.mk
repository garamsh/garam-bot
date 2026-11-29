# The version of golangci-lint every lint path builds and runs: the root and api
# modules through the root Makefile, and the operator through operator/Makefile,
# which includes this file. Each builds the binary itself with `go install` under
# its own module's Go toolchain, so no one depends on the binary on their PATH.
#
# The PM moves this pin. Nothing schedules the review: it moves when a Go
# release or a lint failure requires it. `operator/.custom-gcl.yml` names the
# same version for the plugin build and is moved with it.
GOLANGCI_LINT_VERSION ?= v2.15.0
