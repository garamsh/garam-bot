# ADR 0053: The daemon's local API is interface 12, HTTP and JSON on a Unix socket its user alone reaches, watched by long poll

> Status: accepted
> Date: 2026-11-29

A record states one current decision and is kept current: update the body when the decision evolves; delete the record when the decision stops carrying meaning. A number is never reused or changed: a record keeps its number and file name, and a deleted record's number stays unused and is listed in the index as removed (`README.md` §Rules 3). History lives in git, not in the log.

## Context

`garam-bot daemon` is the engine of a PC place and a naru-host place (ADR 0039). Several decisions already route other programs to it through its local API:

- ADR 0039 decision 4 says the PC app reaches the daemon only through this API.
- ADR 0046 decision 8 says each Bot's `Available` condition is answered and watched here.
- ADR 0047 says the daemon runs one host child `garam-bot run` per place and serves it interfaces 7 and 9.
- ADR 0050 says a Workspace is served on its own, with its `Ready` condition.
- ADR 0051 says the daemon knows no garam. A controller reaches it here instead: it writes interface 1 objects, registers its controller binding, reads status, and verifies the place's credentials against a JWKS the API serves.

`interfaces.md` lists the API as a boundary not yet specified, and garam-bot#1234 specifies it. The daemon itself is not built (goal 5.4).

Two clients in garam are waiting on it:

