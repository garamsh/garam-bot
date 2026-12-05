# Hosting v1alpha1

The normative specification of garam-bot's interface 9, hosting, at version `v1alpha1`: the protocol by which a host of Bots, one garam-bot run, takes the Bots its execution place assigns it reports each one's availability and tasks, and learns which Bot is to finish its task and take no more. The key words MUST, MUST NOT, SHOULD and MAY are used as RFC 2119 defines them. The schemas are `openapi.yaml` beside this file. The conformance tests are `conformance.md` beside this file.

## Contents
- Scope and implementations
- Transport
- Answers and refusals
- Authentication
- Assignment
- Reports
- Tasks
- Drain
- Limits
- Secrets
- Versioning and compatibility
- Open questions

## Scope and implementations

- **The client is the host process, and the server is its place's connector** (ADR 0047 decision 5).
  - **At a cluster,** the server is the cluster connector, and the host is the garam-bot run of a BotPool's Pod or a Dedicated Bot's own.
  - **At a PC or a naru host,** the server is the daemon, and the host is the child it runs (ADR 0047 decision 8).
  - **The host's parts.** A host runs one part for each Bot assigned to it. A part speaks interfaces 6 and 7 for its bot, under the host's credential, naming its bot in the `Garam-Bot` header (ADR 0047 decision 6).
- **What the protocol carries:**
  - the Bots the place assigned to the calling host instance, each in interface 1's file form, with what the place gives for each;
  - each bot's availability, as its part sees it;
  - each bot's tasks, as its part begins and ends them;
  - whether the place is a PC, and whether a Bot is to drain.

  It carries no credential of a bot, no token, and nothing of a workspace. A part obtains those through interfaces 6 and 7.
- **What it does not carry.** It names no garam GRN (ADR 0051 decision 1). A Bot garam declared reaches its place through the place's controller binding, and the assignment carries that binding, not garam's name for the Bot.
- **The package is the schema:** its constants name `SpecRelease`, the paths, the query parameters, the codes and the bounds, its types are the bodies, and `CheckReport` and `CheckTask` are REP-1's rule for a report and TASK-1's for a task (`doc.go`).

