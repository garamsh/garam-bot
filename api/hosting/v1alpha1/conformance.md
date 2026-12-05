# Hosting v1alpha1 conformance

The tests an implementation of `README.md`'s server must pass, each named and mapped to the requirements it holds. KEY-1, AUTH-2, ASSIGN-3, REP-2, REN-1, TASK-2, TASK-3, DRAIN-1 and the client's part of PLACE-1 are the client's; no client suite is built yet, and the daemon's host client (garam-bot#1231) is the first client to hold them. CRED-2's binding to a place's own workload, PIN-1's binding cache and HOST-1's resolution from what a place runs need a place that runs workloads; the fixture models them, and each production server's own tests hold them for its place.

## The suite

The suite reaches a server only through the protocol and the fixture below, never through its internals. It is `conformance/server/` beside this file, a Go test behind the build tag `conformance`.

- `CONFORMANCE_BASE_URL` is the server's base URL, `CONFORMANCE_TRUST_FILE` a PEM file of the certificates it is trusted by (T-1), and `CONFORMANCE_FIXTURE` the fixture command, split on white space.
- `go test -tags=conformance ./hosting/v1alpha1/conformance/server/` runs it from `api/`. `make conformance-hosting`, a stage of `make ci`, runs it against the reference server and against `garam-bot daemon`'s server, through a fixture in `cmd/garam-bot`'s test binary.
- **The cases run one after another**, each with host instances, Bots and processes of its own.
- **The server's own choices** are read from the fixture, never assumed: its limits from `limits`.

### The fixture

Each subcommand exits 0 and prints its answer as one JSON object, or exits non-zero and prints why.

- **What a fixture cannot model.** A fixture that cannot do a subcommand at its place prints `{"cannotModel": <why>}` and exits 0. The case that asked skips with that reason, and assumes nothing in its place.

| Subcommand | Does | Prints |
|---|---|---|
| `host <namespace> [--pc]`, `host --none` | Starts a host instance whose Bots are of the namespace, at a PC with `--pc`, or a workload instance that is no host. A place that is not a PC cannot model `--pc`, and one that is a PC starts every host as one. | `instance` |
| `restart <instance>` | Restarts the instance's container, so it is a new instance under the same credential's name (PIN-1), and has reported nothing yet (REP-3). | `instance` |
| `end <instance>` | Ends the instance, so its host is stopped. | `instance` |
| `credential <instance> [--audience <audience>[,<audience>]...] [--expired] [--lifetime <duration>] [--before-start] [--no-iat]` | Issues the place's credential naming the instance, as the place issues one. `--expired` is issued after the server started and expired since; `--before-start` is issued before the server started and alive; `--no-iat` carries no `iat`. | `credential` |
| `assign <instance> <name> [--generation <n>] [--binding <controller>]` | Assigns a Bot of the host's namespace to it at the generation, 1 where it is absent, or assigns it again changed. With `--binding` the Bot is one that controller declared, and the assignment carries its binding. | `{}` |
| `unassign <instance> <name>` | Takes the Bot from the host. | `{}` |
| `availability <instance> <name>` | The bot's availability as the place writes it from the host's reports (REP-3). | `available`, `reason`, `observedGeneration`, `message` |
| `activity <instance> <name>` | The bot's activity as the place keeps it from the host's task reports (TASK-4), kept past the Bot's unassignment. A place that keeps none cannot model it. | `current`, `finished`, as interface 12's `Activity` |
| `stop-after-current <instance> <name>` | Stops the assigned Bot after its task in hand, as interface 12's STOP-6 and STOP-7 do. A place with no such stop cannot model it. | `{}` |
| `start <instance> <name>` | Cancels the pending stop (interface 12's STOP-8). | `{}` |
| `clock --advance <duration>` | Moves the server's clock for proofs' `iat` and `jti` (PROOF-1) and for the age of reports (REP-3). A credential's times stay the place's. | `{}` |
| `limits` | The server's limit for each instance: its burst, and the seconds it takes to give one call back (LIMIT-1). | `instanceBurst`, `instanceEverySeconds` |

## Requirements and their tests

Each case is a subtest of `TestServer`.

| Requirement | Tests |
|---|---|
| T-1 | `T-1/the server serves TLS 1.3 and refuses an older handshake` |
| T-2 | `T-2/a request member or query parameter the server does not know is refused` |
| T-3 | `T-3/a call the protocol does not name is not_found`. Every case: a refusal must be `ErrorBody` with a code of `Codes`. A panic answered 503 is the reference's `TestRecovering_AnswersAPanicWith503` |
| CRED-1, CRED-2 | `CRED-2/a missing, expired, foreign, two-audience, long, pre-start or iat-less credential is refused`, `CRED-2/a credential of an instance that ended is refused`, `CRED-2/a credential is reused while it lives` |
| PROOF-1 | `PROOF-1/a proof that is missing, repeated, unverified, of another typ, or for another method, URL, origin or credential is refused`, `PROOF-1/a proof within 60 seconds of the clock is taken and one past it is refused`, `PROOF-1/a seen jti is refused`, `PROOF-1/a jti seen 90 seconds ago is refused while its proof is within the window`. Every case reads each 401's challenge, its code and `algs` |
| PIN-1 | `PIN-1/a second key for one instance is refused with invalid_key`, `PIN-1/a restarted instance pins its new key` |
| HOST-1 | `HOST-1/a workload that is no host is unknown_host`. That the host's Bots come from the place and never the request is held by ASSIGN-1's case, which reads another host's Bots absent |
| ASSIGN-1 | `ASSIGN-1/the assignment is the host's Bots in name order, in file form, each with its binding where a controller declared it`, which parses each Bot with `manifest.Parse` and each binding as interface 12's `Binding` |
| ASSIGN-2 | `ASSIGN-2/a read after the current cursor is held, and answered on a change`, `ASSIGN-2/a read after the current cursor is answered with it once its wait elapses`, `ASSIGN-2/a read with no cursor, or another than the current, is answered at once`, `ASSIGN-2/a Bot unassigned leaves the assignment and wakes a held read`, `ASSIGN-2/a wait that is not a whole number of seconds from 0 to 50 is refused` |
| REP-1 | `REP-1/a report is taken, and the place writes it`, `REP-1/a body that is not a report is refused, and nothing is taken`, `REP-1/a report for a bot not assigned to the instance is unknown_bot`. `TestCheckReport_REP1` holds the rule for a report's members |
| REP-3 | `REP-3/a bot never reported is Starting`, `REP-3/a report older than 60 seconds is Unresponsive`, `REP-3/a bot of a host that stopped is Stopped`. A termination reason the place knows needs a place that runs workloads, so it is the production servers' tests' |
| TASK-1 | `TASK-1/a task is taken, and the place keeps it as the bot's activity`, `TASK-1/a body that is not a task is refused, and nothing is taken`, `TASK-1/a task of a bot not assigned to the instance is unknown_bot`. `TestCheckTask_TASK1` holds the rule for a task's members |
| TASK-4 | `TASK-1/a task is taken, and the place keeps it as the bot's activity`, `TASK-4/a repeated report changes nothing, and a new task cancels the one in hand` |
| TASK-5 | `TASK-5/a task its host's end cut short is cancelled`, for a restart. An unassignment is the production servers' tests' |
| DRAIN-2 | `DRAIN-1/a pending stop marks the bot to drain, wakes a held read, and a start clears it`, `DRAIN-2/the end of the task in hand completes the pending stop` |
| PLACE-1 | `PLACE-1/the assignment of a host at a PC says so, and no other does` |
| LIMIT-1 | `LIMIT-1/an instance past its request limit is answered 429, refused requests counted`, with another instance as its control |
| SEC-1 | `SEC-1/a refusal carries no credential`. What a server logs is the production servers' tests' |
| KEY-1, AUTH-2, ASSIGN-3, REP-2, REN-1, TASK-2, TASK-3, DRAIN-1, PLACE-1's client rule | the client's. No client suite is built yet: the daemon's host client (garam-bot#1231) holds them in its own tests until one is |
| VER-1 | `SpecRelease` in this package, read by review: the release is a constant, not behaviour |
