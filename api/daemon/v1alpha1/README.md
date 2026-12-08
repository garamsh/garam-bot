# daemon v1alpha1

The local API of `garam-bot daemon`, interface 12: how a program on the same computer reads and drives the daemon's place. Clients include the PC app, a controller's connector, the CLI and a third party's own tool. Decided in ADR 0053, and the place's login by ADR 0058. Its context is set by ADR 0039 (the daemon), ADR 0046 and ADR 0047 (availability and the host child), ADR 0050 (a Workspace on its own) and ADR 0051 (controllers and their bindings).

The key words MUST, MUST NOT, SHOULD and MAY are used as RFC 2119 defines them. Each requirement carries an identifier for the server suite and the client suite to cite; `conformance.md` maps each test to the requirements it holds. The Go types of the schemas below are in `types.go` beside this file.

## Status and tier

- **Version:** `v1alpha1`, pre-stable. `SpecRelease` is 0.4.0 (VER-1). 0.2.0 adds a Bot's activity (ACT-1 to ACT-8) and stopping after the current task (STOP-5 to STOP-10). 0.3.0 lets the admitted uids change while the daemon runs (T-4) and lets an admitted uid reach the socket by a POSIX ACL entry (T-3). 0.4.0 adds the place owner's login to a harness's own account, the sessions that sign it in, and each Bot's auth kind (LOGIN-1 to LOGIN-9, OBJ-9, ADR 0058).
  - **0.4.0 correction, after `api/v0.19.0`.** LOGIN-2, LOGIN-4 and LOGIN-8 were corrected without a release, because the tagged text rested `loggedIn` on the harness's own check of its login, and that check (`claude auth status`) answers signed in for any token, a made-up one included. A login is `loggedIn` only on a verification the provider answered (LOGIN-2), and a token is written only after one (LOGIN-4). What a client sees differently: a `DELETE` of a session whose write has begun answers 200 with the session still `verifying`, and the session ends as the write does (LOGIN-8). No member changed, and no production server had served 0.4.0's logins.
- **Implementations it must admit from the start:**

  | Side | Production | Reference |
  |---|---|---|
  | Server | `garam-bot daemon` (goal 5.4) | An in-memory server in `reference/` beside this file, which serves a fixture place |
  | Client | The PC app (garam#2128), garam's host connector (garam#2134), the `garam-bot` CLI | `ReferenceClient` in `conformance/client/`, the client suite's own control |

  The two references are built and pass their suites. The production server, `garam-bot daemon` (`internal/daemon/`), passes the server suite for release 0.4.0, the login cases included, running the harness's own login in its image and writing the token it prints to the place's store once an authenticated call of the harness with it succeeds; it starts its host child and serves it no workspace yet (goal 5.4). No production client is built. A controller's connector, garam's host connector included, is admitted for everything but a login, which the place owner's uids alone reach (T-5).

- **What `v1` needs:** two server implementations and two production client implementations that pass the suites.

## Terms

- **Daemon:** the server.
- **Client:** any program connected to the daemon's socket.
- **Place:** the execution place the daemon serves: a PC, or a naru host (ADR 0039). A place holds one namespace (ADR 0047).
- **Object:** an object of interface 1's four kinds: Bot, Workspace, WorkspaceClass and BotPool.
- **Origin:** where an object came from. `api` means it was applied through this API. `file` means it was read from the daemon's declarations directory.
- **Owner:** an object's `bot.garam.sh/managed-by` value. It is `cluster` for the place's own object (interface 1 OWN-1) and otherwise the name of a controller binding.
- **Controller binding:** the place configuration of one controller (ADR 0051 decision 2). It has a name, which is a DNS label and never `cluster`.
- **Task:** one message a Bot's host handles, from taking it to being done with it.
- **Host child:** the one `garam-bot run` process that hosts the place's Bots, served interface 9 by the daemon (ADR 0047). An **instance** is one start of it.
- **Workspace:** one workspace the daemon made through interface 3, for a Workspace object or for a Bot's template. A **Workspace object** is the interface 1 kind.
- **Login:** the place owner's sign-in to a harness's own account, such as a Claude account for the `claude-code` harness, which the owner's Bots use in place of the model gateway (interface 2's `model.userLogin`). The owner's alone: the daemon serves it to the owner uids its configuration names (T-5, ADR 0058).

## Transport

- **T-1.** The daemon MUST serve this API only on a Unix stream socket. It MUST NOT serve it on a TCP port or on an abstract-namespace socket.
- **T-2.** The socket's path defaults to `/run/garam-bot-daemon/api.sock`. The daemon's `--api-socket` flag sets another.
  - A client MUST take the path from the environment variable `GARAM_BOT_DAEMON_SOCKET` when it is set, and use the default path otherwise.
  - A packaging that runs the daemon as a user service sets both to the same path under the user's `$XDG_RUNTIME_DIR`.
