# Interfaces

Governs garam-bot's public interfaces: where they live, how each is versioned and tested, and which exist. What each one requires is its own specification under `api/`, and this file does not restate it.

## Current decisions

- **Every component boundary is a versioned public interface with a conformance suite, and admits more than one implementation from its first version** (ADR 0031), as `docs/convention/interfaces.md` requires of every boundary between separately built components. There are seven: the declaration spec, the agent, the workspace provider, the control connection protocol, the model gateway, the bot token and workspace access.
- **The interfaces are the Go module `github.com/garamsh/garam-bot/api`,** apart from the root module the binary ships from, so a consumer imports an interface and not garam-bot (ADR 0032). It imports nothing from the root module, and the root module requires a published version of it, as any consumer does.
- **Each interface version is a directory, `api/<interface>/<version>/`,** holding:
  - `README.md`, the normative specification, with numbered requirements, its compatibility rules and its open questions;
  - `conformance.md`, each requirement mapped to the tests of it;
  - the schemas and Go types the specification names, and the conformance harness an implementation plugs into.
- **Interface 1, the declaration spec, is `api/declaration/v1alpha1/`:** Bot, Workspace, WorkspaceClass and BotPool in the group `bot.garam.sh`, all namespaced (ADR 0032).
  - The CustomResourceDefinitions in `crds/` are generated from the Go types by `make generate`, which fails where that moved a committed file.
  - Its two implementations are an API server serving `crds/` and `manifest.Parse`, the file form, which validates against `crds/`'s schemas. `make test` runs the admission suite against both.
  - The operator under `operator/` installs `crds/` and imports the types.
  - **A tool entry names its MCP server and its credential** (release 0.2.0, TOOL-1): a `secretRef` that is one of `permissions.secrets`, a `federated` exchange at the tool's issuer, or neither, the `garam` mode. The place adds the credential at its tool proxy, and it never enters a workspace (ADR 0035 decision 3).
- **Interface 2, the agent, is `api/agent/v1alpha1/`:** an HTTP protocol that an adapter in the workspace image serves on port 7700, reached through interface 7's dial at the connector, which carries interface 3's `Dial` (ADR 0035, ADR 0043).
  - A session runs one harness. Tasks carry the bot's mailbox inputs, and the events are read by long poll. Each tool is an MCP server outside the workspace with a token file, and the model is interface 5's gateway.
  - Its implementations are `agentfake`, the reference, and the claude-code adapter, `internal/claudeadapter/`, built; the codex adapter is not built yet. `make test` runs the suite against `agentfake`, and `make test-claude-code`, which needs docker and no API key and is outside `make ci`, runs it against the claude-code image with stand-ins for the gateway and a tool.
  - **The claude-code adapter reaches the model and the tools through loopback proxies** that forward only to the session's `model.baseUrl` and tool URLs and read the token file for each request (ADR 0035, T-1).
  - **The gateway's trust (release 0.2.0).** An optional `model.trustFile` names the workspace file of the roots the gateway's certificate is verified against, alone, read again when it changes (MODEL-2). A place's gateway serves a certificate of its own making, which no workspace image trusts. The caller sends it only to an adapter of 0.2.0 or later. `agentfake` and the claude-code adapter's model proxy hold it, and `garam-bot run` names the file where its place gives a trust.
