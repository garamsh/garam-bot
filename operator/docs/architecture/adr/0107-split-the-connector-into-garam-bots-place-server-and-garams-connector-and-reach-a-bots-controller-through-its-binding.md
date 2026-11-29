# ADR 0107: Split the connector into garam-bot's place server and garam's connector, and reach a Bot's controller through its binding

> Status: accepted
> Date: 2026-11-29

Append-only: once merged, the body below is not rewritten. A fact later found wrong is corrected in an appended note, not edited out; a revised decision is a new ADR that supersedes this one.

## Context

- **sauce set the repositories on 2026-11-29** (`garamsh/discussions` discussion 6, comment 19996871): garam-bot holds what runs bots without garam, garam holds garam's connectors as their own module, and "garam-bot must not know garam". garam-bot ADR 0051 records the boundary, the seams and the order of the move, all after goals 3 and 4 (garamsh/naru#378, garamsh/garam-bot#1256).
- **One program holds both halves.** `cmd/connector` serves interfaces 6 and 7 and the issuers of interfaces 5 and 8 (ADR 0097, ADR 0099, ADR 0100, ADR 0101), runs the Pod and naru Machine providers, and also registers with garam, long-polls interface 4, applies declarations, reports, and exchanges each Bot's garam token (ADR 0087 to ADR 0093). Its garam packages are `internal/clusteridentity`, `internal/machinetoken`, `internal/declaration` and `internal/bottoken`.
- **One chart installs everything.** `deploy/charts/garam-connector/` installs the CRDs, the manager, the connector, the model gateway and the tool proxy (ADR 0090 decision 1).
- **The manager knows garam.** `cmd/main.go` takes `--mailbox-url`, `--mailbox-origin`, `--garam-root-configmap`, `--garam-root-key` and the bot proxy flags. `internal/controller/bot_workload.go` mounts `garam-root.crt` and passes `--garam-root-file` to a Bot whose `managed-by` is `garam`, and `internal/toolsecret` has `ModeGaram`.

## Decision

1. **The connector splits in two, in garam-bot#1368.**
   - **The place server, garam-bot's,** is `cmd/place-server`, image `garam-bot/operator-place-server`. It is what `cmd/connector` serves today without garam: interfaces 7 and 9, the Pod and naru Machine providers, the workspace namespace and its sweep, and the issuers of interfaces 5 and 8. It holds ADR 0099's decisions but decision 3, which becomes: the place server knows no garam, so there is nothing to turn off.
   - **garam's connector** is the tree `garam-connector/`, a Go module of its own whose final path is `github.com/garamsh/garam/connector`, requiring `github.com/garamsh/garam-bot/api` alone. It holds `internal/clusteridentity`, `internal/machinetoken`, `internal/declaration` and `internal/bottoken`, copies of what of `internal/certificate` they use, and the garam half of `cmd/connector`. It holds ADR 0087 to ADR 0089, ADR 0093, ADR 0094 and ADR 0097 as they stand, but where they name this repository's chart. garam copies it and its chart to garam's `connector/` (garam#2133, garam ADR-0196), and garam-bot#1369 removes it here.
   - **The place server serves interface 7 on a listener of its own,** with its own certificate and Service, since interface 6 is no longer served beside it. This supersedes ADR 0099 decision 1.

2. **Two charts.** `deploy/charts/garam-bot/` installs the CRDs, the manager, the place server, the model gateway and the tool proxy, runs a `cluster` Bot with no controller, and is published as `garam-bot/charts/garam-bot`. `garam-connector/deploy/charts/garam-connector/` depends on it at a pinned version and adds garam's connector and the `garam` controller binding. This supersedes ADR 0087 decision 1's one chart and ADR 0090 decisions 1 and 2, and ADR 0093 decision 4 reads the `garam-connector` chart for the connector chart.

3. **The manager reaches a Bot's controller through its binding, in garam-bot#1367.** It takes `--controller-bindings-file`, rendered from the `garam-bot` chart's `controllers` value, in place of `--mailbox-url`, `--mailbox-origin`, `--garam-root-configmap`, `--garam-root-key` and the bot proxy flags. A Bot whose `managed-by` names a binding the place holds is given that binding as `--controller-binding-file`, its trust and its credentials. `credentialDir` and `garamRootName` take controller-neutral names, `ModeGaram` becomes the `controller` mode, and the reasons `WaitingForGaramRoot` and `WaitingForConnectorTrust` become `WaitingForControllerTrust`. ADR 0089 decision 1's owner `garam` reads as the owner of any binding's name, through interface 1's release in garam-bot#1366.

4. **Interface 4 leaves this module's documents.** `connector.md` §What garam owes and the interface 4 rows of ADR 0092 are garam's from garam#2133; ADR 0092 decision 1's location reads garam's `lib/cluster-connection/`.

5. **Until garam's first connector release,** `operator-release.yml` publishes `garam-bot/operator-connector` built from the `garam-connector/` tree, so no release goes without a connector. garam-bot#1369 stops it.

## Consequences

- The `garam-bot` chart runs bots at a cluster with no garam, and a third party's connector installs beside it as garam's does.
- The connector's suites move with it, and the place server keeps interfaces 7 and 9's.
- An install upgrades from the `garam-connector` chart of this repository to garam's by chart, and the place server's listener is a new Service the Bots' Pods are pointed at.
- For a while two trees hold garam's connector, this one from #1368 and garam's from garam#2133, until #1369.

## Signs the decision was wrong

- The place server and garam's connector keep changing together, so the split cuts one component in two.
- The `garam-connector/` tree cannot be built without a package of `internal/`, so the copy into garam does not build unchanged.
- No install runs the `garam-bot` chart without garam's.