- **T-3.** The daemon MUST create the socket and give it one of two modes:
  - mode 0600, owned by the daemon's account;
  - mode 0660, owned by the daemon's account and a group its configuration names.

  The daemon MAY also let an account its configuration admits (T-4) reach the socket by a POSIX ACL entry for that uid: search on the directory, and read and write on the socket. The modes then show the ACL's mask as the group's permission.

  The directory that holds the socket MUST NOT be writable by any other account, and MUST NOT be enterable by any account outside the daemon's account, that group and the uids so admitted. The daemon MUST refuse to start when it cannot set these.
- **T-4. The peer check.**
  - On every accepted connection, the daemon MUST read the peer's uid from the kernel: `SO_PEERCRED` on Linux, `LOCAL_PEERCRED` on macOS.
  - It MUST admit only its own effective uid and the uids its configuration lists. The list MAY change while the daemon runs, and a peer whose uid left it is refused from its next request.
  - For any other peer, it MUST answer the first request with 403 `forbidden_peer` and close the connection. It MUST NOT act on that request.
- **T-5. The login is the place owner's.**
  - Every admitted peer has the same rights, but for a login: the daemon MUST serve the login routes and the login data in `state` and `changes` only to the uids its configuration names as the place owner's, and MUST refuse them to every other admitted peer, a controller's connector included.
  - The daemon MUST NOT key a login on the account it runs as. The package runs the daemon as the system account `garam-bot`, which is no person's client, and admits the owner's own uid through its admission directory (T-4, ADR 0057): the owner's uid is what a login keys on, not the daemon's. Where the daemon runs as the owner's own user service, its own uid is one of the owner uids, and a connector running as that same uid reaches the login with it.
  - To a peer that is not an owner uid, a login route is answered 403 `login_forbidden`, and `state` and `changes` carry no `logins`.
  - This version has no authentication beyond T-3, T-4 and this, and no `Authorization` header.
- **T-6.** Requests are HTTP/1.1. The `Host` header is ignored, and a client sends `localhost`.
  - Every path in this document begins `/daemon/v1alpha1/`, except discovery's (VER-2).
  - Bodies are JSON (`application/json`).
  - Both sides MUST ignore a member they do not know.
- **T-7.** A request body larger than 1 MiB MAY be answered 413 `request_too_large`.
- **T-8. Errors.**
  - An error answer carries `{"error": <code>, "message": <text>}`.
  - A client MUST act on the HTTP status when it does not know the code.
  - `message` is display text. A client MUST NOT parse it.
- **T-9. Retries and back-off.**
  - On 429 or 503, a client MUST wait at least the `Retry-After` the daemon sent.
  - On another 5xx, a refused connection, a missing socket or no answer, it MUST wait at least 1 second before repeating the same request. It doubles the wait each time up to at least 30 seconds.
  - It reports the daemon as unreachable rather than as unsupported (VER-3).

### Error codes

| Status | Code | Meaning |
|---|---|---|
| 400 | `invalid_request` | The request is malformed: bad JSON, a missing member, a value outside its range |
| 400 | `invalid_object` | The object breaks interface 1's admission (OBJ-3). `message` names the rule |
| 403 | `forbidden_peer` | The peer's uid is not admitted (T-4) |
| 403 | `read_only` | The resource's origin is a file of the daemon's configuration or declarations directory (OBJ-6, BIND-3) |
| 403 | `login_forbidden` | The peer is admitted but is not the place owner, whose login alone this is (T-5) |
| 404 | `not_found` | No such resource, or no such path in this version |
| 409 | `owner_conflict` | The write would change an object's owner (OBJ-5) |
| 409 | `already_claimed` | The registration was claimed before (REG-4) |
| 409 | `unknown_binding` | The object's owner is neither `cluster` nor a binding the place holds (OBJ-4) |
| 409 | `namespace_mismatch` | The object names a namespace other than the place's (OBJ-3) |
| 409 | `login_in_progress` | A session of the harness's login is running (LOGIN-4) |
| 409 | `login_not_waiting` | No session of the given `id` waits for a code (LOGIN-6) |
| 410 | `cursor_expired` | The cursor is from another start of the daemon or was purged (WATCH-5) |
| 412 | `precondition_failed` | `If-Match` names a revision the resource no longer has (OBJ-7) |
| 413 | `request_too_large` | T-7 |
| 429 | `too_many_requests` | The daemon bounds concurrent requests or watches and is past its bound (WATCH-7) |
| 503 | `temporarily_unavailable` | The daemon is starting or stopping |

## Versioning and discovery

- **VER-1.** Each release of this version has a number, `SpecRelease`, from `0.1.0`. The `api/` module's tag moves with every release (`interfaces.md`).
- **VER-2.** `GET /daemon/versions` MUST answer 200 in every version of this API, now and later, with the shape below. It is the one path outside a version's prefix.

  | Member | Type | What |
  |---|---|---|
  | `versions` | list | Each version served: `{"version": "v1alpha1", "specRelease": "0.4.0"}` |
  | `daemon.version` | string | The daemon's own build version, display text |
  | `declaration.versions` | list | Interface 1's versions the daemon reads, each with the `specRelease` it reads |