- **The PC app (garam#2128).** It needs to:
  - hand garam's one-time registration token to the place;
  - show the place, its Bots and their `Available` condition, and their workspaces and state, and follow changes without polling on a timer;
  - start and stop a Bot;
  - tell a daemon whose API release it does not support from one that is down, and report it as unsupported.
- **garam's host connector (garam#2134).** It needs to:
  - take the token the app handed over;
  - register the `garam` controller binding;
  - apply and delete the objects garam places, and refuse to touch the place's own;
  - watch their status so it can report it;
  - verify the place credentials that a Bot's host presents to its interface 6 server.

  Its acceptance criterion is that it passes this API's client suite.

The forces that shaped the choices:

- **Who may connect.** Only the PC's user, or the account that runs the daemon. No network listener is wanted: ADR 0039 opens no inbound port.
- **Which clients must work.** A desktop app in any toolkit, a service written in Go, and a person with `curl`. The API is held to `docs/convention/interfaces.md` like every other interface: versioned, a conformance suite, and two implementations from the start.
- **Where it must run.** Linux now and macOS later (garam-bot#1263), so the design stays portable.
- **Secrets.** A one-time token passes through the daemon. It must not reach a disk or a log.

The precedents:

- PR #1375 puts interface 3 on a Unix socket, guarded by the socket's mode and directory, and compares HTTP and JSON with gRPC.
- Docker, Podman and snapd each serve HTTP and JSON on a Unix socket that local tools and desktop clients reach.
- Interface 4's long poll, DECL-3, is this repository's way of watching a set.

## Decision

1. **The local API is interface 12, `api/daemon/v1alpha1/`.** It is held to the interface rules: a versioned specification, `SpecRelease` from 0.1.0, and server and client suites. The specification in that directory is normative; this record says why it is shaped as it is.

2. **The transport is HTTP/1.1 with JSON bodies on a Unix stream socket.**
   - There is no TLS and no bearer token.
   - The socket is the authorization. It has mode 0600 and is owned by the daemon's account, or mode 0660 with one configured group. It sits in a directory no other account may write or enter, apart from an admitted uid that a POSIX ACL entry lets reach it (ADR 0057). Its default path is `/run/garam-bot-daemon/api.sock`, which is kept apart from the host child's `/run/garam-bot/`.
   - The daemon also checks the peer's credentials on every connection (`SO_PEERCRED`, and `LOCAL_PEERCRED` on a Mac). It admits its own uid and the uids its configuration lists, and refuses any other uid with 403.
   - Every admitted peer has the same rights, but for a login: the daemon's own account, the place owner's, alone reaches the login routes and the login data in the watch, and any other admitted peer is refused (ADR 0058).
   - Rejected alternatives:
     - **gRPC.** It needs generated stubs in every client, a desktop toolkit's included, and `curl` cannot drive it.
     - **D-Bus or varlink.** These are Linux-only, and a Mac comes later.
     - **A loopback TCP port.** Any local account can connect to one, and no peer credential identifies the caller.

3. **Versions are found at one path that never changes, `GET /daemon/versions`.** It answers:
   - each version the daemon serves, with its `SpecRelease`;
   - the daemon's own version;
   - interface 1's served release, so a writer writes no field newer than the daemon reads.

   A client compares major and minor alone (`interfaces.md`). It reports a release it does not support as unsupported rather than as an error.

4. **The resources are these:**
   - **The place:** its identifier, kind, namespace, providers and host child.
   - **Interface 1's four kinds:**
     - A client reads, applies and deletes them, under interface 1's file-form admission.
     - Each object's owner is its managed-by marker: `cluster`, or the name of a binding the place holds.
     - A write that would change an existing object's owner is refused.
     - Objects that come from the declarations directory are read-only.
     - Objects applied through the API persist across restarts.
   - **The place's workspaces:** the interface 3 workspaces the daemon made, for a Workspace object or for a Bot's template, each with its phase.
   - **Controller bindings:** registered and removed through the API, carrying ADR 0051 decision 2's members.
   - **Registrations.**
   - **The JWKS of the place's credentials.**

5. **Stopping a Bot is a flag the daemon keeps, not a field of interface 1.**
   - `stop` and `start` set the flag. It persists, and re-applying the object does not clear it.
   - The daemon removes a stopped Bot from the host child's interface 9 assignment, and writes `Available` `False` with reason `Stopped`.
   - Interface 1 has no field for this. A field would let a controller's next apply undo a person's stop, and would need a new interface 1 release that no other place reads.

   - A stop has two modes. `now` is the stop above. `after-current` lets the task in hand finish while the host takes no new message, and `start` cancels it before it completes. It is a mode of `stop`, so an older client's call means what it did. Pausing a whole place is one call per Bot.

6. **A Bot's activity is what its own host says it did, held by the daemon in memory.**
   - It is the current task and the finished tasks of the last 24 hours, bounded per Bot, each with a one-line summary that holds nothing of the message's body.
   - It rides the Bot's entry, so the one feed of decision 7 carries it, and leaves `revision` unchanged.
   - No controller supplies it: a Bot's credentials and work stay where it runs.
   - It is not stored. A history kept at rest would be a second copy of the Bot's work to guard.

7. **Watching is one long poll of the whole place.**
   - `GET .../state` answers every resource in one snapshot, with a cursor.
   - `GET .../changes?after=<cursor>&wait=<s>` answers as interface 4's DECL-3 does: at once when a change exists, and otherwise after holding the request for up to 50 seconds.
   - The changes are coalesced: each resource appears once, at its value now, or as deleted.
   - A cursor from an earlier start of the daemon is answered 410. The client then reads the state again.
   - The app, the connector and a third party each follow one feed. They do not keep a feed for each Bot. An event stream (SSE or WebSocket) was rejected because a long poll needs no other client machinery and reconnects the same way after every failure.

8. **A registration hands over a one-time token, and the daemon never reads it.**
   1. A client posts `{controller, token}`.
   2. The daemon keeps the token in memory only, never writes it to a disk or a log, and drops it after one hour if no one claims it.
   3. The watch feed shows the registration's state and never the token.
   4. The controller's connector claims the registration and receives the token. This works once: a second claim is refused, so a theft shows as the rightful connector's failed claim.
   5. The connector reports `Registered` or `Failed`.

   The daemon learns no garam: `controller` is a name, and the token is an opaque string.

9. **The place credential is a JWT the daemon signs.**
   - It is signed ES256, with a key the daemon makes in memory at each start.
   - Its claims:
     - `iss` is `urn:garam-bot:place:<place id>`;
     - `sub` is the host child's instance, as the place resource answers it;
     - `aud` is one interface's audience;
     - its lifetime is at most one hour.
   - The JWKS is served at `GET .../credentials/jwks`.
   - A restart replaces the key. So a credential from before the restart no longer verifies, which is the rule interfaces 6 and 7 already give their servers.
   - This settles the open question in `bot-system.md`.
   - The daemon keeps no key at rest. The Linux key store that garam-bot#1234 names therefore serves no garam-bot program. The key it would hold is garam's connector's (garam#2134), and the daemon does not need one.

10. **What the daemon must implement, and goal 5.4 builds, is stated in the specification's §Daemon obligations.** It covers:
   - `Available` as STA-2 and ADR 0047 derive it, and `Ready` as ADR 0050 derives it;
   - generation and observed generation;
   - persistence of what is applied, the stop flags and the bindings;
   - the watch's latency;
   - taking each Bot's tasks from the host child, and telling it of a pending stop.

11. **Out of this version:** a general model of different rights for different peers (the login is the one exception, ADR 0058), a TCP listener, and a stop flag on a BotPool. They are open questions in the specification.

## Consequences

- The PC app, garam's host connector, the CLI and a third party all speak one API with `curl`-level tooling. None of them needs garam code, and the daemon needs none of theirs.
- The API carries no authentication of its own. Every admitted local process is trusted equally, but for a login, so one compromised process of the PC's user can stop Bots or claim a registration, but cannot sign the place in (ADR 0058). This is what ADR 0039 accepted by making the PC's user the boundary.
- A person's stop survives a controller's re-apply. A controller cannot start a Bot that a person stopped, except by calling `start` itself.
- The daemon keeps a durable store of the objects, flags and bindings written through the API, beside the declarations directory.
- A restart of the daemon ends every watch with 410, makes every place credential invalid, and drops every pending registration. Clients read the state again, the host child obtains fresh credentials, and the app asks garam for a new token.
- No OpenAPI document is published in `v1alpha1`. The specification's tables and, in the second pull request, its Go types are the schema.

## Signs the decision was wrong

- A desktop toolkit or a sandboxed app cannot reach a Unix socket, so a TCP listener with a token has to be added after all.
- Clients keep re-reading the whole state because coalesced changes are not enough, which would show that a per-resource event log was needed.
- Peers need different rights, for example an app that may only read, often enough that a single trust level is a nuisance.
- A stop that a controller cannot undo confuses controllers more often than it protects a person's choice.
- Keeping the place's credential key in memory makes host restarts or daemon upgrades disrupt Bots that a persistent key would have kept running.
