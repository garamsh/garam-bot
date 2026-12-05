# Workspace access v1alpha1 conformance

The tests an implementation of `README.md`'s server must pass, each named and mapped to the requirements it holds. KEY-1, AUTH-2, WS-3's wait, TOK-2, TRUST-2, REN-1 and VER-2 are the client's, held by the client suite below; DIAL-2 is the client's too, and `internal/bot`'s driver test holds it against `agentfake`, since it needs interface 2's adapter. CRED-2's binding to a place's own workload, PIN-1's binding cache and BOT-1's resolution from what a place runs need a place that runs workloads; the fixture models them, and the connector's tests hold them for the cluster.

## The suite

The suite reaches a server only through the protocol and the fixture below, never through its internals. It is `conformance/server/` beside this file, a Go test behind the build tag `conformance`.

- `CONFORMANCE_BASE_URL` is the server's base URL, `CONFORMANCE_TRUST_FILE` a PEM file of the certificates it is trusted by (T-1), and `CONFORMANCE_FIXTURE` the fixture command, split on white space.
- `go test -tags=conformance ./workspace-access/v1alpha1/conformance/server/` runs it from `api/`. `make conformance-workspace-access`, a stage of `make ci`, runs it against the reference server and the daemon's server (§The daemon's harness).
- **The cluster's connector** is to run it with the end-to-end suite on kind (garam-bot#1252).
- **The cases run one after another**, each with bots, instances and processes of its own. The idle case runs last, because it moves the server's clock past every open dial's idle time.
- **The server's own choices** are read from the fixture, never assumed: its limits from `limits`, its dial cap put back from what `max-dials` replaced, and its deletion of a gone bot's workspaces by `remove` and `remake`, which return once it is done.

### The fixture

Each subcommand exits 0 and prints its answer as one JSON object, or exits non-zero and prints why.

- **What a fixture cannot model.** A fixture that cannot do a subcommand at its place prints `{"cannotModel": <why>}` and exits 0. The case that asked skips with that reason, and assumes nothing in its place.

| Subcommand | Does | Prints |
|---|---|---|
| `bot <namespace> <name> [--attachment <a>]... [--unsupported <a>]... [--tool <t>]... [--federated-tool <t>=<audience>]... [--unavailable-tool <t>]...` | Places a bot with the attachments the server serves, those it cannot serve, and the tools it may use: a federated tool's token obtained by exchange of the bot's token for its audience, and a tool the bot declares that the place holds unavailable. A bot of the same name is replaced. | `namespace`, `name`, `uid` |
| `remake <namespace> <name>` | Deletes the bot and makes it again under its name, with a new identity. The earlier bot's instances may run on. It returns once the place has deleted the earlier bot's workspaces, past whatever grace the place gives. | `uid` |
| `remove <namespace> <name>` | Deletes the bot. It returns once the place has deleted the bot's workspaces, as `remake` does. | `{}` |
| `instance <namespace> <name>`, `instance --no-bot`, `instance --host <namespace>` | Starts a workload instance of the bot, a workload that runs no bot, or a host of Bots of the namespace (interface 9). | `instance` |
| `assign <instance> <name>`, `unassign <instance> <name>` | Assigns a bot of the host's namespace to the host instance, as interface 9's place does, or takes it from the host (BOT-2). | `{}` |
| `restart <instance>` | Restarts the instance's container, so it is a new instance under the same credential's name (PIN-1). | `instance` |
| `end <instance>` | Ends the instance. | `instance` |
| `credential <instance> [--audience <audience>[,<audience>]...] [--expired] [--lifetime <duration>] [--before-start] [--no-iat]` | Issues the place's credential naming the instance, as the place issues one. `--expired` is issued after the server started and expired since; `--before-start` is issued before the server started and alive; `--no-iat` carries no `iat`. | `credential` |
| `workspace <uid> <attachment> --stopped\|--failed\|--pending\|--deleting\|--running` | Moves the bot's workspace behind the server. | `{}` |
| `seed <uid> <attachment> <path> <content>` | Writes a file on the workspace's data volume, under interface 3's `DataPath`, as the bot's work there does, so what a stop and a recovery keep is checked. | `{}` |
| `file <uid> <attachment> <path>` | Reads what the workspace holds at a path, so a write is checked without interface 7 reading. | `exists`, `content` in base64, `link` |
| `link <uid> <attachment> <path> <target>` | Plants a link at a path, as code in the workspace can. The path may be a directory of a later write's path. | `link` |
| `exists <uid> <attachment>` | Whether the place holds the bot's workspace. | `exists` |
| `issuer --on\|--off` | Gives the place an issuer of session tokens, or takes it away. | `{}` |
| `max-dials <n>` | Sets the server's cap on open dials (DIAL-3). | `previous`, the cap it replaced |
| `clock --advance <duration>` | Moves the server's clock for idle dials (DIAL-3) and for proofs' `iat` and `jti` (PROOF-1). A credential's times stay the place's. | `{}` |
| `limits` | The server's limits: each bot's and each instance's burst, and the seconds each takes to give one call back (LIMIT-1, LIMIT-2). | `botBurst`, `botEverySeconds`, `instanceBurst`, `instanceEverySeconds` |