- **VER-3.** A client MUST read `GET /daemon/versions` before any other call of a connection's first use. It compares each `specRelease` on major and minor alone. When the daemon serves no version the client speaks, at a release that has every feature the client relies on, the client MUST report the daemon as unsupported, naming both releases. It MUST NOT report that as the daemon being down.
- **VER-4.** A client that writes an object MUST NOT write a field newer than the interface 1 `specRelease` that VER-2 answers.
- **VER-5.** Within `v1alpha1`, a release MAY add an optional member, an error code, a resource type in the watch feed, or a value to an enumeration that this document marks as open. It MUST NOT remove or rename a member, or change what one means. A client reads an open enumeration's unknown value as `unknown`. A change that breaks this rule is a new version at a new path. A daemon serving the new version SHOULD serve the earlier one for at least two of its own releases.

## The place

`GET /daemon/v1alpha1/place`

- **PLACE-1.** The daemon MUST answer 200 with the members below.

  | Member | Type | What |
  |---|---|---|
  | `id` | string | The place's identifier, a UUID the daemon makes at its first start and keeps for good |
  | `kind` | string, open | `pc` or `naruHost` |
  | `namespace` | string | The one namespace the place holds |
  | `providers` | list | Each interface 3 provider configured: `name`, `ready` (bool), `message` |
  | `host.state` | string, open | The host child's state: `starting`, `running`, `stopped` or `failed` |
  | `host.instance` | string | The running instance's identifier, a UUID new at each start of the host child, absent while none runs |
  | `host.since` | RFC 3339 time | When `host.state` last changed |
  | `host.message` | string | Display text |

## Objects

`GET /daemon/v1alpha1/objects`, `GET /daemon/v1alpha1/objects/{kind}`, and `GET`, `PUT` and `DELETE` on `/daemon/v1alpha1/objects/{kind}/{name}`. `{kind}` is `Bot`, `Workspace`, `WorkspaceClass` or `BotPool`.

- **OBJ-1.** A read answers each object in an entry with these members:

  | Member | Type | What |
  |---|---|---|
  | `object` | object | The object in interface 1's file form, with `metadata.namespace` set to the place's namespace, `metadata.generation`, and its `status` as the daemon writes it |
  | `origin` | string | `api` or `file` |
  | `owner` | string | OWN-1's value: `cluster` or a binding's name |
  | `revision` | string | Opaque. It changes on every change to the entry other than to `activity` (ACT-7) |
  | `stopped` | bool | A Bot only: its stop flag (STOP-1) |
  | `stopping` | bool | A Bot only: a stop after the current task is pending (STOP-6). Since 0.2.0 |
  | `activity` | object | A Bot only: its activity (ACT-2). Since 0.2.0 |
  | `authKind` | string, open | A Bot only: how it reaches its model (OBJ-9). Since 0.4.0 |

  A list answers `{"items": [...]}`, sorted by kind and then name.
