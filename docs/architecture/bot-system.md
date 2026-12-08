# Bot system

The whole bot system across its repositories:
- where a bot is declared and where it runs;
- how each execution place connects to garam, and how every party authenticates;
- where keys live, and how workspaces, agents and external apps are reached;
- the repository layout, and what exists and what is to build, per repository.

This file governs the shape that crosses repositories. Each interface's own specification is under `api/`, and each repository's own documents govern its inside.

Every claim about another repository below holds at the revision it names:
- garam `dc030cd1c48b8324b207a65a2606448ecb9203ea`;
- garam-bot-operator `b9c37548fcd303a6bd51e2bb5795aa195c779356`;
- naru `08ec2045056c4a14049fe7fcbbec41748136c648`;
- mvmd `196b7a455e4d6a50c2333c718d8333f4e3f94739`;
- codehub `d738c411d7d6720b3801516cfc9475163cd1c728`;
- aurora `2de277ad451ea8c543801b440096124c09603c9f`.

## Current decisions

### Declare anywhere, manage in garam

- **One schema, three places to declare** (ADR 0036). Interface 1, `bot.garam.sh` at `v1alpha1`, reads the same from a file and a CRD (ADR 0032). A bot is declared:

  | Where | Owner | Marker |
  |---|---|---|
  | garam's dashboard or API, placed on one execution place | garam | `bot.garam.sh/managed-by: garam`, the place's GRN and the declaration's identifier and generation |
  | a CRD in a cluster | the cluster | none, or `cluster` |
  | a file at a PC or a naru-host place | that place | none, or `cluster` |

  Interface 1's OWN-1 calls an object marked `cluster` "the cluster's". It is to name the place's own objects at every kind of place, by a wording release of interface 1 (§Goals ④ and ⑤, G7).
- **garam shows every bot of every place** from the place's reports, and changes only what it owns. A place applies garam's declarations and never changes its own objects on garam's word (the cluster-connection protocol's DECL-11 to DECL-14).
- **A bot runs without garam** (ADR 0031). A place that loses garam keeps running what it runs, and a bot declared at its place needs no garam.
- **Only a bot garam declared and placed has a garam identity.** Its connector obtains its token (§Authentication). A bot declared at its place runs with no garam token: garam ADR-0184's decision "A cluster's token reaches the cluster-connection routes, and the mint of the tokens of a bot placed on that cluster by a live declaration, and nothing else" and the protocol's AUTH-5 refuse one. Whether such a bot gets a garam identity is open with garam (§Open questions).

### Execution places and their connectors

