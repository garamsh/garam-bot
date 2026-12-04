# Bot token v1alpha1 conformance

The tests an implementation of `README.md`'s server must pass, each named and mapped to the requirements it holds. KEY-1, REN-1 to REN-3 are the client's, held by the client suite below. PROOF-2, EXCH-1, BOT-2 and TOK-1 name what the server sends garam and answers from it, which only a server that reaches garam shows: the reference server mints its own tokens, and `operator/internal/bottoken`'s tests hold them for the cluster's connector. CRED-2's workload binding and BOT-1's resolution from what the place applied need a place that runs workloads and applies declarations; the fixture names neither, and `operator/internal/bottoken` and `operator/internal/declaration`'s tests hold them for the cluster's connector.

## The suite

The suite reaches a server only through the protocol and the fixture below, never through its internals. It is built under `conformance/server/` beside this file, as a Go test behind the build tag `conformance`.

- `CONFORMANCE_BASE_URL` is the server's base URL, `CONFORMANCE_TRUST_FILE` a PEM file of the certificates it is trusted by (T-1), and `CONFORMANCE_FIXTURE` the fixture command, split on white space.
- `go test -tags=conformance ./bot-token/v1alpha1/conformance/server/` runs it from `api/`. `make conformance-bot-token`, from the repository root, runs it against the reference server.

### The fixture

Each subcommand exits 0 and prints its answer as one JSON object, or exits non-zero and prints why.

- **What a fixture cannot model.** A fixture that cannot do a subcommand at its place prints `{"cannotModel": <why>}` and exits 0. The case that asked skips with that reason, and assumes nothing in its place.

| Subcommand | Does | Prints |
|---|---|---|
| `credential <namespace> <name>`, `credential --host <host>`, each `[--audience <audience>] [--also-audience <audience>] [--expired] [--lifetime <duration>] [--before-start]` | Issues the place's credential naming the bot `<namespace>/<name>`, as the place issues it to that bot's process, or with `--host` naming the host instance `<host>`, as the place issues it to a host's process (BOT-3). `--audience` names another audience than the server's; `--also-audience` names a second audience beside the first; `--expired` issues one already expired; `--lifetime` issues one whose `exp` - `iat` is that Go duration; `--before-start` issues one whose `iat` is before the server started, alive for 10 minutes from now. | `credential` |
| `bot <namespace> <name> --owner garam\|cluster` | Places the bot at the place, declared in garam (`garam`, and placed on the place's record by a live declaration) or declared at the place (`cluster`). | `namespace`, `name`, `owner` |
| `host <host> <namespace> [--bot <name>]...` | Makes `<host>` a host instance whose Bots are of `<namespace>`, assigned the bots each `--bot` names and no other. A host made again is assigned the bots it names now, and no longer those it does not. | `host`, `namespace`, `bots` |
| `binding <access-token>` | Reads garam's record of a token the server answered. | `jkt`, the RFC 7638 thumbprint of the key it is bound to |

### The connector's harness

`operator/test/bottoken` serves the connector's `internal/bottoken` over stand-ins for kube-apiserver's keys and Pods, the applied Bots and garam, and is its fixture. `make -C operator conformance-bot-token` runs the suite against it in the operator's `make ci`. It is built under the `e2e` tag, and no release carries it.

- **What it models.** It signs each credential with a key the service trusts as the API server's. Its stand-in garam asks for a nonce and binds each token to the proof's key. It answers `cannotModel` to `host` and `credential --host`: the connector serves no host of Bots until garam-bot#1357, so the cases of a host skip.
- **What it leaves to others.** CRED-2's workload binding and BOT-1's resolution from what the place applied are held as the introduction states.

## Server suite

| Test | Holds |
|---|---|
| `server/transport/refuses-tls-below-1.3` | T-1 |
| `server/token/bound-to-the-proofs-key` | PROOF-1, NONCE-1, TOK-1 |
| `server/token/asks-for-a-nonce-with-htu` | NONCE-1, T-3 |
| `server/credential/refuses-missing-or-unverifiable` | CRED-1, CRED-2, CRED-3 across a restart |
| `server/credential/spent-whatever-key` | CRED-3 |
| `server/credential/one-token-at-once` | CRED-3 |
| `server/bot/refuses-a-bot-not-garams` | BOT-1 |
| `server/bot/a-hosts-assigned-bot-obtains-a-token` | BOT-3, CRED-1: each part's token bound to its own key |
| `server/bot/a-hosts-request-naming-no-assigned-bot-is-unknown-bot` | BOT-3: no header, a bot never assigned, one unassigned, one the place holds none of, another namespace's, and the header given twice |
| `server/bot/a-single-bots-request-naming-another-is-unknown-bot` | BOT-3 |
| `server/credential/a-hosts-spent-for-each-bot` | CRED-3 for a host's credential |
| `server/limit/each-bot-alone` | LIMIT-1 |
| `server/secrets/no-token-in-a-refusal` | SEC-1 |

Every test that refuses carries its control, the same call that is answered, in the same test.

## Client suite

The suite for a client (KEY-1, REN-1 to REN-3) is built under `conformance/client/`, beside the server suite. It is a Go package a client plugs into as a `client.Client` and runs with `client.Run`. It serves the client a connector of its own that asks for a nonce, verifies the proof and answers a script of refusals, and a clock it moves, handed to the client as `Place.Now` and `Place.Sleep`: a wait of a minute takes no time, and the suite reads each wait the client asked for. `client.ReferenceClient` is the reference implementation, and `go test ./bot-token/v1alpha1/conformance/client/` from `api/` runs the suite against it, as part of `make test`.

| Test | Holds |
|---|---|
| `client/KEY-1/a-client-makes-a-key-of-its-own...` | KEY-1: a key for each process, the private key never sent |
| `client/REN-1/a-client-obtains-a-new-token-before-two-thirds...` | REN-1: a renewal within two thirds of `expires_in`, with the process's key kept |
| `client/REN-1/a-client-keeps-using-the-token-while-the-renewal-fails...` | REN-1: the current token kept while it lives, none once `expires_in` has passed |
| `client/REN-1/a-client-obtains-a-new-token-at-once...` | REN-1: at once on a 401, and a token not held refuses nothing |
| `client/REN-2/...` | REN-2: 1 second doubling to 60, reset by a 200, 503 and 401 `invalid_credential` alike |
| `client/REN-3/...` | REN-3: a Retry-After at least, and at most 60 seconds |

KEY-1's rule that the key is held in memory alone, never written to a file, is not held: the suite sees what a client sends, not what it writes. The runtime's client, `internal/bot`'s `TokenSource`, passes the suite in `internal/bot/conformance_test.go`.