- **OBJ-2.** `PUT` takes one object in interface 1's JSON file form as its body. `{kind}` and `{name}` MUST equal its `kind` and `metadata.name`, or the daemon answers 400 `invalid_request`. It answers 201 with the entry when it creates the object, and 200 when it replaces one. The new object takes the place of the old one whole: `PUT` is not a merge.
- **OBJ-3.** The daemon MUST apply interface 1's admission to the object, as a file-form reader does (FILE-1 and SCH-1 to SCH-6), and answer 400 `invalid_object` to one that fails. If the object carries `metadata.namespace`, the value MUST be the place's namespace, or the daemon answers 409 `namespace_mismatch`. The daemon MUST ignore `status` in a `PUT` (SCH-6).
- **OBJ-4.** The object's owner is its managed-by marker. The daemon MUST answer 409 `unknown_binding` to an owner that is neither `cluster` nor a binding the place holds. While interface 1's release names `garam` as a managed-by value (garam-bot#1366), `garam` is accepted as a binding's name and nothing more.
- **OBJ-5.** The daemon MUST answer 409 `owner_conflict` to a `PUT` whose owner differs from the existing object's. It MUST also answer it to a `DELETE` of an object of another owner when the request carries `?owner=<name>` naming a different one. A controller sends `?owner=` with every write it makes (CLI-5).
- **OBJ-6.** An object of origin `file` MUST be answered 403 `read_only` to `PUT` and `DELETE`. When a file and an API write name the same kind and name, the file wins: the daemon answers 403 `read_only` to the write. When it finds such a conflict on start, it keeps the file's object and drops the API's.
- **OBJ-7.** A write MAY carry `If-Match: "<revision>"`. The daemon MUST answer 412 `precondition_failed` when the entry's revision differs, or when the entry does not exist. `If-None-Match: *` makes a `PUT` create-only, answered 412 when the object exists.
- **OBJ-8.** `DELETE` answers 204. Deleting an object that does not exist answers 404 `not_found`. Deleting a Bot also clears its stop flag.
- **OBJ-9.** The daemon reports each Bot's `authKind` (OBJ-1) from the credential the Bot actually uses: `subscription` where the Bot reaches its model with the place's login, `apiKey` where it reaches the place's model gateway. Where it cannot tell which the Bot uses, it MUST report `subscription`, never `apiKey`, so that a request the owner must approve is not delivered directly (ADR 0058 decision 6). The enumeration is open, and a client reads a value it does not know as `unknown` (VER-5). It is absent for an object that is not a Bot.

## Start and stop

`POST /daemon/v1alpha1/objects/Bot/{name}/stop` and `POST /daemon/v1alpha1/objects/Bot/{name}/start`, with no body. `stop` takes the query member `mode`: `now`, the default, or `after-current` (STOP-5).

- **STOP-1.** `stop` sets the Bot's stop flag and `start` clears it. Each answers 200 with the entry, and each is idempotent. Either answers 404 `not_found` for a Bot that does not exist. The flag applies to a Bot of either origin and any owner.
- **STOP-2.** The flag is the daemon's, not the object's. A `PUT` of the Bot MUST NOT change it, and a `PUT` that replaces the Bot keeps it.
- **STOP-3.** For a stopped Bot, the daemon MUST remove the Bot from the host child's interface 9 assignment within 5 seconds of setting the flag. It MUST also write the Bot's `Available` condition `False` with reason `Stopped`, and a `message` saying the Bot was stopped through the local API. It MAY stop the Bot's workspace (interface 3 `Stop`). It MUST NOT delete the workspace.
- **STOP-4.** For a started Bot, the daemon MUST assign the Bot to the host child again, and from then on writes `Available` as DMN-2 says.
- **STOP-5.** `stop` with `mode=now`, or with no `mode`, sets the flag at once, as STOP-1 says, and ends a pending stop. Any other value but `after-current` MUST be answered 400 `invalid_request`. A daemon of release 0.1.0 ignores `mode` and stops at once, so a client that relies on `after-current` requires release 0.2.0 (VER-3).
- **STOP-6.** `stop` with `mode=after-current` on a Bot that has a current task (ACT-2) MUST answer 200 with `stopping` true and `stopped` false. While the stop is pending:
  - the Bot stays assigned to the host child, and the daemon leaves `Available` as it was;
  - the daemon MUST have the host take no new message for the Bot within 5 seconds;
  - the current task runs on.
- **STOP-7.** A pending stop completes when the Bot has no current task, however the task ended, the host child's end included. The daemon then sets the stop flag, `stopping` is false, and STOP-3 applies. On a Bot with no current task, `stop` with `mode=after-current` completes at once.
- **STOP-8.** `start` cancels a pending stop: `stopping` is false, and the host takes messages again. It is how a client undoes a stop that has not completed.
- **STOP-9.** `stop` with `mode=after-current` is idempotent, and on a stopped Bot changes nothing. A `PUT` of the Bot keeps a pending stop, as STOP-2 keeps the flag, and `DELETE` ends it.
- **STOP-10.** A restart of the daemon completes a pending stop: the Bot is stopped afterwards.

A client that pauses every Bot of the place calls `stop` for each. This version has no route for several Bots at once.

## Activity

`GET /daemon/v1alpha1/objects/Bot/{name}/activity`

What each Bot is doing and has lately done, as its host tells the daemon.

- **ACT-1.** The daemon MUST take activity from the Bot's host alone. It MUST NOT take it from a controller or any other service, and no route of this API writes it.
- **ACT-2.** A Bot's activity has these members. The Bot's entry carries it as `activity` (OBJ-1), and the route above answers it by itself, 200, or 404 `not_found` for a Bot that does not exist.

  | Member | Type | What |
  |---|---|---|
  | `current` | object | The task in hand: `summary` and `startedAt`. Absent when there is none |
  | `finished` | list | The finished tasks held (ACT-5), newest first: `summary`, `finishedAt`, `outcome` and `links` |

- **ACT-3.** `summary` is one line of at most 200 characters that names the task. It MUST NOT hold any part of the message's body, nor a secret value. It is display text, and a client MUST NOT parse it.
- **ACT-4.** `outcome` is `done`, `failed` or `cancelled`, an open enumeration. A task that a stop or the host child's end cut short is `cancelled`. `links` is optional: at most 10 of `{"url": <URL>, "title": <text>}`, `title` optional, each `url` of scheme `http` or `https` and at most 2048 bytes. It holds what the Bot's agent adapter reports.
- **ACT-5.** The daemon MUST keep a finished task for 24 hours from `finishedAt`, and then answer it no more. It MUST hold at most 200 for each Bot, dropping the oldest first.
- **ACT-6.** The daemon MUST keep activity in memory alone: a restart drops it. Deleting a Bot drops its activity.
- **ACT-7.** A change of `activity`, an expiry included, is a change of the Bot's object in the watch (WATCH-3). It MUST NOT change `revision`, so a writer's `If-Match` outlives it (OBJ-7). A change of `stopping` is a change of the entry and does change `revision`.
- **ACT-8.** Starting a task while one is current replaces it, and the replaced one is recorded as `cancelled`: a Bot has one task in hand.

## Workspaces

`GET /daemon/v1alpha1/workspaces` and `GET /daemon/v1alpha1/workspaces/{name}`.

- **WS-1.** A read answers each workspace the daemon made through interface 3, with:

  | Member | Type | What |
  |---|---|---|
  | `name` | string | interface 3's name of the workspace |
  | `provider` | string | the provider's name, as PLACE-1 lists it |
  | `class` | string | the WorkspaceClass it was made from, when one was named |
  | `phase` | string, open | interface 3's phase: `pending`, `running`, `stopping`, `stopped`, `failed` or `unknown` |
  | `reason` | string | interface 3's reason, display text |
  | `for.kind`, `for.name` | strings | The Workspace object or the Bot it was made for |
  | `holder` | string | The Bot that holds it, absent when none does (ADR 0050) |

  A list answers `{"items": [...]}`, sorted by name.
- **WS-2.** Workspaces are read-only through this API. A client changes one by changing the object it was made for.

## Controller bindings

`GET /daemon/v1alpha1/bindings`, and `GET`, `PUT` and `DELETE` on `/daemon/v1alpha1/bindings/{name}`.

- **BIND-1.** A binding carries these members. Its schema follows the controller binding file of garam-bot#1367, and the two MUST stay one schema.

  | Member | Type | What |
  |---|---|---|
  | `name` | string | A DNS label, never `cluster` |
  | `botTokenUrl` | URL | The controller's interface 6 server |
  | `messageSourceUrl` | URL | The controller's interface 11 server. When absent, the controller's Bots take messages from their inbox |
  | `trust` | PEM | The roots the controller's endpoints chain to |
  | `messageJwks` | object | The RFC 7517 JWKS that the controller's messages are signed with |
  | `toolBrokerUrl` | URL | The controller's tool broker, absent if it has none |
  | `origin` | string | Answered only: `api` or `file` |
  | `revision` | string | Answered only, as OBJ-1 |

- **BIND-2.** `PUT` answers 201 or 200 as OBJ-2 does, and takes `If-Match` as OBJ-7 does. `{name}` MUST equal the body's `name`.
- **BIND-3.** A binding of origin `file`, from the daemon's configuration, MUST be answered 403 `read_only` to `PUT` and `DELETE`.
- **BIND-4.** `DELETE` of a binding that some object still names as its owner MUST be answered 409 `owner_conflict`.

## Registrations

`POST /daemon/v1alpha1/registrations`, `GET /daemon/v1alpha1/registrations`, `GET /daemon/v1alpha1/registrations/{id}`, `POST /daemon/v1alpha1/registrations/{id}/claim` and `POST /daemon/v1alpha1/registrations/{id}/report`.

A registration hands a controller's one-time token from the client that has it, such as the PC app, to the controller's connector at the place. The daemon only holds the token and never reads it.

- **REG-1.** A create carries `controller`, a DNS label naming the controller, and `token`, an opaque string of at most 4096 bytes. It need not name a binding the place holds. The daemon answers 201 with the registration, without the token:

  | Member | Type | What |
  |---|---|---|
  | `id` | string | A UUID the daemon makes |
  | `controller` | string | As sent |
  | `state` | string, open | `Pending`, `Claimed`, `Registered`, `Failed` or `Expired` |
  | `message` | string | Display text, set by the report |
  | `createdAt`, `updatedAt` | RFC 3339 times | |

- **REG-2.** The daemon MUST keep the token in memory alone. It MUST NOT write the token to a disk, a log, a crash report or any answer but REG-4's. Every answer that carries a registration MUST leave the token out, apart from REG-4's, and so MUST the watch feed.
- **REG-3.** A registration still `Pending` one hour after its creation becomes `Expired`, and the daemon drops its token.
- **REG-4.** `claim` answers 200 with `{"token": <token>}` to the first claim of a `Pending` registration. It sets the registration to `Claimed` and drops the token. Every later claim, whatever the state, MUST be answered 409 `already_claimed`. Of claims that arrive at once, at most one is answered 200.
- **REG-5.** `report` carries `state`, `Registered` or `Failed`, and a `message`. It is accepted only for a `Claimed` registration and answers 200. In any other state it is answered 409 `already_claimed`.
- **REG-6.** The daemon keeps a registration in a final state (`Registered`, `Failed` or `Expired`) for at least 24 hours, then removes it. Registrations live in memory alone: a restart of the daemon drops them all, and with them any token.

## Logins

`GET /daemon/v1alpha1/logins`, `GET /daemon/v1alpha1/logins/{harness}`, `POST` and `DELETE` on `/daemon/v1alpha1/logins/{harness}/session`, and `POST /daemon/v1alpha1/logins/{harness}/session/code`. Since 0.4.0.

A login is the place owner's sign-in to a harness's own account, such as a Claude account for the `claude-code` harness, which the owner's Bots use in place of the model gateway (interface 2's `model.userLogin`). The owner signs it in through a session: the daemon runs the harness's own official long-lived-token flow in the harness's image, answers the address the harness prints, hands the harness the code the person pastes, and writes the token the harness prints to the place's login store only once an authenticated call of the harness with it succeeds. Where the store lives, how Bots use it, and why garam never holds it is ADR 0058's. A login is the owner's alone, so the daemon serves these routes to the owner uids its configuration names (T-5).