| Implementation | Place | State |
|---|---|---|
| `reference` | none: it issues its own place credentials, models host instances and their restarts, holds each one's assigned Bots, their reports, activity and pending stops in memory, and writes each bot's availability as REP-3 states | the reference implementation, built, passing the server suite |
| the daemon | a PC or a naru host (ADR 0047 decision 8) | first production implementation: its server, in `internal/daemon/`, passes the server suite; `garam-bot daemon` does not listen for or start a host child yet (garam-bot#1231) |
| `operator/cmd/connector` | a user's cluster (garam-bot-operator ADR 0099) | second production implementation; to build |

## Transport

- **T-1.** The server MUST serve HTTPS, TLS 1.3 at least. The client MUST verify the server's certificate against the trust the place gives it, and nothing else, and MUST read that trust again when it changes. At a cluster, the listener and the trust are interface 6's.
- **T-2.** Every call is under `PathPrefix`, `/hosting/v1alpha1/`.
  - **Bodies** are JSON with the members named below.
  - **Unknown members.** Both sides MUST ignore a member they do not know in an answer. The server MUST refuse a request body naming a member it does not know, and a query parameter it does not know, with 400 `invalid`, so a newer client learns its member was not taken.
- **T-3.** Every refusal is `ErrorBody`, `{"error": <code>, "error_description": <text>}`, with one of `Code`'s codes. A client acts on the HTTP status when it does not know the code. A failure of the server's own, a panic among them, is answered 503 `temporarily_unavailable`, never with a code outside `Code`'s.

| Call | Meaning |
|---|---|
| `GET .../assignment?after=<cursor>&wait=<seconds>` | The Bots assigned to the host instance, held while nothing changed (ASSIGN-1, ASSIGN-2) |
| `PUT .../bots/{name}/availability` | One bot's availability (REP-1) |
| `PUT .../bots/{name}/tasks/{task}` | One bot's task, begun or ended (TASK-1) |

## Answers and refusals

| Status | Code | Meaning |
|---|---|---|
| 200 | — | `Assignment` (ASSIGN-1) |
| 204 | — | The report or the task is taken (REP-1, TASK-1) |
| 400 | `invalid` | A body, member, query parameter or `wait` the specification refuses, or a report or task `CheckReport` or `CheckTask` refuses (T-2, ASSIGN-2, REP-1, TASK-1) |
| 401 | `invalid_credential` | The place's credential is missing, does not verify, has expired, names another audience or more than one, lives longer than an hour, was issued before the server started, or is not bound to a running workload instance (CRED-2) |
| 401 | `invalid_dpop_proof` | The proof is missing, does not verify, names another method, URL or credential, is outside the clock window, or replays a `jti` (PROOF-1) |
| 401 | `invalid_key` | The proof's key is not the key pinned to the instance (PIN-1) |
| 403 | `unknown_host` | The credential's instance is no host of Bots at the place (HOST-1) |
| 403 | `unknown_bot` | A report or a task names a bot the place did not assign to the instance (REP-1, TASK-1) |
| 404 | `not_found` | No such call |
| 429 | `temporarily_unavailable` | The instance's limit is reached: try again after `Retry-After` (LIMIT-1) |
| 503 | `temporarily_unavailable` | The server cannot answer now: try again after `Retry-After` where it is given |

## Authentication

- **CRED-1.** Every request MUST carry `Authorization: Bearer <credential>`, a place credential naming the host instance, of this interface's own audience. The client MUST read it again for each request. At a cluster it is a projected ServiceAccount token of the audience `garam-hosting`. The reference's audience is `hosting-reference`.
- **CRED-2.** The server MUST answer 401 `invalid_credential` to a credential that:
  - is missing or does not verify;
  - has expired, names another audience, or names the server's own with any other: its `aud` is exactly the server's one audience;
  - lives longer than an hour, or carries no `iat`;
  - was issued before the server started;
  - is not bound to a running workload instance, where the place's credential names one. At a cluster the instance is bound as interface 7's CRED-2 binds it.

  The credential is not spent by use, and serves every request while it lives.
- **KEY-1.** The client MUST sign every request with an ES256 key the host process made at start, and MUST NOT write, send or hand over its private key. The host's key is its own: a part's key for interfaces 6 and 7 is another.
- **PROOF-1.** Every request MUST carry in `DPoP` one proof (RFC 9449), as interface 7's PROOF-1 states it: `typ` `dpop+jwt`, `alg` `ES256`, `jwk` the public key, and the claims `htm`, `htu` the request's URL without its query, `iat`, a fresh `jti` and `ath`.
  - **What the server refuses.** It MUST answer 401 `invalid_dpop_proof` to a proof that does not verify, names another method or credential, names a `htu` that is not the request's URL at one of the server's configured origins, carries an `iat` more than 60 seconds from the server's clock, or carries a `jti` the server has seen in the last 120 seconds.
  - **The challenge.** Every 401 carries `WWW-Authenticate: DPoP error="<code>", algs="ES256"`.
- **PIN-1.** The server MUST pin the first key whose proof verifies for a host instance, and MUST answer every later request of that instance under another key with 401 `invalid_key`. A restarted container is a new instance, and its new process pins its own key, as interface 7's PIN-1 states with its rules for one server, a restart of the server, and dropping pins.
- **HOST-1.** The server MUST resolve the host, its namespace and its Bots from the credential and what the place runs, never from the request. A workload instance that is no host of Bots is answered 403 `unknown_host`.
- **AUTH-2.** A client that is answered 401, whatever its code, MUST wait before its next request: from 1 second, doubling to 60 seconds, reset by an answer that is not 401.

## Assignment

- **ASSIGN-1.** `GET .../assignment` answers `Assignment`:
  - `cursor`, an opaque string naming this assignment;
  - `namespace`, the one namespace of the host's Bots;
  - `pc`, true where the place is a PC (PLACE-1), and absent elsewhere;
  - `bots`, every Bot the place assigned to the calling instance, in name order. Each is an `AssignedBot`:
    - `bot`, the Bot in interface 1's file form, as a JSON object that `manifest.Parse` takes, with its `metadata.namespace` and its `metadata.generation`;
    - `binding`, for a Bot a controller declared, the controller binding its `bot.garam.sh/managed-by` label names, in the schema of interface 12's BIND-1. It is absent for a Bot the place declared;
    - `drain`, true while the Bot is to drain (DRAIN-1), and absent otherwise.

  The answer is the whole assignment, never a change to an earlier one. A Bot absent from it is no longer the host's.
- **ASSIGN-2.** The call is a long poll, as interface 4's DECL-3 is.
  - **`after`** is the cursor of the assignment the client holds. Where it is absent, or is not the current cursor, the server MUST answer at once.
  - **Where it is the current cursor,** the server MUST hold the request while nothing changes, up to `wait` seconds, and answer at once on a change with the new cursor. Where the wait elapses with no change, it answers the same assignment under the same cursor.
  - **`wait`** is a whole number of seconds from 0 to 50, 50 where it is absent. Another value, or a parameter given twice, is answered 400 `invalid`.
  - **A change** is a Bot assigned, unassigned, or changed in what ASSIGN-1 answers for it, `drain` included.
- **ASSIGN-3.** The client MUST run a part for each Bot of the latest assignment and no other: it starts a part for a Bot that came, stops the part of a Bot that left, and restarts the part of a Bot whose `bot` or `binding` changed. A change of `drain` alone MUST NOT restart a part. A Bot that `manifest.Parse` refuses, or that names another namespace than `namespace`, is not run, and is reported with the reason `BotInvalid`.

- **PLACE-1.** `pc` tells the host it runs at a PC, the daemon's place on its user's own computer.
  - **The server** MUST set it true there, and MUST NOT set it at a cluster or a naru host. It MUST NOT change within a host instance's life.
  - **The client** MUST set interface 2's `model.userLogin` true in its sessions where `pc` is true, and MUST NOT set it otherwise (interface 2's MODEL-1).