- **Interface 3, the workspace provider, is `api/workspace/v1alpha1/`:** the Go driver interface `Provider` that a program at an execution place links (ADR 0034). Its specification maps every operation onto naru's Machine API.
  - **Labels (release 0.3.0, ADR 0043).** An optional `Spec.Labels`, with `Capabilities.Labels`, lets a caller mark each workspace's owner (LABEL-1). `workspacefake` keeps them where it is given the capability. The Pod provider keeps them on the workspace's Pod, claim and NetworkPolicy, beside its own `garam-bot.garam.sh/workspace` label, whose key it refuses from a caller with `ErrInvalid`. The naru Machine provider cannot until naru#453 adds Machine metadata labels, and refuses them with `ErrUnsupported`.
  - **Links (release 0.4.0).** `WriteFile` follows no link at any component of its path (FILE-3). The Pod provider's file helper opens the directory by `openat2` with `RESOLVE_NO_SYMLINKS`, and answers a path through a link with `ErrInvalid`. The naru Machine provider does not hold it until naru#455 asks it of the Machine API's file write.
  - Its implementations are `workspacefake`, the reference, the Pod provider, `pkg/podworkspace/`, and the naru Machine provider, `pkg/naruworkspace/`, built; the container and mvmd providers are not built yet. `make test` runs the suite against `workspacefake`, with every capability and with none, and against the naru Machine provider on naru's `machineapifake` (`TestConformance_Machineapifake`), with a stand-in for naru-proxy. The run against orch with a placed Machine is pending (#1209).
  - **The naru Machine provider is the Machine API's caller at the place** (naru ADR 0116). It registers once with a one-time token and a P-256 key it makes, records the attempt before it sends the token so a token is never presented twice, keeps the key and the certificate in a `CredentialStore` at the place (`pkg/naruworkspace/secret/`, one Kubernetes Secret, at a cluster), renews in the certificate's last 30 days, and calls `Config.Warn` when a renewal is refused, since a certificate then renews no more. It follows the caller's event log for status and answers `Get` and `List` from its record. The cluster connector runs it where its chart's `connector.naru` is on (`operator/docs/architecture/connector.md` §The naru Machine provider).
  - `make test-podworkspace` runs the suite against the Pod provider on a kind cluster, as a ServiceAccount that holds the Role below and nothing else, and reports the cases `Capabilities` turns off as skips. It sits behind the build tag `conformance`, so `make test` leaves it out.
  - **The Pod provider holds namespaced rights only,** in the one namespace its workspaces live in (`pkg/podworkspace/testdata/rbac.yaml` is the Role the run applies):

    | Resource | Verbs | For |
    |---|---|---|
    | `pods` | `get`, `list`, `create`, `delete` | the workspace's Pod |
    | `pods/exec`, `pods/portforward` | `create` | `Exec` and the file calls, `Dial` |
    | `persistentvolumeclaims` | `get`, `list`, `create`, `patch`, `delete` | the data volume, which also records the spec and whether the workspace is meant to run |
    | `networkpolicies` (`networking.k8s.io`) | `create`, `delete` | egress |
    | `volumesnapshots` (`snapshot.storage.k8s.io`) | `get`, `create`, `delete` | `Snapshot` |

  - **`Capabilities.Egress` is the place's setting,** because the Kubernetes API cannot say whether the network plugin enforces a NetworkPolicy; **`Capabilities.Snapshot` is read from the cluster,** true when it serves `snapshot.storage.k8s.io/v1`; `Capabilities.Stdin` is true, because the `exec` subresource carries stdin. A kind cluster enforces egress through kindnet and serves no snapshots, so the run skips the snapshot cases.
  - **The file calls exec garam-bot's file helper** (`cmd/workspacefile`, ADR 0034), which an init container copies into a read-only mount of the workspace container, so the workspace's image carries no `cat` for them.
- **Interface 4, the control connection protocol, is `api/cluster-connection/v1alpha1/` for a cluster:** the HTTPS long-poll protocol between garam's connection service and the connector a user's cluster runs (operator ADR 0092). It came with the operator's move into `operator/` (#1205), its contents unchanged.
  - Its implementations are the reference server in `reference/`, the server suite's own client, and the connector, `operator/cmd/connector`. garam's connection service is not built yet.
  - Its server and client suites sit behind the build tag `conformance`, so `make test` leaves them out. `make -C operator conformance-server` runs the server suite against the reference server, and `make -C operator conformance-client` the client suite against the connector.
  - It is the first interface whose requirements reach past the Kubernetes libraries: its reference server and suites require go-jose, one of the signs ADR 0032 names.
- **Interface 5, the model gateway, is `api/model-gateway/v1alpha1/`:** where a workspace's harness sends its model calls, holding the organization's own provider key so no workspace does (ADR 0044).
  - **Two surfaces.** The model surface passes the provider's API through at interface 2's `model.baseUrl`, with a model token as a bearer; `v1alpha1` names Anthropic Messages alone. The issue surface answers a bot's model token to the place's issuer, which authenticates with a credential of the place naming it.
  - **The issue surface apart (release 0.2.0).** The issue surface is below the base URL the place gives its issuer, which may differ from `model.baseUrl` in port alone, so a place can admit the issuer alone to it at the network (T-2). Each base URL then answers the other surface's paths as no path of its own.
  - **Two profiles** (PRO-1, PRO-2). Every gateway serves the model surface, and a gateway whose tokens its place's issuer obtains from it serves the issue surface too. `ai.garam.sh` serves the model surface alone.
  - **The token is stated abstractly** (TOKEN-1): at most an hour, of the gateway's own audience, checked by that gateway alone. A place's gateway issues its own; at `ai.garam.sh` it is garam ADR-0190's exchange of the bot's token (garam ADR-0195).
  - **v1 is bring-your-own-key alone** (KEY-2). Platform billing is a later key or upstream behind the same surfaces.
  - **Its implementations** are the reference gateway in `gatewayfake/`, served for the suite by `gatewayfake/cmd/model-gateway-reference`, and the cluster's gateway, `operator/cmd/model-gateway` (garam-bot#1306). garam's `ai-gateway` is not built yet.
  - **Its server suite** sits behind the build tag `conformance`. `make conformance-model-gateway`, a stage of `make ci`, runs it against the reference gateway in each profile, and in the place profile once more with the issue surface apart. `gatewayfake` is also the stub interface 2's MODEL-1 case runs against.