- **LOGIN-1.** A read answers each login the place keeps, one for each harness whose Bots it runs with the owner's login, with these members. A list answers `{"items": [...]}`, sorted by `harness`. A place that keeps none answers an empty list, and a harness it keeps no login for is answered 404 `not_found` on every route above.

  | Member | Type | What |
  |---|---|---|
  | `harness` | string | The harness, as interface 2 names it, such as `claude-code` |
  | `state` | string, open | `loggedIn`, `missing`, `expired` or `unknown` (LOGIN-2) |
  | `account` | string | The account signed in, as the harness reports it, absent when it reports none. Display text |
  | `checkedAt` | RFC 3339 time | When the daemon last checked the login, absent before the first check |
  | `message` | string | Display text |
  | `session` | object | The latest session (LOGIN-3), absent when none was started since the daemon's start |

- **LOGIN-2.** `state` is what the daemon last found of the login: `loggedIn`, signed in and usable; `missing`, never signed in or signed out; `expired`, signed in once but no longer usable without a new sign-in. A change of any member of a login is a change of type `login` in the watch (WATCH-2).
  - **A verification** is one minimal authenticated call of the harness with the store's token, which the harness's provider answers or refuses. `loggedIn` MUST rest on a verification the provider answered, of the token the store still holds. A check that the harness starts with the token set, or that the store holds a token, does not make a login `loggedIn`. A token the provider refuses is `expired`; a store that holds no token of the harness's shape is `missing`.
  - **When.** The daemon verifies a login at its start, when the store holds a token other than the one it last reached a verdict on, after a task of a Bot that uses the login fails (at most once every 10 minutes), and at least every 24 hours while the login is `loggedIn`. A session verifies the token it writes (LOGIN-4). Between verifications, the daemon checks the store alone, which uses nothing of the account, at least every 15 minutes.
  - **No verdict.** A verification that reaches none, as one that cannot reach the provider, leaves `state` as the last verdict found it, and `message` says so. A daemon MUST answer `unknown`, never `loggedIn`, `missing` or `expired`, for a login it has reached no verdict on since its start, or whose store check failed.
  - **`checkedAt`** is when the daemon last verified or checked the login, and `message` says when the token was last verified.