Each workspace's interface 2 port echoes what it is sent, so a dial's bytes are checked.

### The connector's harness

`operator/test/workspaceaccess` serves the connector's `internal/workspaceaccess` over stand-ins for kube-apiserver's keys and Pods, the watched namespaces' Bots and claims, and `workspacefake` as the Pod provider, and is its fixture. `make -C operator conformance-workspace-access` runs the suite against it in the operator's `make ci`. It is built under the `e2e` tag for the test hooks `max-dials` and `limits` read, and no release carries it.

- **What it models.** It signs each credential with a key the service trusts as the API server's, so `credential`'s flags are its own. Its provider decorates `workspacefake` with the phases `workspace` sets, an incarnation still deleting, and links that a write follows none of. `clock --advance` moves the service's clock. Its tool issuer answers the tools each `bot` declares as the Bot's tool catalog would, `--unavailable-tool` absent and `--federated-tool` with its audience, and the root of a tool proxy as each tool's trust. It answers `cannotModel` to `instance --host`, `assign` and `unassign`: the connector serves no host of Bots until garam-bot#1357.
- **The sweep.** `remove` and `remake` run the connector's deletion sweep twice through a test hook, the second pass with the sweep's clock past its grace, and return once it has deleted the earlier Bot's workspaces. The sweep reads its Bots from the fixture's map, as a live `GET` of the API server would answer. `exists` reads the provider.
- **What it leaves to the cluster.** CRED-2's binding to a Pod the Bot's StatefulSet controls, and BOT-1's resolution from it, are read by `internal/workspaceaccess/kube`, which the harness stands in for. Its tests and the suite on kind hold them.

### The daemon's harness

`cmd/garam-bot`'s test binary, run as `access-fixture`, serves `internal/daemon`'s server over its own service and `workspacefake`, and is its fixture. `make conformance-workspace-access-production`, part of `make conformance-workspace-access`, runs the suite against it.

- **What it models.** A daemon's one workload is its host child, so the fixture models the workloads the suite makes over places of one daemon's service each. It answers `cannotModel` to the tool flags and to `issuer --on`: the daemon has no tool proxy and issues no session token.
- **What it skips.** The last check of `BOT-1/a bot made again under its name`, that the old bot's workspace is gone, and `WS-1/a workspace whose bot is gone` need the deletion sweep, which the daemon does not have (garam-bot#1439).

### A cluster's fixture

The connector's fixture on kind (garam-bot#1252) reaches what kube-apiserver and the connector cannot do on request through test hooks built under the `e2e` tag, as ADR 0099 builds the stub issuer. Each is expected, and where one is not built the subcommand answers `cannotModel`:

- `credential --before-start`, `--expired` and `--no-iat`: a TokenRequest neither backdates a token nor issues one with less than 10 minutes to live, so the fixture signs these with a key the connector's test build trusts beside the cluster's.
- `clock --advance`: a clock the connector's test build takes from the fixture.
- `max-dials`, `issuer` and `limits`: the connector's flags, read and set through its test build.
- `workspace --failed`, `--pending` and `--deleting`: a provider of the connector's test build that the fixture moves.
- `remove` and `remake`: the fixture deletes the Bot, then advances the sweep's clock past its grace and waits for the deletion.

## Requirements and their tests

- **Not caught by design.** `TRUST-1/a tool's trust, where answered, …` skips where the server answers no tool trust, as TRUST-1 allows ("MAY be absent"), so a server that drops the member skips the case and does not fail it. A server whose fixture answers `cannotModel` for `--federated-tool` or `--unavailable-tool` skips the cases that place such a tool.
- **Pending.** `WS-1/a bot whose tools the place holds no view of yet waits, …` always skips: no subcommand withholds the place's view of a bot's tools, so the suite does not check the wait of WS-1, WS-2 and TOK-1, and the connector's tests hold it.

Each case is a subtest of `TestServer`.