## Reports

- **REP-1.** `PUT .../bots/{name}/availability` takes a `Report` for a Bot assigned to the instance, and answers 204.
  - **The members.** `available`; `reason`, `Available` exactly where `available` is true, and otherwise one of interface 1's STA-2 reasons; `since`, RFC 3339, when the availability last changed; `observedGeneration`, the generation of the Bot the part runs; `message`, display text of 1 KiB at most.
  - **What is refused.** A body `CheckReport` refuses is answered 400 `invalid`, and nothing of it is taken. A name the place did not assign to the instance is answered 403 `unknown_bot`.
- **REP-2.** The client MUST report a bot on each change of its availability, and at least every 30 seconds while the bot is assigned to it.
- **REP-3.** The place writes each bot's `Available` condition from its host's reports, with the reason of the latest report:
  - a bot never reported since it was assigned, or since its host restarted, is `Starting`;
  - a bot whose latest report is more than 60 seconds old is `Unresponsive`;
  - a bot of a host that stopped is `Stopped`, or the host's termination reason where the place knows one.

## Tasks

A task is one message a Bot's part handles, from taking it to being done with it. The reports are a call of their own and not members of `Report`: a report states what holds now and the next one replaces it (REP-2), so a task that began and ended between two reports would be lost; and a server of release 0.1.0 refuses a report with a member it does not know (T-2), which would cost the bot its availability, while it answers the new call 404 alone.

- **TASK-1.** `PUT .../bots/{name}/tasks/{task}` takes a `Task` for a Bot assigned to the instance, and answers 204.
  - **`{task}`** is the host's identifier of the task, a DNS label, new for each task.
  - **The members.** `summary`, one line of 1 to 200 characters; `outcome`, absent while the task is in hand and otherwise `done`, `failed` or `cancelled`, an open enumeration of 1 to 32 lowercase letters, digits, `_` and `-` that starts with a letter; `links`, only with an `outcome`, at most 10 of `{"url", "title"}`, `title` optional, each `url` of scheme `http` or `https` and at most 2048 bytes.
  - **What is refused.** What `CheckTask` refuses is answered 400 `invalid`, and nothing of it is taken. A name the place did not assign to the instance is answered 403 `unknown_bot`.
