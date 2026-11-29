# ADR 0051: garam-bot runs bots without garam, and garam's integration lives in garam behind versioned seams

> Status: accepted
> Date: 2026-11-29

A record states one current decision and is kept current: update the body when the decision evolves; delete the record when the decision stops carrying meaning. A number is never reused or changed: a record keeps its number and file name, and a deleted record's number stays unused and is listed in the index as removed (`README.md` §Rules 3). History lives in git, not in the log.

## Context

sauce set the repositories on 2026-11-29 (`garamsh/discussions` discussion 6, comment 19996871):

- garam-bot holds everything that runs bots without garam: the runtime, the operator, the PC daemon's engine, `api/` and the CLI;
- garam holds the server, the console, the desktop app, and garam's connectors for a cluster and a PC, "released separately, as their own module with their own tags";
- "garam-bot must not know garam": the mailbox source, the `garam` tool mode, GRNs and the token exchange go to the integration side, reached through seams;
- there is no separate garam-bot-operator repository;
- the move happens after goal 3 (garamsh/naru#378) and goal 4 (garamsh/garam-bot#1256).

Comment 19993730 sets the bar: each product usable on its own, customisable and embeddable, with versioned interfaces in the manner of CRI, CNI and CSI, conformance suites, and a second implementation.

What exists, at garam-bot `45d42afc86bd3dbb3a358c6f18ef2ec0d05302f7` and garam `033c36d59e6bc63bcc52ba5598b0ec6bbbb44088`:

- **The cluster connector is one program of both.** `operator/cmd/connector` imports garam's parts (`operator/internal/clusteridentity`, `machinetoken`, `declaration`, `bottoken`) beside garam-bot's (`workspaceaccess`, `replicaserving`, `toolcatalog`, `pkg/podworkspace`, `pkg/naruworkspace`). It ships as `garam-bot/operator-connector` in the `garam-connector` chart (`operator/deploy/charts/garam-connector/`), which also installs the CRDs, the manager, the model gateway and the tool proxy. No workflow publishes the chart.
- **Interface 4, cluster-connection, is garam's protocol held in garam-bot.** Its spec is `api/cluster-connection/v1alpha1/`. garam vendors its `openapi.yaml` at `platform/api/cluster-connection/v1alpha1/`, pinned by `CLUSTER_CONNECTION_PIN` in `platform/Makefile` (garam ADR-0186). garam is its only server.
- **The runtime knows garam's mailbox.** `internal/bot/mailbox.go` long-polls `pollBotMailbox` at garam's machine listener (garam ADR-0194). `message_signature.go` verifies garam's message signature (garam ADR-0101), and `garam_identity.go` holds the GRN and garam's root. `cmd/garam-bot/main.go` takes `--mailbox-url`, `--mailbox-origin`, `--garam-root-file` and `--bot-grn`. `internal/bot/inbox.go` is the source with no garam, behind the same `MessageSource` (operator ADR 0104).
- **The manager knows garam.** `operator/cmd/main.go` takes `--mailbox-url`, `--mailbox-origin`, `--garam-root-configmap`, `--garam-root-key` and the bot proxy flags. `operator/internal/controller/bot_workload.go` mounts `garam-root.crt` and passes `--garam-root-file` to a Bot marked garam's, and `operator/internal/toolsecret` has `ModeGaram`, `garam`.
- **Interface 1 names garam normatively.** `managed-by: garam`, the `garam.sh/declaration-id`, `-generation` and `-grn` annotations (OWN-1 to OWN-4), the `garam` tool mode (TOOL-1), and `MarkGaramOwned`, `OwnerGaram` and `GaramDeclaration` in its Go types.
- **Interfaces 5 to 10 assume garam is the controller.** Interface 6's token is "the bot's garam token"; interfaces 7 and 8 serve a garam-declared Bot's credential; ADR 0046 decisions 4 and 8 state "a control plane other than garam serves interface 4"; ADR 0047 decision 1 gives a host "garam's mailbox origin and root" and decision 5 an assignment carrying a GRN; ADR 0049 decision 3 sends a message's result to garam.
- **The PC daemon is not built** (goal 5). ADR 0039 has it register with garam, long-poll, exchange tokens and report, and its local API is garam-bot#1234.
- **garam-bot#1207** is open. Its exchange of a bot's token by RFC 8693 is built in `operator/internal/bottoken/exchange.go`.
- **Release.** aurora's `infrastructure/aws/main.tf` `image_publishers` gives garam's publisher `garam/*` repositories on `v*` tags and garam-bot's push role the ten `garam-bot/*` repositories, `operator-connector` among them, on `v*` and `operator/v*` tags. garam's `release.yml` runs on `v*`.

## Decision

1. **The boundary rule.** garam-bot's code, specifications and documents name no garam URL, GRN, token, contract, API or ADR as a requirement. garam may appear in a non-normative note, an example, or a record of this move. A garam-bot test never needs garam. What garam-bot needs from a controller it states as an interface of its own, versioned and with a suite.

2. **The seams.** A Bot's controller reaches it through these alone:
   - **Interface 1**, the declaration, which any controller writes through the kube API at a cluster and through the daemon's local API at a PC (garam-bot#1234);
   - **The controller binding**, place configuration that names, for one controller, its interface 6 URL, its interface 11 URL, the trust its endpoints chain to, the JWKS its messages are signed with, and its tool broker. A cluster takes them in the `garam-bot` chart's `controllers` value; a PC in the daemon's configuration or by registration through the local API. `managed-by: <name>` selects a binding. A label grants nothing: the token server resolves the Bot from what its controller applied (interface 6 BOT-1, `unknown_bot`), and a Bot naming no binding the place holds runs on its inbox with no controller token, as a `cluster` Bot does now;
   - **Interface 6**, the bot token, read as "the controller's token for the Bot", served by the binding's controller;
   - **Interface 11, the message source**, new: a long poll by cursor with acknowledgement and redelivery, each message optionally a JWS verified against the binding's JWKS, a result call that carries what ADR 0049 decision 3 sends, and the interface 6 token with DPoP as the credential. The inbox stays the local source, behind the same `MessageSource`;
   - **Interface 1's `Available` status and conditions**, which a controller reads to report.

   It is built in garam-bot#1365 (interface 11), #1366 (the releases) and #1367 (the runtime and the manager).

3. **The seams' releases, compatible within v1alpha1.**
   - **Interface 1.** `managed-by` takes `cluster` or a binding's name; `garam` is a binding's name. The annotations `bot.garam.sh/source` and `bot.garam.sh/source-generation` name the controller's own record, and the three `garam.sh/declaration-*` annotations are deprecated and read as them until v1alpha2. The `garam` tool mode becomes `controller`, with `garam` kept as its deprecated alias. `MarkGaramOwned`, `OwnerGaram` and `GaramDeclaration` are deprecated beside neutral names. The reasons `WaitingForGaramRoot` and `WaitingForConnectorTrust` become `WaitingForControllerTrust`.
   - **Interfaces 5, 7, 8, 9 and 10.** Each "garam-declared" and "garam token" reads "a Bot of a controller binding" and "its controller's token". A wire value does not change.
   - **The fixed names stay**: the group `bot.garam.sh`, the audiences `garam-workspace`, `garam-connector`, `garam-model-gateway`, `garam-tool-proxy` and `garam-hosting`, and `/run/garam-bot/`. They name the garam-bot product family, not the garam service, and renaming one changes a wire value of every interface that carries it, which is a new version of each and a break of every running place, for no reader the old name misleads.

4. **Where each specification lives.**
   - **Interfaces 1 to 3 and 5 to 11 stay in garam-bot's `api/`.** A third party implements them without garam.
   - **Interface 4 moves to garam**, to `lib/cluster-connection/`, a library module holding its specification, schema, suites and reference server (garam ADR-0196). It is garam's protocol between garam and garam's own connector, and no garam-bot program speaks it after the split. garam-bot drops `api/cluster-connection/` in an `api/vX.Y.Z` release, and its slot in `interfaces.md` reads "moved to garam". Interface numbers are never reused.

5. **How garam-bot ships without garam.** It publishes the runtime images, the operator's manager, place server, model gateway and tool proxy images, the CLI and the daemon, the `api` module, and the `garam-bot` chart as `garam-bot/charts/garam-bot`. That chart installs the CRDs, the manager, the place server, the model gateway and the tool proxy, and runs a `cluster` Bot with no controller binding. The place server is `operator/cmd/place-server`: interfaces 7 and 9, the workspace providers, the workspace namespace and the issuers of interfaces 5 and 8, which the connector serves today (garam-bot#1368).

6. **What a third-party connector is.** A program that writes interface 1 objects with `managed-by: <its name>` and the source annotations, through the kube API or the daemon's local API; serves interface 6 to its Bots; serves interface 11, or leaves its Bots on the inbox; reads their `Available` status; and is named in a controller binding of the place. garam's connector is one: `connector/cmd/cluster` installs as the `garam-connector` chart on top of the pinned `garam-bot` chart, and `connector/cmd/host` is a service beside the daemon at a PC and a naru host, using the local API (garam#2134). The PC app hands it the registration token; the daemon serves interfaces 7 and 9, and garam's connector serves interfaces 6 and 11 on the host.

7. **garam's connector module** is `connector/` in garam, `github.com/garamsh/garam/connector`, tagged `connector/vX.Y.Z` and released by its own `connector-release.yml`, which publishes `garam/connector` and `garam/charts/garam-connector`. It pins `github.com/garamsh/garam-bot/api` at a released tag and no other garam-bot module, and its chart pins the `garam-bot` chart and images by version and digest. garam ADR-0196 records it.

8. **CI and conformance across the repositories.**
   - **garam-bot** runs every suite of its interfaces against its reference servers, an end-to-end run of the `garam-bot` chart on kind with no garam, and one with a binding named `example` served by interfaces 6 and 11's reference servers.
   - **garam** runs interface 6's server suite against its connector and interface 11's against the platform, both imported from the pinned `api` module, and an end-to-end run of the `garam-connector` chart on kind with the pinned `garam-bot` chart and the platform's local stack.
   - **The pins move by pull request**, Dependabot's or a person's, so a garam-bot release reaches garam only when garam's suites pass against it.

9. **The move is a copy, not a history-preserving merge.** garam squash-merges every pull request but a promotion (garam `docs/convention/git.md`), so carrying garam-bot's history in would need an exception to its convention for a history garam-bot keeps anyway: garam-bot is not archived. One pull request in garam copies the tree, and its squash commit names the garam-bot commit it copied by its full SHA. The split inside garam-bot first (decision 5) lets that copy build unchanged.

10. **The order.** Every step comes after goals 3 and 4 (garamsh/naru#378, garamsh/garam-bot#1256):

    | Step | Issue | What |
    |---|---|---|
    | 1 | garam-bot#1365, #1366 | interface 11; the seams' releases |
    | 2 | garam-bot#1367 | the runtime and the manager onto the bindings |
    | 3 | garam-bot#1368 | the split: the place server and the self-contained `operator/garam-connector/` tree, with operator ADR 0107 |
    | 4 | garam#2132 | garam serves interface 11 and each message's result |
    | 5 | garam#2133 | the import of the connector and interface 4, with its release and CI |
    | 6 | §For Ian | aurora's repositories, roles and the connector's install |
    | 7 | garam-bot#1369 | the removal of the garam tree and interface 4 from garam-bot |
    | 8 | garam#2134 | the PC and naru-host connector, after #2133 and garam-bot#1234 |

    garam-bot#1207's remaining criteria that touch garam, the exchange and `--garam-root-file`, are the connector tree's from step 3 and garam's from step 5; the rest stay garam-bot's.

## Inventory

Every garam-specific part, by path, at `45d42afc86bd3dbb3a358c6f18ef2ec0d05302f7`:

| Path | What it is | Goes to | The seam that replaces it |
|---|---|---|---|
| `operator/cmd/connector` | the connector's command, garam's half and garam-bot's in one | split: `operator/cmd/place-server` stays; the garam half goes to garam's `connector/cmd/cluster` | interface 1 and the controller binding |
| `operator/internal/clusteridentity`, `machinetoken` | the place's registration, key and machine token with garam | garam's connector | none in garam-bot |
| `operator/internal/declaration` | interface 4's client, the apply of declarations and the reports | garam's connector | interface 1 written through the kube API; `Available` read |
| `operator/internal/bottoken` | interface 6's server and the RFC 8693 exchange (garam-bot#1207) | garam's connector | interface 6, served by the binding's controller |
| `operator/internal/certificate` | certificate helpers the above use | copied into garam's connector; stays | none |
| `operator/internal/workspaceaccess`, `replicaserving`, `toolcatalog`, `pkg/podworkspace`, `pkg/naruworkspace` | interfaces 7 and 9, the issuers of 5 and 8, the tool catalog, the providers | stay, in the place server | none |
| `operator/deploy/charts/garam-connector/` | the chart of everything | split: `garam-bot` chart stays; `garam-connector` chart goes to garam | the chart's `controllers` value |
| `api/cluster-connection/` | interface 4 | garam's `lib/cluster-connection/` | none in garam-bot; garam ADR-0196 owns the spec |
| `api/bot-token/` (interface 6) | "the bot's garam token" | stays, reworded | the controller's token |
| `api/model-gateway/`, `workspace-access/`, `tool-proxy/` (5, 7, 8) | rules for a garam-declared Bot | stay, reworded | a Bot of a binding |
| interfaces 9 and 10 (ADR 0047, ADR 0049) | a host given garam's mailbox and root, a GRN in an assignment, a result sent to garam | stay, reworded | the binding; interface 11's result call |
| `internal/bot/mailbox.go`, `message_signature.go`, `garam_identity.go` | the poll of garam's mailbox, garam's message signature, the GRN and root | garam serves interface 11 (garam#2132); the files go | interface 11's client behind `MessageSource` |
| `cmd/garam-bot/main.go` `--mailbox-url`, `--mailbox-origin`, `--garam-root-file`, `--bot-grn` | the runtime's garam flags | go | `--controller-binding-file` |
| `operator/cmd/main.go` mailbox, root and proxy flags; `bot_workload.go` `garamRootName`, `credentialDir` | the manager's garam configuration | go | `--controller-bindings-file` from the chart |
| `operator/internal/toolsecret` `ModeGaram` | the `garam` tool mode | stays, renamed | the `controller` mode |
| `api/declaration/` OWN-1 to OWN-4, TOOL-1, `MarkGaramOwned`, `OwnerGaram`, `GaramDeclaration` | interface 1's ownership and tool mode | stay, deprecated until v1alpha2 | `managed-by: <binding>`, `bot.garam.sh/source*`, `controller` |
| the daemon's registration, long poll, exchange and reports (ADR 0039) | not built | garam's `connector/cmd/host` (garam#2134) | the daemon's local API (garam-bot#1234) |
| the A2A garam side (ADR 0049) | garam serving each Bot's A2A and reading results | stays garam's (garam#2131), fed by interface 11's result call | interface 11; `garam-bot a2a` without garam |
| `garam-bot/operator-connector` image | the connector's image | stops after garam's first connector release | `garam/connector` |

## For Ian

aurora's changes this move needs, listed and not acted on here:

- garam's publisher gains the repositories `garam/connector` and `garam/charts/garam-connector`, and the subject `repo:garamsh@307152666/garam@1307729369:ref:refs/tags/connector/v*`, before garam#2133's first tag.
- garam-bot's push role gains `garam-bot/operator-place-server` and `garam-bot/charts/garam-bot`; its subjects do not change.
- `garam-bot/operator-connector` is retired once nothing pins it, which destroys the repository and needs the owner's approval.
- `garam-dev-ecr-pull` reaches the new repositories.
- garam's pull-request CI reads garam-bot's chart and images, by a pull role or by their publication.
- aurora's install of the connector (aurora#864) moves to garam's `garam-connector` chart.
- `image-pin-check.sh` treats `garam/connector` as its own release family, apart from garam's five.
- `docs/architecture/aws.md` and `delivery.md` list the new repositories.

## Consequences

- garam-bot is usable and testable with no garam, and a third party writes a controller from garam-bot's specifications and suites alone.
- garam-bot's interfaces take releases with deprecated garam-named elements that stay until each interface's next version.
- The connector has two homes for a while, garam-bot's tree from step 3 and garam's module from step 5, and garam-bot goes on publishing its image until garam's release replaces it.
- garam takes a pinned dependency on garam-bot's `api` module and chart, and a garam-bot release reaches garam only through a pin bump that passes garam's suites.
- Interface 4 leaves garam-bot's numbering with a hole that says where it went.
- The history of the connector before the copy is read in garam-bot.

## Signs the decision was wrong

- A second controller never appears, and the bindings cost more than one named controller would.
- A garam-bot change keeps needing a garam change in the same week, so the seam is in the wrong place.
- garam's suites break on most garam-bot releases, so the interfaces are not as stable as their versions claim.
- People ask for the connector's history in garam often enough that the copy should have carried it.