| Requirement | Tests |
|---|---|
| T-1 | `T-1/the server serves TLS 1.3 and refuses an older handshake` |
| T-2 | `T-2/a request member the server does not know is refused` |
| T-3 | Every case: a refusal, a dial's among them, must be `ErrorBody` with a code of `Codes`. A panic answered 503 is the reference's `TestRecovering_AnswersAPanicWith503`, and the connector's tests' |
| CRED-1, CRED-2 | `CRED-2/a missing, expired, foreign, two-audience, long, pre-start or iat-less credential is refused`, `CRED-2/a credential of an instance that ended is refused`, `CRED-2/a credential is reused while it lives` |
| PROOF-1 | `PROOF-1/a proof that is missing, repeated, unverified, of another typ, or for another method, URL, origin or credential is refused`, `PROOF-1/a proof within 60 seconds of the clock is taken and one past it is refused`, `PROOF-1/a seen jti is refused`, `PROOF-1/a jti seen 90 seconds ago is refused while its proof is within the window`. Every case reads each 401's challenge, its code and `algs` |
| PIN-1 | `PIN-1/a second key for one instance is refused with invalid_key`, `PIN-1/a restarted instance pins its new key`, `PIN-1/a new instance of the bot pins its own key`, `PIN-1/a host pins a key for each of its bots`. Dropping a gone instance's pin changes no answer, since a restart or a new instance is a new instance, so it is the connector's tests', and `internal/daemon`'s for the daemon |
| BOT-1 | `BOT-1/a workload that runs no bot is unknown`, `BOT-1/an attachment of another bot is not found`, `BOT-1/a bot made again under its name reaches a new workspace and not the old`, `BOT-1/an instance of the bot's earlier incarnation reaches nothing` |
| BOT-2 | `BOT-2/a host's request naming a bot assigned to it reaches that bot's workspace`, `BOT-2/a host's request naming no bot, or one not assigned to it, is unknown_bot`, `BOT-2/a single bot's credential naming another bot in Garam-Bot is unknown_bot`, and the host's cases of PIN-1, DIAL-4 and LIMIT-2. The second names a bot never assigned, one unassigned, one made again since it was assigned, one the place holds none of, and the header given twice. DIAL-3's bound for each bot of a host is read by review: the suite holds DIAL-3's bound for one instance. A fixture that cannot model a host skips them all, as the connector's harness does until garam-bot#1357 |
| WS-1 | `WS-1/acquire is idempotent and answers the workspace's state`, `WS-1/a tool the place obtains by exchange names its audience`, `WS-1/a tool the place holds unavailable is absent, and session tokens wait on none`, which places a tool the fixture holds unavailable and a federated tool of the server's own audience, `WS-1/a bot whose tools the place holds no view of yet waits, its workspace and its session tokens alike`, which is pending and skips, `WS-1/acquire starts a stopped workspace and recovers a failed one with its data`, `WS-1/a token file is gone after a stop or a recovery, and is written again`, `WS-1/an attachment the server cannot serve is unsupported`, `WS-1/a workspace still deleting is answered deleting`, `WS-1/a workspace whose bot is gone is deleted, and one whose bot lives is not` |
| WS-2 | `WS-2/a read before acquire is not found`, `WS-2/a read takes nothing from the bot's limit` |
| WS-3 | `WS-3/a pending workspace is answered with Retry-After` |
| FILE-1 | `FILE-1/files under the token directory are written whole and in order`, `FILE-1/the token directory itself, a sibling, a dot-dot and an unclean path are refused and nothing is written`, `FILE-1/a link at the final component is replaced, not followed`, `FILE-1/a link at an inner component is not followed, and the files before it stay written`, `FILE-1/a write of 17 files or of none is refused and nothing is written`, `FILE-1/content above 64 KiB in all is refused`, `FILE-1/a workspace not running is answered not_running`. `TestCheckTokenPath_FILE1` holds the path rule. A failure of the provider's `WriteFile` partway through is the connector's tests' |
| DIAL-1 | `DIAL-1/a dial reaches the adapter's port and passes bytes unchanged`, `DIAL-1/another upgrade token is refused`, `DIAL-1/a workspace not running is answered not_running`. Every dial offers `http/1.1` alone and reads the 101's headers |
| DIAL-3 | `DIAL-3/a fifth open dial of one instance is answered 429`, `DIAL-3/the server's cap is answered 503`, `DIAL-3/a dial idle for 120 seconds is closed, and one idle for 50 is not`. The cases dial one at a time, so the bounds under concurrent dials are the connector's tests' |
| DIAL-4 | `DIAL-4/a dial closes when its instance ends`, `DIAL-4/a dial closes when its bot is gone`, `DIAL-4/a dial closes when its workspace stops`, `DIAL-4/a dial closes when its bot is unassigned from its host` |
| TRUST-1 | `TRUST-1/a model's trust is PEM roots, as CheckTrust takes them`, `TRUST-1/a tool's trust, where answered, is PEM roots, as CheckTrust takes them`, which skips where the server answers none. A root answered beside another for an hour before the gateway serves it needs a gateway that rotates; the connector's tests hold it for the cluster |
| TOK-1 | `TOK-1/session tokens name the model and every tool`, `TOK-1/a federated tool's token is answered for its subject, and waits without one`, `TOK-1/a subject for another tool, empty, too long, of another audience, too long-lived, expired or another bot's is refused`, `TOK-1/a subject for one of two federated tools waits`, `TOK-1/a server with no issuer answers waiting_for_gateway`. Each subject is the fixture's `credential` of the tool's audience, for an instance of the calling bot, of another bot, or with `--lifetime` or `--expired`. That no subject is kept past the answer, the check of a subject's Pod at a cluster, and the wait for a view of a bot's tools, which the fixture always holds, are the connector's tests'. The wait's case is pending (WS-1) |
| LIMIT-1 | `LIMIT-1/a bot past its limit is answered 429 alone, for each call that reaches a provider or an issuer`, `LIMIT-1/a call refused before a provider or an issuer is asked takes nothing` |
| LIMIT-2 | `LIMIT-2/an instance past its request limit is answered 429, refused requests counted`, `LIMIT-2/a host's request limit is each of its bots' own` |
| LIMIT-3 | DIAL-3's cases |
| SEC-1 | `SEC-1/a refusal carries no token and no credential`. What a server logs is the connector's tests' |
| REACH-1 | Read by review: no call reaches past `TokenDir` and the adapter's port |
| Interface 3's errors | The table of README §Answers and refusals mapping a provider's errors: the connector's tests', since the reference links no provider |
| KEY-1, AUTH-2, WS-3's wait, TOK-2, TRUST-2, REN-1, VER-2 | the client's, held by the client suite below |
| DIAL-2 | the client's, `internal/bot`'s `TestDriver_DialsAgainAfterABrokenConnectionFromOneSecondDoublingTo60ResetByA101`, against `agentfake`: the suite's connector has no adapter to break |
| VER-1 | `SpecRelease` in this package, read by review: the release is a constant, not behaviour |

