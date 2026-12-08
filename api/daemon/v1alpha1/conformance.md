# Daemon local API v1alpha1 conformance

The tests an implementation of `README.md`'s daemon must pass, and the tests its client must pass, each named and mapped to the requirements it holds.

## The suite

The suite reaches a daemon only through its socket and the fixture below, never through its internals. It is built under `conformance/server/` beside this file, as a Go test behind the build tag `conformance`.

- `CONFORMANCE_SOCKET` is the path of the daemon's socket, and `CONFORMANCE_FIXTURE` the fixture command, split on white space. The suite runs as an account the daemon admits (T-4).
- `go test -tags=conformance ./daemon/v1alpha1/conformance/server/` runs it from `api/`. `make conformance-daemon`, from the repository root and a stage of `make ci`, runs it twice: against the reference daemon in `reference/`, which serves a place in memory from a directory of its own, and against `garam-bot daemon`, `internal/daemon/` served by the fixture below.

### The fixture

Each subcommand exits 0 and prints its answer as one JSON object, or exits non-zero and prints why. `reference/cmd/daemon-reference` is the reference daemon's fixture, run as `daemon-reference --dir DIR <subcommand>` against the daemon serving from `DIR`. `garam-bot daemon`'s fixture is the `daemon-fixture` verb of `cmd/garam-bot/`'s test binary (`cmd/garam-bot/daemon_fixture_test.go`), which takes the same subcommands and serves `internal/daemon/` from `DIR`.

| Subcommand | Does | Prints |
|---|---|---|
| `file-object FILE` | Places the object in `FILE`, an interface 1 manifest, as one read from the daemon's declarations directory: of origin `file` (OBJ-6). | `done` |
| `file-binding FILE` | Places the controller binding in `FILE`, as JSON, as one of the daemon's configuration (BIND-3). | `done` |
| `workspace put FILE` | Places the workspace in `FILE`, as JSON, among the place's workspaces, replacing one of its name. | `done` |
| `workspace delete NAME` | Removes the workspace `NAME` from the place. | `done` |
| `restart` | Restarts the daemon, keeping what DMN-4 keeps. | `done` |
| `task start BOT SUMMARY` | Tells the daemon, as `BOT`'s host does, that a task began (ACT-1). | `done` |
| `task end BOT OUTCOME [--link URL] [--ago DURATION]` | Tells the daemon that `BOT`'s current task ended with `OUTCOME`, `DURATION` before now, now by default. | `done` |
| `credential AUDIENCE [--lifetime DURATION]` | Issues the place's credential for `AUDIENCE`, living `DURATION`, 10 minutes by default (CRED-2). | `credential` |
| `login check HARNESS STATE` | Has the harness's check of its login find `STATE`, as the harness itself would report it, and the daemon take it (LOGIN-2). `unknown` is a check that failed. | `done` |
| `login url HARNESS URL` | Has the harness's next login print `URL` as its address (LOGIN-5). | `done` |
| `login code HARNESS` | Names the code the harness takes for its session waiting for one, as the person would read it from the address. | `code` |
| `denied-socket` | Names a socket serving the same place that admits no peer at all (T-4). | `socket` |
| `controller-socket` | Names a socket serving the same place to an admitted peer that is not a uid the place names as its login's, and the uid it does name, so its login routes are refused (T-5). | `socket`, `owner` |

## Server suite