- **Interface 6, the bot token, is `api/bot-token/v1alpha1/`:** the one call by which a bot's process obtains its garam token from its place's connector, with the place's credential naming the bot and a DPoP proof the process signed, answered with garam's token bound to the proof's key (ADR 0042).
  - Its implementations are the reference server in `reference/`, which stands in for the connector and for garam at once, and the cluster's connector, `operator/cmd/connector` (garam-bot-operator ADR 0097). The PC daemon's is not built yet.
  - Its server suite sits behind the build tag `conformance`. `make conformance-bot-token`, a stage of `make ci`, runs it against the reference server. Running it against the connector needs a place that issues real credentials, and arrives with the end-to-end suite on kind (garam-bot#1252).
  - Its client's rules have no suite yet. `internal/bot`'s tests hold them for `garam-bot run`.
- **Interface 7, workspace access, is `api/workspace-access/v1alpha1/`:** how a bot's process, through its place's connector, does four things (ADR 0043):
  - acquires its workspace for one of its attachments;
  - writes the workspace's token files under `/run/garam-bot/`;
  - dials its adapter's port 7700 by an HTTP upgrade;
  - obtains the session's model and tool tokens.
  - **Who holds what.** The connector links interface 3's providers and holds their rights. The process holds none, and authenticates with a place credential of its own audience and a DPoP proof by its key, pinned per workload instance.
  - **Its reach is the cut.** No release of `v1alpha1` may add a call that runs a command in a workspace, reads from it, or reaches past the token directory and the adapter's port (REACH-1).
  - **Links (release 0.2.0).** A write follows no link at any component of its path, so a link planted in the workspace cannot carry a token out of the token directory (FILE-1). The connector writes through interface 3's `WriteFile`, which promises the same (FILE-3), except the naru Machine provider's until naru#455.
  - **The gateway's trust (release 0.3.0).** An acquire and a read answer `model.trust`, the roots the gateway's certificate chains to, where the workspace's system roots do not verify it (TRUST-1). A root that replaces another is answered beside it for an hour before the gateway serves it. A client that gives its harness the trust writes it with each write of its tokens, from a read of the workspace made for that write (TRUST-2), and names its file to the adapter as interface 2's `model.trustFile`. The reference answers a root it makes. The connector answers its gateway's in garam-bot#1211's last pull request.
  - **Its implementations** are the reference server in `reference/`, which stands in for a place's connector, workloads and workspaces at once, and the cluster's connector, built in `operator/internal/workspaceaccess` (garam-bot#1281). At a cluster, garam-bot-operator ADR 0099 decides the connector's side.
  - **Its server suite** sits behind the build tag `conformance`. `make conformance-workspace-access`, a stage of `make ci`, runs it against the reference server. `make -C operator conformance-workspace-access`, a stage of the operator's `make ci`, runs it against the connector's `internal/workspaceaccess` over stand-ins for the API server and a provider (`conformance.md` §The connector's harness). Running it against the connector in a cluster arrives with the end-to-end suite on kind (garam-bot#1252).

- **A caller compares a peer's `SpecRelease` on major and minor alone.** A peer that answers its release, as interface 2's adapter does in `Info`, has a feature where its `SpecRelease` is that feature's `major.minor` or later. The patch number never decides a feature, and a release not of the form `major.minor.patch` is taken as having none. `internal/bot` gives interface 2's `model.trustFile` only to an adapter of release 0.2 or later (garam-bot#1309).

## Rationale

- ADR 0031: the interface-first principle, and the five interfaces it named.
- ADR 0032: why a module of its own, the group `bot.garam.sh`, and the two implementations of interface 1.
- ADR 0033: the runtime that runs one Bot, a reader of interface 1 that meets none of its reader obligations yet.
- ADR 0034: why the workspace provider is a Go driver interface, why one data volume is the state, and why a naru Machine is its first production implementation.
- ADR 0035: why the agent interface is an HTTP protocol through `Dial`, why tools are MCP servers outside the workspace, and why the bot's process keeps the memory.
- ADR 0042: why the bot token is an interface of its own, and why the key its token is bound to stays in the bot's process.
- ADR 0043: why a bot's process reaches its workspace through its connector rather than by linking a provider, and why the calls are cut to what interface 2's caller needs.
- ADR 0044: why the model gateway issues its own token at the place, why it holds the organization's own key alone in v1, and why it is a program apart from the connector.

## Open questions

- **Where a conformance suite for readers lives.** Interface 1's suite tests admission. Its reader obligations, a secret reference resolved in its object's namespace and the Running condition among them, are pending cases. garam-bot's runtime that runs one Bot reads a Bot and meets none of them yet (ADR 0033), so the harness arrives with the first reader that acts on one: the runtime once it resolves secrets or attaches workspaces, or garam-bot-operator's Bot reconciler for the Running condition.
- **Callers' suites run against a reference caller until the bot's driver exists.** Interfaces 2 and 3 each place obligations on the caller (CRED-1, and VER-2 of each). Their cases are built, `RunCaller` in each `conformance/` package, and `make test` runs them against `ReferenceCaller`, the smallest caller that keeps them; nothing in the repository calls a provider or an adapter yet. The bot's driver (garam-bot#1281) binds its own code to them. That driver is `garam-bot run` for interface 2 and the connector for interface 3 (ADR 0043).