- **LOGIN-3.** A session carries these members:

  | Member | Type | What |
  |---|---|---|
  | `id` | string | A UUID the daemon makes |
  | `state` | string, open | `starting`, `waitingForCode`, `verifying`, `succeeded`, `failed`, `cancelled` or `expired`. The first three are the session running |
  | `url` | URL | The address the person opens to sign in, present only while `waitingForCode` (LOGIN-5) |
  | `message` | string | Display text, such as why the session failed |
  | `createdAt`, `updatedAt` | RFC 3339 times | |
  | `expiresAt` | RFC 3339 time | When a session waiting for its code expires (LOGIN-8), present only while `waitingForCode` |

- **LOGIN-4.** `POST …/session`, with no body, starts a session of the harness's login and answers 201 with the login, its new `session` in it. The daemon MUST hold the answer up to 60 seconds for the session to leave `starting`, and answers it still `starting` past that; the watch then carries the rest. It MUST answer 409 `login_in_progress` while a session of the harness is running, whoever started it. A session changes the place's login store only when it succeeds: the daemon keeps the token the harness printed in memory, verifies it (LOGIN-2), and writes it to the store under a temporary name it renames into place, so until then the login a Bot uses is the one before it, and a session that ends other than `succeeded` leaves the store as it was. The daemon takes a token only where the harness printed exactly one, whole and of the harness's shape; anything else fails the session. The token is written as one file of the store, `oauth-token`, mode 0600, owned by the harness image's uid, `65532`, which the owner's Bots run as: the store is mounted read-only into each of them, whose adapter sets `CLAUDE_CODE_OAUTH_TOKEN` from it in the harness process's environment (interface 2's MODEL-1, release 0.6.0), so every process of those Bots can read the token and none can change it (ADR 0058 decision 4).
- **LOGIN-5.** The daemon MUST take `url` from what the harness's login prints, and from nothing a client sends. It MUST answer only an absolute `https` URL of at most 4096 bytes. Where the harness prints none such, the session fails, and the daemon answers no address.
- **LOGIN-6.** `POST …/session/code` carries `{"id": <session id>, "code": <the code the person pasted>}`. A `code` empty, longer than 1024 bytes, or holding a line break MUST be answered 400 `invalid_request`. Where the harness's latest session is not that `id`, or is not `waitingForCode`, the daemon MUST answer 409 `login_not_waiting`, so a session takes one code. Otherwise it hands the harness the code, holds the answer up to 60 seconds while the session is `verifying`, and answers 200 with the login. A code the harness refuses ends the session `failed`. A person who mistyped the code starts a new session.
- **LOGIN-7.** The daemon MUST keep a code in memory alone, until it hands it to the harness, and MUST NOT write it to a disk, a log, an answer or the watch. It MUST treat the long-lived token the harness prints, and every part of the harness's output but the address of LOGIN-5, the same way: the token lives in memory and, once a session succeeds, the place's store alone (LOGIN-4), and no answer, no `message` and no change in the watch carries the token or another part of the harness's output. No answer and no change in the watch carries any part of the login's credentials, which stay in the place's store (ADR 0058). `account` is display text and no credential.
- **LOGIN-8.** A session still `waitingForCode` 10 minutes after its address was answered becomes `expired`, and the daemon ends the harness's login. `DELETE …/session` ends a running session as `cancelled` and answers 200 with the login. It answers 200 and changes nothing for a session that has ended, and 404 `not_found` where the harness has had no session since the daemon's start. Once the daemon has begun writing a verified token to the store, a `DELETE` no longer stops the session: it answers 200 with the session still `verifying`, and the session ends as the write does. A session that ends other than `succeeded` leaves the store as it was.
- **LOGIN-9.** The daemon keeps sessions in memory alone: a restart drops them, and a running one with them. The login outlives the restart, since it is in the store, and the daemon checks it again at its start (LOGIN-2).

## Place credentials

`GET /daemon/v1alpha1/credentials/jwks`

The daemon issues the place's credentials to the host child (ADR 0047), which presents them to interfaces 6, 7 and 9. A server of one of those interfaces that is not the daemon, such as a controller's interface 6 server, verifies them here.

- **CRED-1.** The answer is an RFC 7517 JWKS of EC P-256 public keys, each with `kid`, `alg` `ES256` and `use` `sig`. It MUST hold every key that signed a credential still within its lifetime.
- **CRED-2.** A place credential is a compact JWS signed ES256 with a key of CRED-1. Its header carries the key's `kid`. Its claims are:
  - `iss`: `urn:garam-bot:place:<place id>`;
  - `sub`: the host child's instance (PLACE-1 `host.instance`);
  - `aud`: exactly one audience, that of the interface the credential is for. That of a controller's interface 6 server (BIND-1 `botTokenUrl`) is the binding's `name` followed by `-connector`, `garam-connector` for a binding `garam`, so a controller cannot present at another's server a credential it was sent;
  - `iat` and `exp`, with `exp` at most 3600 seconds after `iat`;
  - `jti`: unique.
- **CRED-3.** The daemon MUST make its signing keys in memory at each start and MUST NOT write them to a disk. A credential issued before a restart therefore stops verifying, as interfaces 6 and 7 require of their servers (their CRED-2). It SHOULD replace its signing key at least every 24 hours.
- **CRED-4.** A server that verifies a credential through this API MUST check the signature against CRED-1's JWKS, as well as `iss`, `aud` and `exp`. It MUST check that `sub` is the place's current `host.instance`. A Bot that a request names under interface 9's header MUST be one the place assigns to that instance: a Bot that exists, is not stopped (a pending stop is not yet a stop, STOP-6), and whose owner is the verifying controller's binding.

## Watching

`GET /daemon/v1alpha1/state` and `GET /daemon/v1alpha1/changes?after=<cursor>&wait=<seconds>`.

- **WATCH-1.** `state` answers the whole place in one snapshot, with these members:
  - `place`, as PLACE-1;
  - `objects`, as OBJ-1;
  - `workspaces`, as WS-1;
  - `bindings`, as BIND-1;
  - `registrations`, as REG-1;
  - `logins`, as LOGIN-1, since 0.4.0, and to the place owner's uids alone (T-5);
  - `cursor`, an opaque string.

  The snapshot is consistent: it holds every change up to `cursor` and none after it.
- **WATCH-2.** `changes` answers `{"cursor": <cursor>, "changes": [...]}`. Each change carries these members:
  - `type`: `place`, `object`, `workspace`, `binding`, `registration` or, since 0.4.0, `login`, which the place owner's uids alone are given (T-5). This is an open enumeration, and a client MUST skip a change whose `type` it does not know.
  - `key`: `place`; `<kind>/<name>` for an object; a login's `harness`; or the resource's name or `id`.
  - Either `value`, the resource as `state` answers it, or `deleted: true`.
- **WATCH-3.** The changes are coalesced. An answer names each key at most once, with its value at the time of the answer. It names every key that changed after `after`.
- **WATCH-4.** When a change exists after `after`, the daemon MUST answer at once. Otherwise it MUST hold the request for up to `wait` seconds and answer as soon as a change is made. An answer with no change carries the same cursor and an empty `changes`. `wait` is from 0 to 50 and defaults to 50.
- **WATCH-5.** A cursor carries the start of the daemon that made it. A cursor from another start, or one the daemon no longer holds, MUST be answered 410 `cursor_expired`. The daemon MUST hold a cursor for at least 10 minutes after making it.
- **WATCH-6.** A change becomes visible to `changes` within 1 second of the daemon making it, including the daemon's own writes of `status`.
- **WATCH-7.** The daemon MUST hold at least 16 concurrent `changes` requests. Past its bound, it answers 429 `too_many_requests` with a `Retry-After`.

## The client's obligations

These are what the client suite tests.

- **CLI-1.** The client reaches the socket as T-2 says. It reads discovery and reports an unsupported release as VER-3 says.
- **CLI-2.** The client ignores unknown members (T-6). It reads an open enumeration's unknown value as `unknown` (VER-5), and skips a change whose `type` it does not know (WATCH-2).
- **CLI-3.** On 410 `cursor_expired`, the client reads `state` again and continues from its cursor. It MUST NOT repeat `changes` with the expired cursor.
- **CLI-4.** The client backs off as T-9 says. It repeats `changes` at once after an answer, with or without changes.
- **CLI-5.** A controller MUST write only objects whose owner is its own binding, and MUST send `?owner=<its binding>` with each `DELETE`. It MUST NOT write an object of another owner or of origin `file`. It MUST NOT clear a stop flag, or cancel a pending stop, that it did not set.
- **CLI-6.** A client MUST NOT repeat a `claim` after any answer, or after no answer. It reports the failure and waits for a new registration. A connector reports every registration it claims, as `Registered` or `Failed` (REG-5).
- **CLI-7.** A client MUST NOT write a registration's token to a disk or a log. The client that created the registration drops its copy once the daemon answers 201.
- **CLI-8.** A writer writes no field newer than VER-4 allows.
- **CLI-9.** A client that signs a login in requires release 0.4.0 (VER-3). It MUST hand the person a session's `url` only where it is an absolute `https` URL, and otherwise reports the session as failed.
- **CLI-10.** A client MUST send a session's code once, and MUST NOT send it again after any answer or after no answer: it starts a new session instead. It MUST NOT write a code to a disk or a log, and drops it once sent.
- **CLI-11.** A controller MUST NOT start, answer or cancel a login's session, and MUST NOT read a login: a login is the place owner's, and the client that signs it in is one the owner uses, such as the PC app or the CLI. The daemon refuses such a call from a controller's peer (T-5).

## Daemon obligations

What `garam-bot daemon` (goal 5.4) must do beyond serving the routes above. The server suite tests what a fixture can drive. The daemon's own tests cover the rest.

- **DMN-1.** The daemon sets `metadata.generation` on an object, from 1, and increments it on each change of `spec`. Every condition it writes carries the `observedGeneration` of the spec it acted on.
- **DMN-2.** The daemon writes each Bot's `Available` condition as interface 1 STA-2 sets it, from the host child's interface 9 reports, as ADR 0047 derives it:
  - `Stopped` for a stopped Bot (STOP-3), or the host child's termination reason;
  - `Starting` until the host child first reports the Bot;
  - `Unresponsive` when the last report is more than 60 seconds old;
  - otherwise the reported condition.
- **DMN-7.** The daemon records a Bot's tasks (ACT-1) from what the host child tells it, and tells the host child of a pending stop (STOP-6). Interface 9 carries both (ADR 0047).
- **DMN-3.** The daemon writes each Workspace object's `Ready` condition as ADR 0050 derives it, with its reasons (`Running`, `Pending`, `Asleep`, `ClassNotFound`, `ProviderUnavailable`, `Failed`).
- **DMN-4.** The daemon keeps objects of origin `api`, stop flags and bindings of origin `api` across its restarts. It stores them in a directory that only its account may read, and keeps no secret value in them: interface 1 names a secret only by reference (SEC-1).
- **DMN-5.** The daemon re-reads its declarations directory on a change to it, and at least every 60 seconds. It applies the same admission to the directory's objects as OBJ-3 does. A file that fails admission is left out, and the daemon logs it by name.
- **DMN-6.** The daemon logs no request body and no `Authorization`-like value. It logs no registration token (REG-2), no login code, and no long-lived token, and it logs no harness output but the address of LOGIN-5 (LOGIN-7).
- **DMN-8.** The daemon runs a login's sessions and its checks against the place's login store one at a time, and gives Bots the login as ADR 0058 says.

## How a third party drives it

The API needs no garam and no garam-bot library:

- **From a shell.** For example, `curl --unix-socket /run/garam-bot-daemon/api.sock http://localhost/daemon/versions`, and `curl --unix-socket … -X PUT --data-binary @bot.json http://localhost/daemon/v1alpha1/objects/Bot/helper`.
- **By the CLI.** The `garam-bot` CLI is a client of this API, and every command it offers on a daemon maps onto one of the routes above.
- **As a controller** (ADR 0051 decision 6). A controller's connector:
  1. watches registrations for its own `controller` name, and claims its token;
  2. registers its binding;
  3. writes objects that name its binding as owner;
  4. follows `changes` and reads their status;
  5. verifies its Bots' place credentials as CRED-4 says.

  garam's host connector (garam#2134) is one such connector, and the PC app (garam#2128) is a client that creates registrations, reads the state, and starts and stops Bots and shows their activity.

## Open questions

- Different rights for different peers, for example a read-only client.
- A stop flag on a BotPool, and a flag that applies to all of a controller's Bots at once.
- An OpenAPI document beside this file, should a client generator need one.
- Whether a sign-in needs a second confirmation: the daemon serves the login to the owner's uids, so a process running as one of them can sign the place into an account of its choosing (T-5).
- A route that signs a login out. Until one exists, ending a session leaves the store as it was, and a person signs out with the harness's own command against the store.
- A TCP listener for a client that cannot reach a Unix socket, such as a sandboxed desktop app. It would need authentication of its own.