| Test | Holds |
|---|---|
| `server/transport/the-socket-is-its-accounts-alone` | T-3 |
| `server/transport/refuses-a-peer-not-admitted` | T-4 |
| `server/transport/ignores-unknown-members` | T-6 |
| `server/transport/reads-a-body-to-1-mib` | T-7 |
| `server/transport/answers-an-error-with-its-code` | T-8 |
| `server/versions/discovery-names-v1alpha1` | VER-1, VER-2 |
| `server/place/answers-the-place` | PLACE-1 |
| `server/objects/put-creates-then-replaces` | OBJ-1, OBJ-2 |
| `server/objects/lists-sorted-by-kind-then-name` | OBJ-1 |
| `server/objects/refuses-a-body-the-path-does-not-name` | OBJ-2 |
| `server/objects/admits-as-interface-1-does` | OBJ-3 |
| `server/objects/refuses-an-owner-not-bound` | OBJ-4 |
| `server/objects/refuses-a-change-of-owner` | OBJ-5, a PUT's and a DELETE's |
| `server/objects/a-files-object-is-read-only` | OBJ-1, OBJ-6 |
| `server/objects/holds-preconditions` | OBJ-7 |
| `server/objects/delete-clears-the-stop-flag` | OBJ-8 |
| `server/stop/stops-and-starts-a-bot` | STOP-1, STOP-3's condition, STOP-4 |
| `server/stop/the-flag-outlives-a-put` | STOP-2 |
| `server/stop/now-ends-the-current-task` | STOP-5, ACT-4 |
| `server/stop/after-current-waits-for-the-task` | STOP-6, STOP-7, STOP-9, ACT-7's `stopping` |
| `server/stop/after-current-is-cancelled-by-start` | STOP-8 |
| `server/stop/after-current-completes-at-once-with-no-task` | STOP-7, STOP-9 |
| `server/stop/refuses-an-unknown-mode` | STOP-5 |
| `server/activity/records-the-current-and-finished-tasks` | ACT-2, ACT-4's links, ACT-6's delete, ACT-7, ACT-8 |
| `server/activity/keeps-24-hours` | ACT-5 |
| `server/activity/keeps-200` | ACT-5 |
| `server/activity/is-dropped-by-a-restart-which-completes-a-pending-stop` | ACT-6, STOP-10 |
| `server/workspaces/answers-the-places-workspaces` | WS-1, WS-2 |
| `server/bindings/put-creates-then-replaces` | BIND-1, BIND-2 |
| `server/bindings/a-files-binding-is-read-only` | BIND-1, BIND-3 |
| `server/bindings/refuses-to-delete-one-in-use` | BIND-4 |
| `server/registrations/never-answers-the-token-but-to-a-claim` | REG-1, REG-2 |
| `server/registrations/answers-one-claim` | REG-4 |
| `server/registrations/takes-a-report-of-a-claimed-one` | REG-5 |
| `server/credentials/a-credential-verifies-against-the-jwks` | CRED-1, CRED-2 |
| `server/watch/state-holds-every-resource` | WATCH-1 |
| `server/watch/answers-a-change-at-once` | WATCH-2, WATCH-4 |
| `server/watch/holds-a-request-until-a-change` | WATCH-3, WATCH-4, WATCH-6 |
| `server/watch/coalesces-changes` | WATCH-3 |
| `server/watch/refuses-a-wait-out-of-range` | WATCH-4 |
| `server/watch/holds-16-requests-at-once` | WATCH-7 |
| `server/restart/expires-cursors-keys-and-registrations` | WATCH-5, REG-6's drop, CRED-3, PLACE-1, DMN-4 |
| `server/logins/answers-each-login` | LOGIN-1, its 404 |
| `server/logins/reports-what-the-harness-check-finds` | LOGIN-2, each state and its change in the watch |
| `server/logins/a-session-answers-a-url-then-takes-the-code` | LOGIN-3, LOGIN-4, LOGIN-6, WATCH-1's `logins` |
| `server/logins/refuses-a-second-session-until-the-first-ends` | LOGIN-4's 409, LOGIN-8's cancel |
| `server/logins/takes-one-code-of-the-current-session` | LOGIN-6: another session's `id`, a second code, a code out of bounds |
| `server/logins/a-refused-code-fails-the-session-and-leaves-the-login` | LOGIN-4, LOGIN-6, LOGIN-8 |
| `server/logins/never-answers-the-code` | LOGIN-7, in every answer and the watch |
| `server/logins/answers-an-https-url-alone` | LOGIN-5: `http`, `file`, an `https` URL with no host, one past 4096 bytes |
| `server/logins/a-restart-drops-the-session-and-keeps-the-login` | LOGIN-9 |
| `server/logins/are-the-place-owners-alone` | T-5: the place names its login uids, a peer that is not one of them is refused, and its state and its watch carry no login |
| `server/objects/report-each-bots-auth-kind` | OBJ-9 |

The `server/activity/` tests and the `server/stop/` tests of release 0.2.0 skip against a daemon whose discovery names 0.1. The `server/logins/` tests skip against a daemon whose discovery names a release before 0.4, or whose place keeps no login, and run on the first login it lists.

Every test that refuses carries its control, the same call that is answered, in the same test.

What the suite does not hold, and why:

- T-1 and T-2 name how the daemon is started and what it serves on which socket, which a suite at one socket does not see. T-5's login-to-owner rule is held by `server/logins/are-the-place-owners-alone`, through the fixture's `controller-socket`, which names an owner uid other than the daemon's own account. The client suite holds T-2's environment variable.
- STOP-3's removal from the host child's assignment, DMN-2 and DMN-3, and DMN-1's `observedGeneration` on the conditions they write, need a host child; neither daemon runs one yet (goal 5.4). DMN-1's generation, DMN-5 and DMN-6 are held by `internal/daemon/`'s own tests.
- DMN-4 is held across the fixture's `restart`, not across a new process: the reference daemon keeps its place in memory, and `garam-bot daemon`'s fixture builds a new service over the same state directory. `internal/daemon/`'s own tests hold it across a new service too.
- ACT-1 and DMN-7 name where activity comes from, and STOP-6's 5 seconds need a host child. ACT-3's rule on what a summary holds binds the host that writes it.
- REG-3's hour and REG-6's 24 hours are not waited out.
- WATCH-6 is held only as far as the tests wait. WATCH-7's 429 past the daemon's bound is not held: the bound is the daemon's own, and a daemon with none passes.
- LOGIN-2's verifications and store checks and when they run, the 60 seconds LOGIN-4 and LOGIN-6 hold an answer, LOGIN-7's disk and log, and LOGIN-8's 10 minutes, are not waited out or seen at a socket. LOGIN-4's and LOGIN-8's store left as it was, LOGIN-4's one whole token, LOGIN-8's cancel once the write has begun, and DMN-8, bind the daemon's harness runs, which its own tests hold.
- CRED-4 binds the server that verifies a credential, not the daemon. VER-3 to VER-5 bind the client.

## Client suite

The suite for a client (CLI-1 to CLI-6, CLI-9 and CLI-10) is built under `conformance/client/`, beside the server suite. It is a Go package a client plugs into as a `client.Client` and runs with `client.Run`. It serves the client a scripted daemon of its own on a socket it names in `GARAM_BOT_DAEMON_SOCKET`, and a clock it moves, handed to the client as `Place.Now` and `Place.Sleep`: a wait of a minute takes no time, and the suite reads each wait the client asked for. `client.ReferenceClient` is the reference implementation, and `go test ./daemon/v1alpha1/conformance/client/` from `api/` runs the suite against it, as part of `make test`.

| Test | Holds |
|---|---|
| `client/CLI-1/a-client-reaches-the-socket-the-environment-names-and-reads-discovery-first` | CLI-1, T-2, VER-3: discovery before any other call |
| `client/CLI-1/a-client-reports-a-daemon-of-no-release-it-speaks-as-unsupported...` | CLI-1, VER-3: major and minor compared alone; a missing socket and a 503 reported as unreachable, not unsupported |
| `client/CLI-2/a-client-ignores-unknown-members...` | CLI-2, T-6, VER-5, WATCH-2: unknown members ignored, an open enumeration's unknown value read as `unknown`, a change of an unknown type skipped |
| `client/CLI-2/a-client-reads-a-Bot's-auth-kind...` | CLI-2, OBJ-9, VER-5: a Bot's auth kind read, an unknown one as `unknown` |
| `client/CLI-3/a-client-whose-cursor-expired-reads-the-state-again...` | CLI-3: the state read again, and the expired cursor never sent again |
| `client/CLI-4/a-client-repeats-changes-at-once-after-an-answer` | CLI-4: no wait after an answer, with or without changes |
| `client/CLI-4/a-client-whose-request-failed-waits-from-1-second...` | CLI-4, T-9: a 5xx and no answer alike, 1 second doubling to at least 30 |
| `client/CLI-4/a-client-waits-a-Retry-After-at-least` | CLI-4, T-9: a 429's and a 503's `Retry-After` |
| `client/CLI-5/a-controller's-delete-names-its-binding-as-the-owner` | CLI-5 |
| `client/CLI-6/a-client-never-repeats-a-claim...` | CLI-6: after a 200, a 409, a 503 and no answer |
| `client/CLI-1/a-client-signs-in-only-at-a-daemon-of-release-0.4-or-later` | CLI-1, CLI-9, VER-3: a daemon of 0.3 or 0.1 reported unsupported and sent no session |
| `client/CLI-9/a-client-hands-the-person-an-https-url-alone` | CLI-9: an `http` address never handed to the person |
| `client/CLI-10/a-client-never-repeats-a-code...` | CLI-10: after a 200 that failed the session, a 409, a 503 and no answer |

A client that signs no login in skips the last three: it plugs in as a `client.Login` where it does.

CLI-7, CLI-8, CLI-10's disk and log, and CLI-11 are not held: the suite sees what a client sends, not what it writes to a disk or a log, the client's `Client` writes no object, and which client a controller is the suite does not know. The PC app, garam's host connector and the `garam-bot` CLI bind their own clients to the suite where they are built.