## Client suite

The suite for a client (KEY-1, AUTH-2, WS-3's wait, TOK-2, TRUST-2, REN-1, VER-2) is built under `conformance/client/`, beside the server suite. It is a Go package a client plugs into as a `client.Client` and runs with `client.Run`. It serves the client a TLS connector of its own that verifies each proof (PROOF-1) and answers a script of refusals, phases and trusts, and a clock it moves, handed to the client as `Place.Now` and `Place.Sleep`: a wait of a minute takes no time, and the suite reads each wait the client asked for and checks that no request is made during it. `client.ReferenceClient` is the reference implementation, and `go test ./workspace-access/v1alpha1/conformance/client/` from `api/` runs the suite against it, as part of `make test`.

| Test | Holds |
|---|---|
| `client/KEY-1/...` | KEY-1: one key for each process, the private key never sent |
| `client/AUTH-2/...` | AUTH-2: 1 second doubling to 60 after a 401, reset by an answer that is not 401 |
| `client/WS-3/a-client-does-not-read-a-pending-workspace-sooner...` | WS-3: a pending workspace not read sooner than its Retry-After |
| `client/WS-3/a-client-given-no-Retry-After...` | WS-3: 1 second doubling to 60 where it carries none |
| `client/VER-2/...` | VER-2: an unknown phase read as `unknown`, no token written for it |
| `client/TOK-2/a-client-writes-the-adapter's-token...` | TOK-2: the adapter's token first and fresh, the session's tokens after, written again within two thirds of the shortest life |
| `client/TOK-2/a-client-writes-its-tokens-again-at-40-minutes...` | TOK-2: 40 minutes at most, whatever the life |
| `client/TRUST-2/a-client-writes-the-model's-trust...` | TRUST-2: the trust with the tokens, from a read made for each write, none where there is none |
| `client/TRUST-2/a-client-writes-no-trust-CheckTrust-refuses...` | TRUST-2: no refused trust, and no tokens with it |
| `client/REN-1/...` | REN-1: a Retry-After at least, and at most 60 seconds |

The suite does not hold WS-1's rewrite after an acquire that started the workspace, which `internal/bot`'s `TestWorkspace_WritesItsTokensAgainAfterAnAcquireThatStartedTheWorkspace` holds, or DIAL-2. The runtime's client, `internal/bot`'s `Workspace`, passes the suite in `internal/bot/conformance_test.go`.