- **An execution place is a cluster, a PC or a naru-host place, and each runs one connector, registered once** (ADR 0036, ADR 0039). The connector is garam's and runs beside garam-bot's engine, which knows no garam (ADR 0051). Until the move that ADR 0051 §The order files, after goals 3 and 4, the cluster's connector is `operator/`'s, as the table's first row reads today.

  | Place | Connector | Installed by | A bot's process runs in | Workspace providers (interface 3) |
  |---|---|---|---|---|
  | Kubernetes cluster | garam's `connector/cmd/cluster`, beside garam-bot's manager and place server (ADR 0051); today the connector in `operator/` (garam-bot-operator ADR 0090) | garam's `garam-connector` chart on garam-bot's `garam-bot` chart; today the `garam-connector` chart in `operator/` | one StatefulSet of one, the runtime image (ADR 0033); a BotPool's Pods, each a host of several Shared Bots, decided in ADR 0047 (garam-bot#1357) | Pod; naru Machine where the cluster reaches a naru fleet |
  | Linux PC | garam's `connector/cmd/host`, beside `garam-bot daemon` (garam#2134) | a system package, a systemd service, with the PC app | one host child `garam-bot run` for all its Bots (ADR 0047) | container, and mvmd with KVM |
  | Mac, later (garam-bot#1263) | garam's `connector/cmd/host`, beside `garam-bot daemon` | a package, a launchd service, with the PC app | one host child `garam-bot run` for all its Bots (ADR 0047) | container |
  | naru-host place | garam's `connector/cmd/host`, beside `garam-bot daemon` on a machine beside the fleet | its own package | one host child `garam-bot run` for all its Bots (ADR 0047) | naru Machine |

- **A naru-host place is a use of naru, not a part of it.** naru ADR 0108's decision "Three layers, each calling only the one below" places a use above naru, calling the Machine API alone. The daemon runs beside the fleet and calls orch's Machine API as a caller (naru#409). It is not a service of a naru host, and naru's host networking drops a Machine's connections to its host.
- **Registration, the same at every place:**
  - a one-time registration token, minted in garam for the place, valid one hour, spent on its first use, with only its hash kept (garam ADR-0184);
  - a key the connector makes, RSA 3072 or more, which never leaves the place: a Secret in a cluster, the operating system's key store or an owner-only file on a PC or a naru-host place;
  - the connector rotates it itself, every 30 days by default, a period its `--rotation-period` sets (operator ADR 0094, `operator/docs/architecture/connector.md`);
  - revoking a key or deleting the place in garam refuses its next request.
- **After registration, garam chooses which bot runs where.** A bot declared in garam is placed on one place, and that place's connector takes it in its declaration feed and runs it.
- **One protocol for every place.** Interface 4 is the cluster-connection protocol, `v1alpha1` today (`api/cluster-connection/v1alpha1/`, moved from garam-bot-operator by garam-bot#1205). It widens to every place by a new version carrying the place's kind. A PC or a naru-host place holds one namespace and no namespace claim. It is garam's protocol with garam's connector, so its specification moves to garam's `lib/cluster-connection/` (ADR 0051 decision 4, garam ADR-0196, garam#2133), and garam-bot's `api/` drops it (garam-bot#1369).

### Pull only

- **Every connection is opened by the place** (ADR 0036). garam opens no connection to a place, and a place opens no port that garam, or anything outside the cluster, connects to for this protocol; the listeners of interfaces 6 and 7 are in-cluster and admit only what the place's own policy admits (garam-bot-operator ADR 0087, ADR 0091; the protocol's T-1).
- **Declarations** are long-polled with a cursor, tombstones and a purge point (the protocol's DECL-1 to DECL-6; garam ADR-0187).
- **Reports** are pushed by the place, as its whole view, within 10 seconds of a change and every 5 minutes (the protocol's REP-1 to REP-9). garam keeps the latest as untrusted display data (garam ADR-0188).
- **Messages to a bot** reach its process by the long poll the bot's process opens itself with its token, garam's `pollBotMailbox` (garam ADR-0194), and not through its connector. `garam-bot run` polls it as its message source (ADR 0043 decision 7, `runtime.md`).
- **A2A** reaches a bot where its messages already arrive (ADR 0049, after goal ④, garam-bot#1359, garam#2131). garam serves it for each bot with a garam identity, an A2A message becoming a mailbox message under garam's send policy. `garam-bot a2a` serves it for a host's bots without garam, through their inboxes. No place opens a port for it, and both serve interface 10, one profile of A2A 1.0.
- **naru** is reached the same way. garam declares and never calls naru's Machine API (garam#2042). The Machine API's caller is garam-bot's naru Machine provider, at the place (naru#409, naru#378).

### Availability

Whether a bot can take a message now, and why not, the same at every place and without garam (ADR 0046). Decided, not built: garam-bot#1350, #1351, #1352, #1356, #1357, garam#2129, garam#2130.

- **One format, interface 1's condition `Available`** (STA-2). It is `True` while the bot can take a message, working on one included, and `False` with a reason while it cannot. The reasons are the status file's session reasons, `Starting`, `NoWorkspace`, `NoMessageSource`, the runtime's termination reasons, `Stopped`, `Unresponsive`, and `NotReady` where a writer cannot see why, as a manager outside garam-bot that reads only the probe.
- **Who writes what:**

  | Writer | Writes | From |
  |---|---|---|
  | the bot's process | the status file's `availability` | its own state (`runtime.md`) |
  | the place: a cluster's connector, or the daemon at a PC and a naru host | the condition | each bot's interface 9 report from its host, with the exact reason; the termination reason or `Stopped` where the host stopped, `Starting` before its first report, `Unresponsive` where the latest is more than 60 seconds old (ADR 0047 decision 4) |
  | the connector | reports the condition in the Bot's `status` | unchanged REP-1 and REP-2 |
  | garam | `lastContactAt` and the report's arrival, as now, and its own availability record | its own clock |

- **garam decides a silent place by its own clock** (interface 4 REP-11). A place past its `contactInterval` plus 60 seconds from `lastContactAt`, 300 seconds where it sends none, is `Unknown` `PlaceUnreachable`. A report older than 360 seconds is `ReportStale`, and a bot the report omits is `NotReported`. A place's `observedAt` and `lastTransitionTime` are shown and never compared.
- **Readers.** People of the bot's organization, and its bots and agents as the organization's policy allows, read it in garam's API and watch it by a long poll that answers on a change. Each change of `status` or `reason` is one event.
- **Messages to an unavailable bot wait** in its mailbox, or in its inbox without a garam identity:
  - **Bounds.** The mailbox keeps its 65536 characters a body, 30 days and 3 attempts. garam adds a bound on one bot's pending messages, past which a post is refused 429. An unavailable bot polls nothing, so it spends no attempt.
  - **Order.** Oldest stored first.
  - **The sender** reads `pending`, beside the recipient's availability.
- **Without garam** the same condition shows in `kubectl get bot` and in the daemon's local API. `garam-bot status` prints the file's `availability`, `garam-bot probe --available` serves any other manager, and the inbox is the queue.

### Authentication

The standards are ADR 0037's.

| Party | Standard | Token | What exists | What is to build |
|---|---|---|---|---|
| A person in the console | OIDC authorization code with PKCE | garam's session | garam `docs/architecture/sign-in.md`, Google as provider | — |
| The CLI | RFC 8628 device authorization | a session held as a bearer | garam ADR-0120 | — |
| The PC app | RFC 8628 device authorization | a session held as a bearer | — | goal ⑤, on the CLI's endpoints, in garam (garam#2128) |
| A connector | `private_key_jwt` (RFC 7523) | one hour, read on every request | garam ADR-0184, garam#2046 | the PC and naru-host place records (§Goals ④ and ⑤, 5.1) |
| A bot garam declared and placed | RFC 8693 token exchange by its place's connector, bound to the bot process's key by DPoP (RFC 9449), below | at most one hour, DPoP-bound, held by the bot's process, never in a workspace | the exchange and its binding at garam `371af83ebcc3a3af033929578e0b12abf54ed872`: garam#2049 (PR garam#2077) and garam#2078 (PR garam#2123), under garam ADR-0191 | at a cluster, the proof's way from the bot's process to its connector and the token's way back: interface 6 (ADR 0042), garam-bot#1255 | the same at a PC and a naru host, with garam's host connector beside the daemon (ADR 0039, ADR 0051); a garam route that accepts the token |
| A bot declared at its place | none from garam | — | — | open with garam |
| A tool or a model | garam's model and tool tokens, DPoP-bound to the bot process's key; in the workspace, tokens the place's gateway and tool proxy issue for their own use | at most one hour; the workspace's in token files (interface 2's CRED-1) | — | interface 5 (G3); the tool proxy (G6, B6); garam#2078 |
| A bot's workspace at codehub | RFC 8693 exchange of the bot's controller token for codehub's audience, by the bot's process at the place, with a DPoP proof naming that token by `ath` (ADR 0054) | at most one hour, bound to no key, in the workspace's token file `ch` reads (interface 2's CRED-1) | — | the exchange's unbound JWT, the registered audience and the bot's grants (garam); a bot principal and `ch` released (codehub); the process's exchange and file, the Bot field and `ch` in the image (garam-bot) |
| A first-party service (cowork, codehub) | `private_key_jwt` with a key in Transit | at most 300 seconds, for the policy service | garam ADR-0129, `docs/architecture/machine-identity.md` §cowork's principal | garam#2061, codehub#327 |
| A naru caller | a certificate the signer issues, renewed by its holder | 90 days at most | `naructl caller credential`, by hand | naru#409 |

- **The bot-token exchange** (ADR 0037), for garam#2049 to specify:
  - the connector calls garam's token endpoint with `grant_type` `urn:ietf:params:oauth:grant-type:token-exchange`;
  - `actor_token` is the connector's own access token;
  - `subject_token` is of a garam-defined token type whose value names the bot's GRN;
  - `audience` is garam's, and `scope` lists what the bot may call, with nothing implied;
  - the issued token's `sub` is the bot's GRN, `act.sub` the place's GRN, `aud` garam's audience, `scope` what was asked and allowed, and it expires within an hour;
  - garam refuses a bot that no live declaration places on that place;
  - the request carries a DPoP proof the bot's process signed, and the issued token is bound to that key (below).
- **Every token garam issues to a bot's process is bound to that process's key** (sauce, `garamsh/discussions` discussion 6, comment 19863377; ADR 0037; garam ADR-0191, `docs/architecture/adr/0191-every-token-garam-issues-to-a-bots-process-is-bound-to-that-processs-key-by-dpop.md` at garam `371af83ebcc3a3af033929578e0b12abf54ed872`, built by garam#2078):
  - **What is bound:** the access token the exchange issues, and the model and tool tokens garam issues to bots (the ai-gateway's, and the brokered apps' of §External apps). Each is a DPoP token (RFC 9449), `token_type` `DPoP`, carrying the key's thumbprint as `cnf.jkt`. A token garam does not issue, such as a `secretRef` tool's credential, is outside this.
  - **The key** is made in the bot's process when it starts, and never leaves it: not to a file, a Secret, the connector or a workspace. A new process makes a new key and needs a new exchange, so a token bound to an earlier process's key is never used again.
  - **Every request** carries a proof signed by that key, with `htm`, `htu`, `iat`, `jti`, and `ath` where a token is sent. garam's resource servers verify the proof and `cnf.jkt`, refuse a `jti` seen within the `iat` window, and refuse a bound token presented as `Bearer`.
  - **The token endpoint always requires garam's nonce** (RFC 9449 §8). A connector's first exchange of a process is answered 400 `use_dpop_nonce` with the nonce in `DPoP-Nonce`, and the connector retries with a proof carrying it. Every answer of the exchange carries the current nonce; one nonce serves a five-minute period and is accepted through the next. The proof is ES256 with its public `jwk` in the header, `typ` `dpop+jwt`, and `htu` the token endpoint's URL; a bad one is 400 `invalid_dpop_proof`. `platform/api/machine.yaml` §exchangeClientAssertion at garam `371af83ebcc3a3af033929578e0b12abf54ed872` is authoritative for the form.
  - **What garam built** (garam#2078, at garam `371af83ebcc3a3af033929578e0b12abf54ed872`): the exchange requires the proof, answers `token_type` `DPoP` and keeps `cnf.jkt` beside the token; a proof's `jti` is spent only once the connector's token authenticated; the resource-server check and the read of a token with its key exist, and no garam route accepts a bot token yet. Bot tokens minted before the binding were deleted, so a connector that exchanges without a proof is refused; the cluster's connector carries one (garam-bot#1255).
  - **The exchange's proof is the bot's process's.** The connector sends a proof the bot's process signed for the token endpoint, beside its own token as the `actor_token`, so the connector never holds the bot's key.
  - **The proof and the token travel by interface 6** (`api/bot-token/v1alpha1/`, ADR 0042). The bot's process calls its connector with the place's credential naming the bot and its proof, and the connector answers garam's token. No bot token is at rest: the process holds it in memory, and the connector keeps none past its answer. A place credential obtains one token, so one read after its use obtains nothing.
    - **At a cluster** the connector serves the call over TLS with a certificate it makes itself, and the place's credential is the Bot's projected ServiceAccount token, checked against the API server's keys (garam-bot-operator ADR 0097).
    - **At a PC and a naru host** garam's host connector serves it, and the daemon issues the place's credential, which the connector verifies against the JWKS the daemon's local API serves (ADR 0051 decision 6). The credential is an ES256 JWT whose `iss` names the place and whose `sub` is the host child's instance, signed with a key the daemon makes in memory at each start (interface 12 CRED-1 to CRED-4, ADR 0053).
  - **Not mTLS binding (RFC 8705):** a place does not control where TLS is terminated between it and garam, and a DPoP proof passes any proxy.
  - **No bound token enters a workspace,** because the harness cannot sign with the bot process's key. A workspace's token files hold tokens the place's model gateway and tool proxy issue for their own use, and a service token of one service's audience alone, unbound, which the bot's process exchanges its own for (interface 2's CRED-1, ADR 0054). garam's bound tokens are presented outside it, with proofs from the bot's process.
- **Signing keys are split by purpose**, each rotated automatically and published as JWKS by the issuer it serves:
  - garam's OIDC issuer;
  - its policy feed;
  - its message signing;
  - codehub's registry tokens;
  - each first-party service's assertion key;
  - naru's authorities.

  garam's OIDC issuer signs with the policy feed's key today (garam `docs/architecture/deployment-contract.md` §The identity issuer is off until it is named), which garam#2061 splits.
- **Internal TLS is issued automatically:**
  - cert-manager in a cluster, with an OpenBao PKI issuer where a CA is shared;
  - naru's signer for naru's own parties, renewed by the holder;
  - ACME for a public name: naru's `*.m.garam.sh` by DNS-01 (§Key management).

### Key management

- **The target** (sauce, `garamsh/discussions` discussion 6, comment 19857399; ADR 0037):
  - **Nothing made by hand.** No key is made, placed or renewed by a person. The root of trust is AWS KMS, which holds no value. People handle it and external service tokens (GitHub, Proxmox, Cloudflare), and nothing else.
  - **Recovery keys are kept offline** (comment 19858505). OpenBao's recovery keys and naru's recovery key are emergency keys the system makes once and uses only in a disaster. They stay on USB, offline, and do not move to KMS. Only day-to-day operating keys are in KMS and Transit.
  - **KEKs and signing keys** are held in OpenBao Transit or KMS, and never leave it.
  - **Internal TLS and CAs** come from cert-manager, or from OpenBao PKI where needed.
  - **The OIDC issuer** has its own key, rotates it, and publishes JWKS.
  - **The operator, the connector and garam's PC connector** register with a token and a key made on site (garam-bot-operator ADR 0088).
  - **Shell key generation goes**, `deploy/charts/cluster/key-material.sh` first.
- **naru's `*.m.garam.sh`** is issued and renewed by ACME DNS-01 (comment 19858505). naru is given a Cloudflare token that can only edit DNS in the `m.garam.sh` zone, named for the service that consumes it. sauce issues it in the Cloudflare dashboard at the registration step at the end of the build. Until then the certificate stays the hand-placed file.
- **Ownership.** The code side is the PM's: garam, garam-bot and naru, naru's signer CA included (comment 19857399), and codehub. Ian owns aurora's OpenBao Transit, PKI and cert-manager setup.
- **The issues, in the order they land.** Each lands behind configuration that keeps today's path, so current build work is not blocked, and all finish by the registration step at the end of the build:
  1. garam#2061: Transit for every garam signing key and the KEK, the issuer's own key, cert-manager TLS, no operator PEM, no key scripts.
  2. naru#412, beside codehub#327:
     - naru#412: the signer's authorities in KMS, certificates renewed by their holders, ACME DNS-01 for the proxy;
     - codehub#327: the AuthZEN and registry keys in Transit, no shared secrets.
  3. garam-bot#1207: the manager and the control service through the connector, bot tokens by RFC 8693, no gateway TLS.
  4. aurora#864. aurora ADR 0037 (aurora#862) built ahead of the switch:
     - the Transit keys `garam-kek`, `garam-issuer`, `garam-policy-feed`, `garam-message`, `codehub-authzen` and `cowork-deployment`;
     - a PKI root with the intermediates `pki_garam_machine` and `pki_int`;
     - the issuers `openbao-internal` and `openbao-garam-machine`;
     - trust-manager's bundle `aurora-internal-ca`.

     Nothing reads them yet. What remains:
     - a Transit key for codehub's registry tokens, which aurora ADR 0037 does not declare;
     - the Transit roles from the PM's map of ServiceAccount to key;
     - the switch, at the registration step: garam's switch release, aurora connected by the connector's registration token, and every hand-placed key deleted.

  naru#409, the Machine API's callers registering themselves, is the PM's and lands beside naru#412.

### Workspaces and agents

- **One workspace interface, many implementations** (ADR 0034). Interface 3 is the Go driver interface `Provider`, `api/workspace/v1alpha1/` (garam-bot#1206):
  - its operations are create, get, list, start, stop, delete, exec, files, dial and snapshot;
  - its specification maps every operation, phase and error onto naru's `machines/v1alpha1`;
  - a workspace's state is one data volume at `/workspace`, and it sends nothing out but what its egress rules allow.

  | Place | Implementations |
  |---|---|
  | cluster | naru Machine, Pod, agent-sandbox (to build, ADR 0050) |
  | Linux PC | container, mvmd |
  | Mac, later (garam-bot#1263) | container |
  | naru-host place | naru Machine |

  Any place also serves a provider outside this repository at an endpoint it is configured with, over interface 3's gRPC wire on a Unix socket, so a third party adds one with no fork (ADR 0052).

- **A Workspace is served on its own, without a Bot** (ADR 0050, garam-bot#1361).
  - **Its life.** Its place makes it from its WorkspaceClass when it is admitted, puts it to sleep after `idle.sleepAfter` while no Bot holds it, and deletes it only with the Workspace. So its data outlives every Bot that holds it.
  - **Attaching it.** A Bot attaches it by `ref` with `Exclusive` access, and handover is one holder's release and the next one's reference.
  - **Without garam.** Standalone, it is a Workspace declared at its place.
  - **Not in this decision.** A person's exec or files in it are not served.
- **agent-sandbox is a provider of interface 3, not interface 1's kind** (ADR 0050, garam-bot#1362). At a cluster that runs `kubernetes-sigs/agent-sandbox`, a WorkspaceClass naming `agent-sandbox` makes each workspace a core `Sandbox`, under the cluster's runtime classes and policies.
- **The agent interface** (ADR 0035) is the HTTP protocol `agent/v1alpha1`, `api/agent/v1alpha1/` (garam-bot#1206):
  - an adapter in the workspace image serves it on port 7700, and the bot's process reaches it through interface 7's dial at its connector, which carries interface 3's `Dial`;
  - a session runs one harness: Claude Code, Codex or another adapter. Interface 2 is not ACP, and the ACP bridge, an adapter that drives any ACP agent as its harness, runs Codex through codex-acp (ADR 0048, garam-bot#1235);
  - tasks carry the bot's mailbox, and events are long-polled. The bot's process keeps the bot's memory from them.
- **A bot's process reaches its workspace through its place's connector** (ADR 0043). Interface 7, workspace access, `api/workspace-access/v1alpha1/`, is how:
  - **Who holds the rights.** The connector links the providers and holds their rights and credentials: the naru caller certificate, and at a cluster the Pod provider's rights in one dedicated workspace namespace (garam-bot-operator ADR 0099).
  - **What the process may do.** It acquires the workspace of one of its own attachments, writes files under `/run/garam-bot/`, dials port 7700, and obtains the session's model and tool tokens. No exec, no read of a file and no delete.
  - **How it authenticates.** A place credential of the audience `garam-workspace`, reused while it lives, and a DPoP proof by the key ADR 0042's process makes, pinned to the workload instance on first use.
  - **Who is served.** Every bot the place runs, garam-owned or declared at the place, so the connector serves interface 7 also with garam off.
  - **`garam-bot run` is interface 2's caller.** It opens a session from the Bot, starts a task per message, long-polls the events, and rewrites the token files every 40 minutes.
- **The bot's process puts no long-lived secret into a workspace** (interface 2's CRED-1). Its credentials are the adapter's token, the model gateway's token, the tool tokens and the service tokens. Each lasts at most an hour, and the bot's process rewrites it.
- **Every tool is an MCP server outside the workspace.** The bot's process, or its tool proxy at the place, adds the tool's own credential in one of three modes:
  - `garam`: §External apps, for a bot garam declared;
  - `secretRef`: a Secret the declaration names, read at the place;
  - `federated`: a token exchanged at the tool's issuer.
- **A bot's code repository is codehub,** used from the workspace with codehub's CLI `ch` or its HTTP API, not as an MCP tool, since codehub has no MCP server (codehub ADR 0026). The Bot names the deployment in `permissions.services` (interface 1's SVC-1). The bot's process exchanges its controller token at the place for a token of codehub's audience alone, under the bot's identity, and writes it where `ch` reads it, every 40 minutes; codehub decides each call for the bot by AuthZEN, as for its other callers (ADR 0054). garam-bot's side is built; garam's exchange and codehub's acceptance of it are not.
- **A place that runs a bot with a codehub service allows two hosts out of its workspaces** (interface 3's NET-1): the codehub server's, which the Bot's `server` names, and that of codehub's object store, to which `ch` moves object bytes by presigned URL. A Bot's own `permissions.egress` does not open them (ADR 0054 decision 7).
- **A session asks its place only for the tokens it needs** (ADR 0047 decision 8). With a user's login at a PC it needs no model token, and with no tools no tool token; a bot's process with neither writes its adapter token alone and asks for no session tokens.
- **Model calls go to interface 5**, the model gateway, with a token file the bot's process keeps current, except with a user's login at a PC. Interface 5 is `api/model-gateway/v1alpha1/` (ADR 0044); a place's gateway issues its own model token, and v1 serves the organization's own key alone. A place's gateway serves a certificate of its own making, so the workspace verifies it against the roots the place gives: interface 7 answers them as `model.trust`, and the bot's process writes them to the file interface 2's `model.trustFile` names. At a cluster, calls go through the gateway only, with an API key in the cluster's secret store that the gateway alone holds, which may be the organization's own, and no subscription login is accepted. At a PC, interface 2's `model.userLogin` has the harness use the place owner's own login, which garam-bot neither supplies nor reads, and no gateway; the claude-code adapter and a PC's host use it, and the daemon signs the login in through its local API, writes the token it prints to a store it mounts read-only into the owner's Bots, and each Bot's adapter gives the token to the harness process alone through `CLAUDE_CODE_OAUTH_TOKEN` (ADR 0058). Authentication belongs to the place owner, and garam never receives, stores or relays a credential (comment 20173077). A subscription Bot takes a request from another person or another account's Bot only when its owner approves it, one by one; an API-key Bot takes one directly; and the place reports each Bot's auth kind, so the side that holds a request can tell them apart (comment 20173359, garam#2241). (interface 2's MODEL-1; `garamsh/discussions` discussion 6, comment 20148565, which changes comment 19858505 for a PC).

### External apps

- **garam brokers external apps** (ADR 0038; sauce, comment 19857097):
  - **one official app per external service,** GitHub first, installed once per organization; garam records each installation under the organization;
  - **the scope lives in garam IAM:** a grant names which bot may use which installation with which scope, and garam's policy service decides each request as an AuthZEN evaluation. There is no Connection resource (comment 19791501);
  - **short narrowed tokens:** a bot's tool proxy at the place exchanges the bot's token by RFC 8693 for one installation and one scope, and garam mints the service's narrowest token, at most an hour long. For GitHub that is an installation token with `repositories` and `permissions` set. garam calls the service, never the place;
  - **a person's OAuth** is used only when a task acts for that person, and only on that person's grant (garam#1787 decides how a token carries who a bot acts for);
  - **an organization may bring its own app,** under the same grants and exchange;
  - **the apps' private keys are held in Transit,** and sign the apps' JWTs there.

  A bot declared at its place has no garam token, so it reaches tools by `secretRef` or `federated` only.
- **The issues it needs, not filed, in order** (garam's unless named):
  - B1. sauce-level: registering garam's official GitHub App under the `garamsh` organization, and later each other service's app. Creating an app and its key is a person's act at the service, once. sauce decides it when goal ⑤ starts (comment 19858505).
  - B2. The apps' private keys in Transit, signing the app JWTs there. Needs B1 and garam#2061.
  - B3. Installations: an organization installs garam's official GitHub App, and garam records the installation under the organization, with console pages. Needs B1.
  - B4. The grants: IAM actions and a Cedar policy shape for "this bot may use this installation with this scope", evaluated through AuthZEN. Needs B3.
  - B5. The external token exchange: RFC 8693 at garam's token endpoint, a bot's token in, a GitHub installation token narrowed by `repositories` and `permissions` out. Needs B2, B3, B4 and garam#2049.
  - B6. garam-bot: the tool proxy's `garam` mode, which exchanges and caches each token within its life and adds it to the MCP server's calls. Needs B5 and G6. It supersedes garam-bot#840.
  - B7. A person's grant on that person's behalf: GitHub user-to-server tokens, sealed in Transit and refreshed by garam. Needs B5 and garam#1787.
  - B8. An organization's own app, registered with its key placed into Transit. Needs B5.

### Repository layout

- **One repository per product** (sauce, comment 19857166; garam-bot#1205). What changes and releases together is one repository. What differs in access, public or private, or is installed by others on its own, is split. Each component inside has its own Go module and version tags, so it can be published or split off alone. Eventually all code is managed in codehub.

  | Repository | Holds |
  |---|---|
  | garam-bot | everything that runs bots without garam: the runtime, the CLI and `garam-bot daemon` (root module `github.com/garamsh/garam-bot`), the interfaces (`api/`, tags `api/vX.Y.Z`), the manager, the place server, the model gateway and the tool proxy (`operator/`, tags `operator/vX.Y.Z`, moved from garam-bot-operator by #1205), and the `garam-bot` chart. Until garam-bot#1369, also the cluster connector and interface 4 |
  | garam | the platform server, the console, cowork, the PC app (garam#2128), and garam's connectors of a cluster and of a PC or naru-host place as the module `connector/` (tags `connector/vX.Y.Z`, garam ADR-0196), each pinning a released `garam-bot/api`, after garam#2133 |
  | codehub | unchanged |
  | naru, mvmd | kept separate (sauce, comment 19996025): naru is the service of many hosts' Machines, mvmd one host's runtime, and they meet only at mvmd's versioned runtime API |
  | aurora | unchanged, private |
  | skills, convention-driven-project | unchanged: general-purpose, installed by others |
  | the products (qnt, knowno, neocity, murim-24, janggi12) | unchanged |

- **garam-bot is not merged into garam** (comment 19857166):
  - a bot must run without garam (ADR 0031), and the boundary is crossed only through versioned public interfaces;
  - garam is deployed to one cluster of ours, while garam-bot is installed in users' clusters and PCs, so it needs its own compatibility promise;
  - kept apart, it is easier to publish as open source.

  garam pins a released version of `garam-bot/api`, and a breaking change only comes with a new version.
- **garam-bot does not know garam** (sauce, comment 19996871; ADR 0051). Its code, specifications and documents name no garam URL, GRN, token, contract or API as a requirement. A controller, garam's connector or any other, reaches a Bot through interface 1, the place's controller binding, interface 6 and interface 11, the message source. There is no separate garam-bot-operator repository. The move, after goals 3 and 4, is garam-bot#1365 to #1369 and garam#2132 to #2134, in ADR 0051 §The order.
- **`cmd/sherlock` goes** (ADR 0040):
  - `sherlock agent` and the in-house loop are removed;
  - the workspace server, its operations and its MCP server move under `garam-bot workspace`;
  - the memory store stays as the candidate for the bot's memory.

  It follows #1205's module rename (G8).

### The PC daemon and the PC app

These are designed in goal ④ and built in goal ⑤ (sauce, comment 19857097; ADR 0039), for Linux only now (comment 19877383). macOS comes later, and this design keeps its place: a launchd service, a Mac's container provider and a signed, notarized package (garam-bot#1263).

- **Ownership** (sauce, comment 19996127, which changes comment 19857166's `app/`):
  - the daemon, the engine, is garam-bot's: `garam-bot daemon` in the root module, usable without garam, and knowing no garam (ADR 0051);
  - the place's connector with garam is garam's: `connector/cmd/host` in garam's connector module, a service beside the daemon that drives it through the local API (garam#2134);
  - the PC app, the screens, is garam's: a desktop app in the garam repository, changed with the web console (garam#2128);
  - garam-bot is not merged into garam (§Repository layout).
- **The app attaches only through public interfaces,** by two paths kept apart (comment 19996087):
  - the PC's own place: the daemon's versioned local API, interface 12 at `api/daemon/v1alpha1/` (ADR 0053), with a conformance suite as every interface has, served as HTTP and JSON over a Unix socket only the PC's user reaches, checked by the peer's uid (garam-bot#1234);
  - the whole garam account: garam's versioned public API, with the person's device-grant session, for every place and bot of the account.

  Someone without garam drives the daemon by the CLI or by their own client of the same local API.
- **Registration:**
  1. A person signs in to the PC app with the device grant.
  2. The app asks garam for a one-time token for a new PC place in the person's organization, and hands it to garam's connector of the place.
  3. The connector makes its key in the operating system's key store, or in an owner-only file, registers, and registers the `garam` controller binding with the daemon through the local API.

  The connector rotates its key itself, and the person never sees it.
- **Running several bots.** The daemon takes declarations through its local API, where garam's connector applies those garam placed, and reads the place's own from a directory of files. It runs all of them in one host child `garam-bot run`, which it serves interfaces 7 and 9, each Bot in a part with its own key, token and workspace from its providers (ADR 0047 decision 8):
  - container (Docker or Podman), or mvmd where the PC has KVM, on Linux;
  - container on a Mac.

  A Bot garam declared and placed runs with the token garam's connector exchanges (RFC 8693) and serves it by interface 6, and takes its messages by interface 11. A Bot declared in a file runs with no controller token. garam's connector reads the place's objects through the local API and reports them to garam as a cluster connector does.
- **The PC app,** through the local API, shows the place, its bots, their workspaces and their state, and follows them by its long poll. It hands garam's one-time token to garam's connector as a registration, which the connector claims once, and it starts and stops bots by the daemon's stop flag, which a controller's re-apply does not clear. A stop may wait for the task in hand. The app shows each bot's current and recent tasks from the daemon alone, never from garam (ADR 0053). It holds no bot's token, and it reports a daemon whose API release it does not support as unsupported.
- **Service and network.** The daemon runs as a systemd service under its own account (ADR 0039 item 5, [daemon-linux.md](../operations/daemon-linux.md)), opens no inbound port, and stops with the PC. A bot that must stay up belongs on a cluster or a naru-host place.
- **Costs left open.** A notarized macOS package needs an Apple Developer Program membership, decided when macOS starts (comment 19877383, garam-bot#1263).

### Goals ④ and ⑤

- **Goal ④ widens from a cluster to an execution place in the design, and builds the cluster** (sauce, comments 19856107 and 19857097; garam-bot-operator#436). Goal ④ builds no daemon core. In its first version the naru Machine provider runs inside the cluster connector on aurora, so goal ④ does not wait on a naru-host place. The PC, the naru-host place and the daemon are built in goal ⑤.
- **The issues, not filed, in order.** Letters are goal ④'s and numbers goal ⑤'s. An entry names the ones it waits for. Goal ④'s cluster connector issues are filed already: garam-bot-operator#439, #443, #444, #445, #446 and #450.
  - G1. Built (garam-bot#1209: #1274, #1275), but for the run against orch, which is pending. garam-bot: interface 3's naru Machine provider, run inside the cluster connector, passing the suite against naru's `machineapifake` and against orch. Needs garam-bot#1206, naru#409, and naru#378's orch serving the Machine API with Machines placed and naru-proxy, through which `Dial` reaches a Machine.
  - G2. Built (garam-bot#1210: #1276). garam-bot: the claude-code adapter of interface 2, in the workspace image. Needs garam-bot#1206 and the check of Claude Code's terms that interface 2's open questions name.
  - G3. Built at a cluster (garam-bot#1211: #1304, #1306, #1308, #1309, #1310, #1311, garam-bot-operator ADR 0100). garam-bot and garam: interface 5 `v1alpha1` and a model gateway at the place, billed by API with BYOK. The chart runs the gateway for the Pod workspaces; a naru Machine reaches a gateway its installer names. garam's `ai-gateway` is not built yet. Needs garam#2027's ai-gateway record for `ai.garam.sh`.
  - G4. garam: messages to a bot, by a long poll the bot's process opens with its token. Needs garam#2049.
  - G5. Built (garam-bot#1212: #1265). garam-bot: interface 3's Pod provider for a cluster. Needs garam-bot#1206.
  - G6. garam-bot: the tool proxy at the place, in the `secretRef` and `federated` modes. Needs garam-bot#1206.
  - G7. Built (garam-bot#1214: #1280). garam-bot: a wording release of interface 1, in which OWN-1's `cluster` names the place's own objects at every kind of place.
  - G8. Built (garam-bot#1215: #1278, #1279). garam-bot: ADR 0040's removal of `sherlock agent` and the move of `sherlock workspace` under `garam-bot`. Needs garam-bot#1205.
  - G9. Built (garam-bot#1216: #1282). garam-bot: the callers' suites of interfaces 2 and 3, their pending cases (CRED-1, VER-2) included, run against a reference caller in each suite's package, since no code in the repository calls a provider or an adapter yet. Needs G1 and G2.
  - G9b. garam-bot#1281: the bot's driver, the caller of interfaces 2 and 3 at the place. It runs G9's suites against its own code. Needs G9.
  - G10. End to end on aurora: a bot declared in garam runs through the cluster connector in a naru Machine, reached through naru-proxy, with the claude-code adapter, the gateway, its messages and a tool by `secretRef`, and a cluster-declared bot shows in garam. Needs G1 to G6, G9b, garam-bot-operator#443 to #446, and garam#2049.
  - 5.1. garam: a place record for every kind of place (cluster, PC, naru-host place), widening garam ADR-0184's cluster record, and a registration token minted for a PC or a naru-host place.
  - 5.2. garam-bot, or garam's `lib/cluster-connection/` once garam#2133 has moved it: `cluster-connection/v1alpha2/`, the protocol widened to a place: its kind, one namespace and no claim for a PC or a naru-host place, with its reference server. It carries `v1alpha1`'s REP-10 and REP-11 (ADR 0046). After #1205 moves `v1alpha1`.
  - 5.3. garam: serve `v1alpha2` beside `v1alpha1`, and answer the availability of every place's bots as garam#2129 does a cluster's. Needs 5.1 and 5.2.
  - 5.4. garam-bot: `garam-bot daemon`'s core, with no garam: declarations from files and the local API, one host child `garam-bot run` for its Bots, served interfaces 7 and 9, the controller bindings, and each Bot's `Available` condition from its reports (ADR 0046, ADR 0047, ADR 0051). Needs garam-bot#1350 and garam-bot#1367. Built so far: interface 12 served on the socket, declarations from files and the local API, the stop flag, activity, the stop after the current task and persistence, interface 9's server over loopback TLS, the one host child, and interface 7's server to that child over a container provider (garam-bot#1231). Not built: interface 6's server, the mvmd provider's linking, the deletion of a gone Bot's workspaces (garam-bot#1439), and the model gateway and tool proxy at the place. garam's side, registration, key custody and rotation, the declaration feed, reports and the bot-token exchange, is garam#2134, which passes interface 4's client suite against 5.2's reference server, then runs against 5.3, and needs 5.1, 5.2, 5.8 and garam#2049.
  - 5.5. garam-bot: the naru-host place: the daemon beside the fleet with the naru Machine provider, as a naru caller (naru#409). Needs 5.4 and G1.
  - 5.6. garam-bot: the container provider (Docker and Podman on Linux) and the mvmd provider. A Mac's container engine is later (garam-bot#1263). Needs garam-bot#1206.
  - 5.7. garam: the PC app's toolkit and packaging decided (a garam ADR), and the app scaffolded in the garam repository (garam#2128).
  - 5.8. garam-bot: the daemon's local API, versioned under `api/` with its conformance suite, served on the local socket (garam-bot#1234); garam: the PC app's device sign-in and registration through it (garam#2128), and the Linux key store of garam's host connector (garam#2134). Needs 5.4 and 5.7.
  - 5.9. garam-bot: the daemon as a systemd service, with packages for Linux (garam-bot#1234). Needs 5.4. A launchd service and a macOS package are later (garam-bot#1263).
  - 5.10. garam-bot: the codex adapter of interface 2, the ACP bridge run with codex-acp (ADR 0048, garam-bot#1235). Needs garam-bot#1206 and the check of Codex's terms.
  - 5.11. End to end: a bot declared in garam runs on a naru-host place and on a Linux PC, shown in the PC app. Needs 5.3, 5.5, 5.6, 5.8 and 5.9.

### What exists and what is to build

| Repository | Exists | To build |
|---|---|---|
| garam | Connected-cluster records (garam#2045) and their registration, `private_key_jwt` exchange and rotation (garam#2046), ADR-0184 to ADR-0186. Declarations long-polled (garam#2048, ADR-0187). Reports kept as untrusted display data (garam#2050, ADR-0188). The bot-token mint as RFC 8693 (garam#2049, PR garam#2077) and its DPoP binding (garam#2078, ADR-0191), at garam `371af83ebcc3a3af033929578e0b12abf54ed872`. OIDC with PKCE, the CLI's device grant (ADR-0120), the OIDC issuer (ADR-0141), Transit for message keys (ADR-0104) | The cluster-connection server suite in CI (garam#2047). After goals 3 and 4: interface 11 and each message's result (garam#2132), the connector module and interface 4 imported from garam-bot (garam#2133, ADR-0196), and the PC and naru-host connector (garam#2134). The bot's identity under IAM (garam#2027). garam declares and never calls naru (garam#2042). The vendored cluster-connection specification re-pinned to `api/cluster-connection/v1alpha1/` after #1205, deciding there whether ADR-0186 needs a successor (#1205's consumers). Messages to a bot (G4). Place records (5.1, 5.3). The PC app (5.7, 5.8, garam#2128). Bot availability and the mailbox's bound (ADR 0046 of garam-bot, garam#2129, garam#2130). A2A for its bots and a bot's result of each message, after goal ④ (ADR 0049 of garam-bot, garam#2131). The broker (B2 to B5, B7, B8). Keys (garam#2061) |
| garam-bot's `operator/`, moved from garam-bot-operator (#1205) | The connector's registration, key custody and rotation (garam-bot-operator#449, ADR 0088, ADR 0093). Declarations applied with one owner per object (garam-bot-operator#452). Reports (garam-bot-operator#454). The cluster-connection interface and its reference server (ADR 0092, garam-bot-operator#447), now in `api/` (#1205). Conformance suites and the rotation period as a flag (garam-bot-operator#439, ADR 0094). Bot tokens by interface 6 (garam-bot#1255, operator ADR 0097) | The Bot reconciler (garam-bot-operator#444). The chart (garam-bot-operator#445). End to end (garam-bot-operator#446). Registering again (garam-bot-operator#450). The manager and the control service through the connector (garam-bot#1207). After goals 3 and 4: the manager onto the controller bindings (garam-bot#1367), the split into the place server and a garam connector tree (garam-bot#1368, operator ADR 0107), and that tree's removal (garam-bot#1369) |
| garam-bot | Interface 1 (ADR 0032). The runtime that runs one Bot (ADR 0033). Interfaces 2 and 3 with reference implementations (garam-bot#1206, ADR 0034, ADR 0035). The module rename and the operator's move (#1205). Interface 6 and the runtime's bot token from its connector (garam-bot#1255, ADR 0042). The manager's Bot reconciler, one StatefulSet of one per Bot (garam-bot#1254, garam-bot-operator ADR 0098). The naru Machine provider, `pkg/naruworkspace`, run in the cluster connector where its chart turns it on, passing interface 3's suite against naru's `machineapifake` (G1, garam-bot#1209; the run against orch is pending). The Pod provider (G5, #1265). The claude-code adapter and its image (G2, #1276). The removal of `sherlock agent` and the move of `sherlock workspace` (G8, #1278, #1279). Interface 1's wording release (G7, #1280). The callers' suites of interfaces 2 and 3, against a reference caller (G9, garam-bot#1216, #1282). Interface 5 `v1alpha1` with its reference gateway, the cluster's model gateway in the connector chart, and the connector's issuer of its tokens (G3, garam-bot#1211, ADR 0044, garam-bot-operator ADR 0100). One process hosting several Bots of one namespace from a directory, each in a part of its own (ADR 0047, garam-bot#1355) | The naru Machine provider's run against orch (G1). The codex adapter, the ACP bridge (5.10, ADR 0048). The tool proxy (G6, B6). Interface 7 and the bot's driver: the connector serving the workspaces and `garam-bot run` as interface 2's caller (ADR 0043, G9b, garam-bot#1281). Interface 4 `v1alpha2` (5.2). The daemon's host child, served interfaces 7 and 9, and each Bot's `Available` from its reports (5.4; interface 12 served, declarations, the stop flag and persistence are built, garam-bot#1231), and the naru-host place (5.5). The other providers (5.6). The daemon's local API, specified as interface 12 (ADR 0053), and its Go types, reference server and suites, and its Linux package (5.8, 5.9). Availability: the status file and the probe, the interface releases, and the cluster's condition (ADR 0046, garam-bot#1350, #1351, #1352). One process hosting several Bots: its Bots from interface 9 with the releases of interfaces 6 and 7, and the BotPool's hosts (ADR 0047, garam-bot#1356, #1357). A2A after goal ④: interface 10, `garam-bot a2a` and the host's results (ADR 0049, garam-bot#1359). A Workspace served on its own, with its `Ready` condition and a `ref` attachment (ADR 0050, garam-bot#1361), and the agent-sandbox provider (garam-bot#1362). Interface 3's wire, its reference out-of-process provider and the suite over it (ADR 0052, garam-bot#1335), then the place server and the daemon taking endpoints. Keys (garam-bot#1207). After goals 3 and 4: interface 11, the message source (garam-bot#1365), the seams' releases of interfaces 1 and 5 to 10 (garam-bot#1366), the runtime onto the controller bindings (garam-bot#1367), and interface 4's removal (garam-bot#1369, ADR 0051) |
| naru | The Machine API's types, client, conformance test and in-memory implementation (`lib/machineapi`, ADR 0108). orch serving the Machine API on its listener, with its records and each caller's event log, and no Machine placed (naru#381). The caller certificate (signer `POST /v1/caller`) | Placement, moves, exec and files, and the proxy (goal naru#378). Callers registering themselves (naru#409), with `machines.md` §The first user, which still names garam as the caller, rewritten. Keys (naru#412) |
| mvmd | One host's Machines behind the runtime API `v1alpha2` (gRPC on a Unix socket), with exec, files and disk snapshots | Nothing for this design beyond what naru#378 takes. The mvmd provider (5.6) is garam-bot's |
| codehub | A service principal in garam (garam `docs/architecture/machine-identity.md` §codehub's principal), AuthZEN with `private_key_jwt`, and a registry token issuer | Keys (codehub#327) |
| aurora | Transit keys, PKI, cert-manager issuers and a trust bundle built ahead of the switch (aurora ADR 0037, aurora#862) | The registry's Transit key, the Transit roles, and the switch (aurora#864) |

### Auth inventory

Every issued PEM, hand-made certificate, hand-made key and signing key shared across purposes found in the seven code bases. Names only.

**Method.** At each repository's revision above, the following were read, and no secret was:
- **garam:** `deploy/charts/`, `deploy/local/`, and `docs/architecture/deployment-contract.md` and `machine-identity.md`;
- **garam-bot-operator:** `deploy/charts/` and `docs/architecture/configuration.md` and `connector.md`;
- **naru:** `docs/architecture/signer.md`, `orch.md`, `machines.md` and `proxy.md`;
- **codehub:** `docs/guide/deployment.md` and `docs/architecture/registry.md`;
- **aurora:** `docs/architecture/secrets.md` and `tls.md`, `platform/openbao/`, and its ADR 0037;
- **garam-bot:** this repository's `deploy/local/` and `docs/architecture/`;
- **shell key generation:** `grep -rln "openssl genpkey\|openssl req\|openssl rand"` over every `*.sh` in each repository, and in this repository `openssl x509` as well. Every script it matched has a row.

A key made in code from a template that names it in no document or script is outside what this method reaches.

| Repository | Item | Where | Kind | Target | Removed by |
|---|---|---|---|---|---|
| garam | key-encryption key, `GARAM_CA_KEY_FILE` | `deploy/charts/cluster/key-material.sh` makes it; aurora's `garam/kek/aurora` in AWS Secrets Manager | made by a shell script | Transit `garam-kek` | garam#2061, aurora#864 |
| garam | machine listener's TLS pair and `server-root.pem`, the root's key kept offline | `key-material.sh`, 365 days; aurora's `garam/{machine-tls,server-root}/aurora` | hand-made certificates | cert-manager's `openbao-garam-machine` under `pki_garam_machine` | garam#2061, aurora#864 |
| garam | policy service's TLS pair, self-signed, and `garam-policy-ca` | `key-material.sh`; aurora's `garam/{policy-tls,policy-ca}/aurora` | hand-made certificate | cert-manager's `openbao-internal` under `pki_int` | garam#2061, aurora#864 |
| garam | `GARAM_POLICY_SIGNING_KEY_FILE` and its `jwks.json` | `key-material.sh`; aurora's `garam/{signing-key,policy-jwks}/aurora` | shared across purposes (the policy feed and the OIDC issuer) and made by a shell script | Transit `garam-policy-feed` and `garam-issuer`, rotated, JWKS | garam#2061 |
| garam | message signing keys | sealed under the KEK in garam's database (ADR-0101); Transit is optional and off in aurora | key sealed under a hand-made KEK | Transit `garam-message` only | garam#2061, aurora#864 |
| garam | operator identities, an issued PEM each | garam ADR-0102, `operators.md` §Issued PEM identity | issued PEM | none: the connector's token (RFC 8693) | garam#2061, garam-bot#1207 |
| garam (cowork) | `COWORK_DEPLOYMENT_KEY_FILE` | aurora's `aurora/signing-key/cowork-deployment-key`, made and piped by hand | hand-made key | Transit `cowork-deployment`, JWKS | garam#2061, aurora#864 |
| garam | `GARAM_IDENTITY_SERVICE_KEYS_FILE`, public keys | placed by hand; aurora's committed `garam-service-keys` | hand-placed trust | each service's JWKS URL | garam#2061, aurora#864 |
| garam | `deploy/local/{machine-material,policy-keys,policy-tls,cowork-keys,codehub-e2e-keys}.sh`, `deploy/local/minikube/{machine,policy}-key-material.sh` | `deploy/local/` | shell key generation | an OpenBao dev server and cert-manager, or material in memory | garam#2061 |
| garam | `tooling/codehub-e2e.sh`, `tooling/cowork-image-e2e.sh` | `tooling/` | shell key generation in test fixtures | material in memory | garam#2061 |
| garam | the earlier per-organization CA keys, sealed under the KEK | the `certificate_authorities` rows (ADR-0118) | hand-made keys | dropped | garam#1630 |
| garam | naru `caller` pair named `garam` | naru `docs/architecture/machines.md` §The first user: "garam holds a `caller` pair named `garam` in AWS Secrets Manager", replaced by naru#378's comment of 2026-11-24T12:39:34Z | issued certificate, by hand | none: garam does not call naru | naru#409, garam#2042 |
| garam-bot | the in-house agent gateway's CA, server and client certificates | `deploy/local/README.md` §Certificates, `openssl` | hand-made certificates | none: `sherlock agent` is removed | ADR 0040, garam-bot#1207 |
| garam-bot | trusted issuers' `keys-ca-file`, pinning garam's server root | `internal/config/issuers.go` | pin of a hand-made root | none: removed with the gateway | ADR 0040, garam-bot#1207 |
| garam-bot | `deploy/local/smoke.sh`, by `openssl req` and `openssl x509 -CA` | `deploy/local/` | shell key generation in a test fixture | material in memory, or none once the gateway goes | garam-bot#1207 |
| garam-bot-operator | the connector's `--garam-root-file`, the root garam's certificate chains to (T-2) | `configuration.md`; ADR 0088's decision "Registration is one call that spends a one-time token" verifies garam against "the server root the chart was given" | hand-placed trust root | the `aurora-internal-ca` bundle, or a public CA | garam-bot#1207, aurora#864 |
| garam-bot-operator | the manager's `--garam-private-key-file` and its client id, token URL and trust files | aurora's `garam-agent-operator-system/garam-credential`, placed by hand; the flags are removed (operator ADR 0102) | issued PEM | none: removed with the manager's garam identity | garam-bot#1207, garam-bot#1330, aurora#864 |
| garam-bot-operator | the control service's `--operator-private-key-file` and `--garam-server-root-file` | removed with the control service (operator ADR 0102) | issued PEM, pin of a hand-made root | none: removed | garam-bot#1207, garam-bot#1330 |
| garam-bot-operator | the control service's serving pair, and `garam-agent-operator-control-root` | aurora `tls.md`: a five-year cert-manager root with `rotationPolicy: Never`; the control service is removed (operator ADR 0102) | a root that never rotates | none: aurora removes it with the control service | garam-bot#1207, garam-bot#1330, aurora#864 |
| garam-bot-operator | the gaon chart's operator PEM, gaon client certificate and control root | `deploy/charts/garam-agent-operator-gaon/`, removed with the chart (operator ADR 0096) | issued PEM, hand-made certificates | none: removed with the chart | garam-bot#1207 |
| garam-bot-operator | `tests/gaon/guest-image.sh`, `tests/pairrun/pair-run.sh` | `tests/`, removed with the gaon operator (operator ADR 0096) | shell key generation in test fixtures | none: removed | garam-bot#1207 |
| naru | host, operator and orch authorities (ECDSA P-256, ten years) and the revocation key | files in the signer's directory (`signer.md`) | CA keys on disk | KMS signing | naru#412 |
| naru | root's person file and each operator's key | `naructl operator request`, `naructl operator person` | hand-made keys | KMS, or the reason recorded | naru#412 |
| naru | the recovery key | made outside the signer, kept by a person | emergency key | stays offline on USB (comment 19858505) | — |
| naru | host certificates, a year with no renewal | `naructl signer rotate-host`, run by a person | renewed by hand | renewed by `naru-hostd` | naru#412 |
| naru | `caller` certificates, 90 days | `naructl caller credential` | issued by hand | registration and self-renewal | naru#409 |
| naru | `*.m.garam.sh` certificate | a file; `proxy.md`: "DNS-01 issuance needs a DNS provider's credential, which is not granted" | hand-placed certificate | ACME DNS-01 with a Cloudflare token limited to the `m.garam.sh` zone's DNS, issued at the registration step (comment 19858505) | naru#412 |
| naru | enrollment keys, up to 365 days | `orch.md` §Enrollment | long-lived registration secret | one-time, a day at most | naru#412 |
| codehub | `CODEHUB_AUTHZEN_KEY_FILE` | aurora's `aurora/signing-key/codehub-authzen-key` | hand-made key | Transit `codehub-authzen`, JWKS | codehub#327, aurora#864 |
| codehub | `CODEHUB_REGISTRY_KEY_FILE` and its derived JWKS | aurora's `aurora/signing-key/codehub-registry-signing` | hand-made signing key | a Transit key, rotated, JWKS; aurora ADR 0037 declares none for it | codehub#327, aurora#864 |
| codehub | `CODEHUB_AUTHZEN_CLIENT_SECRET`, the runner's `--client-secret-env` | `docs/guide/deployment.md` | shared secrets | `private_key_jwt`, registration | codehub#327 |
| codehub | `deploy/helm/tests/kind-faults.sh`, `dev/gaon/run.sh` | `deploy/helm/tests/`, `dev/gaon/` | shell key generation in test fixtures | material in memory | codehub#327 |
| aurora | `openbao-root`, five years, `rotationPolicy: Never` | `kubernetes/applications/openbao.yaml` | a root that never rotates | rotating, or the reason recorded | aurora#864 |
| aurora | the PKI root (twenty years) and its intermediates `pki_garam_machine` (ten years) and `pki_int` (five years) | `platform/openbao/pki.tf`, aurora ADR 0037 | certificates re-signed by a person's plan, not rotated; the first is due in 2031 | re-signed on a schedule, or the reason recorded | aurora#864 |
| aurora | the committed `garam-service-keys` | `kubernetes/components/garam/service-keys.yaml`, replaced by hand with each key | hand-placed trust | rendered from Transit, or each service's JWKS URL | aurora#864, garam#2061 |
| aurora | `garam-trust` in `cowork` and `codehub` | rendered from the policy CA's and the server root's certificates in KV | hand-placed trust | trust-manager's `aurora-internal-ca` | aurora#864 |
| aurora | the Transit key `aurora-garam-machine`, with the `garam-machine` role and policy | `platform/openbao/garam-machine.tf` | declared, read by nothing | used by garam, or removed (aurora `secrets.md`'s open question) | aurora#864 |
| aurora | the Transit keys `garam-kek`, `garam-issuer`, `garam-policy-feed`, `garam-message`, `codehub-authzen`, `cowork-deployment` | `platform/openbao/transit.tf`, aurora ADR 0037 | built, read by nothing until the switch | read by their consumers through roles from the PM's map | aurora#864 |
| aurora | RustFS's pairs `aurora/rustfs/user/root`, `codehub/rustfs/user/codehub`, `qnt/rustfs/user/qnt-github-actions` | OpenBao KV, each pair made by a person (aurora `secrets.md` §RustFS's credentials) | hand-made credentials | generated in place and rotated | aurora#864 |
| aurora | OpenBao's unseal and recovery output | sauce's USB, `clusters/aurora/openbao-init.txt` | emergency keys | stay offline on USB (comment 19858505) | — |
| aurora | `aurora/github/token/aurora-argocd`, `aurora/proxmox/api-token/infra`, `aurora/cloudflare/token/aurora-cert-manager`, `garam-bot/minimax/api-key/garam`, `garam/google/oauth-client/console-dev` | AWS Secrets Manager and OpenBao | external service tokens | stay, handled by people | — |

- **sauce-level items, listed and not filed:**
  - the KMS root's key policy, which names who may sign and decrypt with it;
  - issuing naru's Cloudflare DNS token at the registration step (comment 19858505);
  - registering garam's official app with GitHub, and later with each other service (B1), decided when goal ⑤ starts (comment 19858505);
  - the Apple Developer membership, decided when macOS starts (comment 19877383, garam-bot#1263).

## Rationale

- ADR 0031: the bot is the unit, an agent is its harness, and garam is optional.
- ADR 0032: interface 1, one schema for a file and a CRD.
- ADR 0034: why the workspace provider is a Go driver interface, and why a naru Machine is its first production implementation.
- ADR 0035: why the agent interface is an HTTP protocol through `Dial`, and why tools are MCP servers outside the workspace.
- ADR 0036: why a bot is declared anywhere and managed in garam, why one connector per place, and why only pull.
- ADR 0037: why OAuth and OIDC standards, why one signing key per purpose, why no key is made by hand, and why recovery keys stay offline.
- ADR 0038: why garam brokers external apps through one official app per service, with grants in IAM.
- ADR 0039: why one daemon is the engine of a PC and a naru-host place, why the PC app only shows and drives it, and why the app is garam's and attaches only through the daemon's local API and garam's public API.
- ADR 0040: why `cmd/sherlock` goes, and what moves under `garam-bot`.
- ADR 0043: why a bot's process drives its workspace through its connector, which holds the providers' rights, rather than linking a provider.
- ADR 0046: why availability is interface 1's condition carried by reports, why garam ages it by its own clock, and why messages wait in the mailbox and the inbox as they are.
- ADR 0047: why one process hosts several Bots of one namespace, each in a part with its own key, workspace, status and availability, and why a BotPool's Pods and the daemon's one child are such hosts.
- ADR 0048: why interface 2 is not ACP, and why an adapter in the workspace bridges any ACP agent to it.
- ADR 0049: why A2A is served where a bot's messages already arrive, by garam for its bots and by `garam-bot a2a` without garam.
- ADR 0050: why a Workspace is served on its own, without a Bot, and why agent-sandbox is a provider of interface 3 rather than interface 1's kind.
- ADR 0051: why garam-bot knows no garam, which seams a controller reaches a Bot through, why interface 4 moves to garam, and why the move copies rather than carries history.
- ADR 0052: why interface 3 has a wire beside its Go driver, why gRPC on a Unix socket, and why a place reaches a provider at an endpoint it is configured with rather than one it discovers or launches.
- ADR 0053: why the daemon's local API is HTTP and JSON on a Unix socket guarded by the peer's uid, why a registration hands over a token once, why a person's stop is the daemon's flag, and why the place credential's key lives in memory.
- garam-bot-operator ADR 0087 to ADR 0093 and garam ADR-0184 to ADR-0188: the cluster's connector and registration, which this design widens to every place.

## Open questions

- **A place-declared bot's identity.** Whether a bot declared at its place gets a garam identity is open with garam: garam#2049 leaves it out of scope, and garam-bot-operator `connector.md` keeps it open. Until garam decides, such a bot has no garam token, no messages from garam and no `garam` tool mode.
- **Who presents garam's bound tool tokens.** The bot's process itself, or the place's tool proxy asking it to sign each proof, is settled with B6. G6's proxy answers the `garam` mode `unsupported` and holds no garam key (ADR 0045). The key does not leave the bot's process either way. A place's model gateway presents none: it issues its own token (ADR 0044).
- **The bot's memory.** Whether the memory store ADR 0040 keeps becomes the bot-memory interface, and where it lives at each place, is not decided.
- **Density.** How many bots and workspaces a PC, a naru-host place and a cluster pod run is not measured (interface 2's open questions). ADR 0047 lets one host run up to `maxBotsPerPod`, and its signs say when that bound is wrong.