- **TASK-2.** The client MUST report a task when its part takes the message, and again, with its `outcome`, when it is done with it. A task that a stop of the part cut short is `cancelled`. `summary` names the task: it MUST NOT hold any part of the message's body, nor a secret value. `links` holds what the Bot's agent adapter reports.
- **TASK-3.** The client MUST send a bot's task reports one at a time, in the order the events happened. It MUST repeat one that is answered 401, 429, 503 or another 5xx, or not answered, as AUTH-2 and REN-1 time it, until it is answered otherwise: a pending stop waits for the end (DRAIN-2). It MUST NOT repeat one answered 204, 400, 403 or 404.
- **TASK-4.** A place that keeps a Bot's activity, as the daemon does (interface 12's ACT-1 to ACT-8), MUST keep it from these reports, timed by its own clock:
  - a task with no `outcome` becomes the task in hand, and one it replaces is recorded as `cancelled`;
  - a task with an `outcome` is recorded as finished with that report's `summary`, `outcome` and `links`, whether or not the place held it in hand;
  - a report of the task already in hand with no `outcome`, or of a task already recorded as finished, changes nothing.
- **TASK-5.** Such a place MUST record the task in hand as `cancelled` when the host instance ends or restarts, or the Bot leaves its assignment.

A place that keeps no activity takes the reports and answers 204.

## Drain

- **DRAIN-1.** While a Bot's `drain` is true, its part MUST take no new message for the Bot, from any source, and MUST let the task in hand run to its end and report it (TASK-2). The part keeps running and reporting its availability. When `drain` is absent again, as after interface 12's STOP-8, it takes messages again.
- **DRAIN-2.** A server with a pending stop of a Bot, as interface 12's STOP-6 holds one, MUST answer the Bot with `drain` true while it has a task in hand. Once it has none, by a task's end or the host instance's, it MUST complete the stop and take the Bot from the assignment (interface 12's STOP-7 and STOP-3). A start before then MUST clear `drain`.

## Limits

- **LIMIT-1.** The server MUST limit, for each host instance, every request it takes. The check comes right after the credential verifies against keys the server holds, and before anything else is read for it. A request past the limit is answered 429 `temporarily_unavailable` with `Retry-After`, refused requests among them. The limit is the server's to choose, and MUST leave room for REP-2's reports and TASK-2's task reports of every Bot assigned to the instance.
- **REN-1.** A 429 or 503 carrying `Retry-After` MUST be waited at least that long, at most 60 seconds.

## Secrets

- **SEC-1.** Neither side may write a credential or a proof to a log, a metric, an event, a status or a refusal: each MUST NOT. The server logs a call with the host instance, the call and its outcome, and nothing more.

## Versioning and compatibility

- **A release of `v1alpha1` may add:**
  - a member of an answer, an `AssignedBot`'s among them;
  - an optional member of a report;
  - a call, which a server of an earlier release answers 404 `not_found`;
  - an error code;
  - an outcome of a task, which TASK-1 takes as it takes any other in an outcome's form;
  - a reason of interface 1's STA-2, which REP-1 takes as it takes any other in a reason's form.

  A client ignores an answer member it does not know (T-2).
- **A new version is required** to:
  - remove or rename anything, or change a path;
  - make a request member, header or query parameter required;
  - change what a status means;
  - answer a change to an assignment in place of the whole of it.

  A new version is served at a new path, beside the earlier one while clients move.
- **A new requirement of the server** that no conforming client relies on, a tightening, is a release. One a client must act on is a new version.
- **VER-1.** Each release has a number, `SpecRelease` in this package, from `0.1.0`, and the `api/` module's tag moves with every release.
- **Release 0.2.0** adds the task call (TASK-1 to TASK-5), `AssignedBot`'s `drain` (DRAIN-1, DRAIN-2) and `Assignment`'s `pc` (PLACE-1).
  - **No host client of release 0.1.0 is built**, so the client rules it adds bind every client that is. A client of 0.1.0 would ignore `drain` and `pc` (T-2).
  - **A client of 0.2.0 at a server of 0.1.0** is answered 404 for a task and does not repeat it (TASK-3), and reads neither member.
- **A deprecated element** is marked so here and in its Go doc comment, stays in its version, and is removed only by a new version.
- **The first stable version, `v1`,** needs two production implementations passing the suite: the daemon and the cluster connector.

## Open questions

- **A credential at a PC and a naru host** is decided with the daemon, as interfaces 6 and 7's are (ADR 0039).
- **The termination reason** REP-3 writes for a stopped host is the place's own. Whether interface 1 names the reasons a place may write for one is not decided.
