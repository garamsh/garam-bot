# Workspace access v1alpha1

The normative specification of garam-bot's interface 7, workspace access, at version `v1alpha1`: the protocol by which a bot's process acquires its workspace from its execution place's connector, writes the workspace's token files, dials its agent's adapter, and obtains the session's model and tool tokens. The key words MUST, MUST NOT, SHOULD and MAY are used as RFC 2119 defines them. The schemas are `openapi.yaml` beside this file. The conformance tests are `conformance.md` beside this file.

## Contents
- Scope and implementations
- Transport
- Answers and refusals
- Authentication
- Workspaces
- Files
- Dial
- Session tokens
- Limits
- Secrets
- Versioning and compatibility
- Open questions

## Scope and implementations

- **The client is a bot's process, and the server is its place's connector** (ADR 0043).
  - **The server's part.** It links interface 3's providers, holds their rights and credentials, and acts on a workspace only for the bot whose workspace it is.
  - **The client's part.** It holds no provider right. It is interface 2's caller: it writes the adapter's and the session's token files, and speaks to the adapter through this interface's dial.
- **What the protocol carries:**
  - acquiring a workspace for one of the bot's declared attachments, and reading its state;
  - writing files under the token directory;
  - connections to interface 2's port;
  - the session's short-lived model and tool tokens.

  It carries nothing else of interface 3: no exec, no read of a file, no snapshot and no delete. REACH-1 keeps it so.
- **A host of Bots** (interface 9, ADR 0047) is a client too: one process for several bots, whose credential names the host instance, and each of whose parts names its bot in `Garam-Bot` (BOT-2).
- **The server serves every bot the place runs,** whether garam declared it or the place did. Interface 7 needs no garam identity, so a bot declared at its place has a workspace too.
- **The package is the schema:** its constants name `SpecRelease`, the paths, the token directory, the dial's upgrade token, the error codes and the bounds (`doc.go`, `access.go`), its types are the bodies, and `CheckTokenPath` is FILE-1's path rule.

| Implementation | Place | State |
|---|---|---|
| `reference` | none: it issues its own place credentials, models workload instances and their restarts, holds its bots and workspaces in memory, echoes on each workspace's interface 2 port, and issues stub session tokens | the reference implementation, built, passing the server suite |
| `operator/cmd/connector` | a user's cluster (`operator/docs/architecture/connector.md`, garam-bot-operator ADR 0099) | first production implementation, built in `operator/internal/workspaceaccess`, passing the server suite over a harness (garam-bot#1281) |
| the daemon | a PC or a naru host (ADR 0039) | second production implementation, built in `internal/daemon` over the container provider. Its server suite run over a harness skips what needs the deletion sweep, which it does not have (garam-bot#1439) |

## Transport

- **T-1.** The server MUST serve HTTPS, TLS 1.3 at least. The client MUST verify the server's certificate against the trust the place gives it, and nothing else, and MUST read that trust again when it changes. At a cluster, the listener and the trust are interface 6's.
- **T-2.** Every call is under `PathPrefix`, `/workspace-access/v1alpha1/`.
  - **Bodies** are JSON with the members named below.
  - **Unknown members.** Both sides MUST ignore a member they do not know in an answer. The server MUST refuse a request body naming a member it does not know with 400 `invalid`, so a newer client learns its member was not taken.
- **T-3.** Every refusal is `ErrorBody`, `{"error": <code>, "error_description": <text>}`, with one of `Code`'s codes. A client acts on the HTTP status when it does not know the code. A failure of the server's own, a panic among them, is answered 503 `temporarily_unavailable`, never with a code outside `Code`'s.

| Call | Meaning |
|---|---|
| `PUT .../workspaces/{attachment}` | Acquire the workspace of the bot's attachment: create, start or recover it, and answer its state (WS-1) |
| `GET .../workspaces/{attachment}` | The workspace's state (WS-2) |
| `PUT .../workspaces/{attachment}/files` | Write one or more files under the token directory (FILE-1) |
| `GET .../workspaces/{attachment}/dial` with `Upgrade` | One connection to interface 2's port (DIAL-1) |
| `POST .../workspaces/{attachment}/session-tokens` | The session's model and tool tokens (TOK-1) |

## Answers and refusals

| Status | Code | Meaning |
|---|---|---|
| 200 | — | `Workspace` (WS-1, WS-2) or `SessionTokens` (TOK-1) |
| 204 | — | The files are written (FILE-1) |
| 101 | — | The dial is open (DIAL-1) |
| 400 | `invalid` | A body, member, path or header the specification refuses, a path that passes through a link, or a subject TOK-1 does not take (T-2, FILE-1, DIAL-1, TOK-1) |
| 401 | `invalid_credential` | The place's credential is missing, does not verify, has expired, names another audience or more than one, lives longer than an hour, was issued before the server started, or is not bound to a running instance of the bot (CRED-2) |
| 401 | `invalid_dpop_proof` | The proof is missing, does not verify, names another method, URL or credential, is outside the clock window, or replays a `jti` (PROOF-1) |
| 401 | `invalid_key` | The proof's key is not the key pinned to the instance, or to the host's bot (PIN-1) |
| 403 | `unknown_bot` | The credential names no bot the place runs: a workload that is not a bot's, or a bot in a namespace the place does not serve (BOT-1). Or `Garam-Bot` names no bot the credential reaches: a host's request naming none, or one the place did not assign it, and a single bot's naming another (BOT-2) |
| 404 | `not_found` | An attachment the bot does not declare, or the bot's workspace for it does not exist yet (BOT-1, WS-2) |
| 409 | `not_running` | The workspace is not running (FILE-1, DIAL-1) |
| 409 | `deleting` | The workspace's earlier incarnation is still being deleted; acquire again after `Retry-After` (WS-1) |
| 413 | `invalid` | The files' content is above 64 KiB (FILE-1) |
| 422 | `unsupported` | The server cannot serve the attachment as declared: its form, its class or its harness (WS-1) |
| 429 | `temporarily_unavailable` | A limit of the bot or of its instance is reached: try again after `Retry-After` (LIMIT-1 to LIMIT-3) |
| 503 | `waiting_for_gateway` | The place has no issuer of session tokens, holds no view yet of the tools of a bot that declares tools, or the call carries no subject for a tool WS-1's answer names `federated` (WS-1, WS-2, TOK-1) |
| 503 | `temporarily_unavailable` | The server, a provider or an issuer cannot answer now: try again after `Retry-After` where it is given |

Interface 3's errors reach the client so:

| Provider error | Answer |
|---|---|
| `ErrInvalid` from the spec the server built, the class's resources among them | 422 `unsupported`, with the reason |
| `ErrUnsupported` (NET-1, EXEC-2, SNAP-3) | 422 `unsupported`, with the reason |
| `ErrConflict` | 503 `temporarily_unavailable`: the server's names are its own, so a conflict is the server's to cure |
| `ErrDeleting` | 409 `deleting` with `Retry-After` |
| `ErrNotRunning` | 409 `not_running` |
| `ErrNotFound` | 404 `not_found` on a read, acquire creates |
| `ErrFileNotFound`, `ErrSnapshotNotFound` | not reachable: interface 7 reads no file and restores no snapshot |
| any other failure | 503 `temporarily_unavailable` |

## Authentication

- **CRED-1.** Every request MUST carry `Authorization: Bearer <credential>`, a place credential naming the bot's workload instance, or its host's (BOT-2), of this interface's own audience. The client MUST read it again for each request. At a cluster it is a projected ServiceAccount token of the audience `garam-workspace`.
- **CRED-2.** The server MUST answer 401 `invalid_credential` to a credential that:
  - is missing or does not verify;
  - has expired, names another audience, or names the server's own with any other: its `aud` is exactly the server's one audience;
  - lives longer than an hour, or carries no `iat`;
  - was issued before the server started;
  - is not bound to a running workload instance of the bot, where the place's credential names one.

  Unlike interface 6's, the credential is not spent by use, and serves every request while it lives.
  - **The instance.** At a cluster it is the Pod the credential names, by name and UID, with its `runtime` container's `containerID`, read from `status.containerStatuses` while that container's state is `running`. A Pod whose `runtime` container is not running is no running instance.
  - **Caching the binding.** The server MAY keep a credential's binding to its instance for at most 10 seconds.
- **KEY-1.** The client MUST sign every request with the ES256 key its process made at start, interface 6's KEY-1 key, and MUST NOT write, send or hand over its private key.
- **PROOF-1.** Every request MUST carry in `DPoP` one proof (RFC 9449): a compact JWS with `typ` `dpop+jwt`, `alg` `ES256` and `jwk` the public key, and the claims below.
  - **The claims.** `htm` the method, `htu` the request's URL without its query, `iat`, a fresh `jti`, and `ath` the base64url SHA-256 of the credential.
  - **What the server refuses.** It MUST answer 401 `invalid_dpop_proof` to a proof that:
    - does not verify;
    - names another method or credential;
    - names a `htu` whose scheme, host and port are not one of the server's configured origins, or whose path is not the request's;
    - carries an `iat` more than 60 seconds from the server's clock;
    - carries a `jti` the server has seen in the last 120 seconds.
  - **The challenge.** Every 401 carries `WWW-Authenticate: DPoP error="<code>", algs="ES256"`.
- **PIN-1.** The server MUST pin the first key whose proof verifies for a workload instance, and MUST answer every later request of that instance under another key with 401 `invalid_key`, the one answer for that case. For a host the pin is each bot's: the first key whose proof verifies for a request naming the bot, so each part of the host signs with its own key (BOT-2).
  - **Why the first key is the right one.** A credential is projected into its instance alone, so the first key presented is the instance's process's. A credential read later, from transit or a log, obtains nothing without that key.
  - **A restarted container** is a new instance, so its new process pins its own key. Before it answers `invalid_key`, the server MUST read the instance again from its source, not from a cache, so a restart it has not yet seen is not refused.
  - **One server.** The place MUST run one such server at a time, so no two hold different pins.
  - **Pins are lost to a restart of the server.** Because CRED-2 refuses credentials issued before it started, a credential leaked before the restart cannot pin a foreign key after it.
  - **Dropping pins.** The server MUST drop the pin of an instance that no longer exists, and a host's pin for a bot no longer assigned to it.
- **BOT-1.** The server MUST resolve the bot, and its attachments, from the credential and what the place runs, never from the request.
  - **A workload that is not a bot's,** or a bot in a namespace the place does not serve, is answered 403 `unknown_bot`.
  - **An attachment the bot does not declare** is answered 404 `not_found`, the same answer as an attachment of another bot.
- **BOT-2.** A request MAY carry `Garam-Bot: <name>`, the bot it is for, and MUST carry it with a host's credential: one naming a host instance of interface 9.
  - **A host's request.** The server MUST resolve the bot from the header against what the place assigned the host instance (interface 9's ASSIGN-1), and MUST answer a request naming none, naming one more than once, or naming one the place did not assign the instance, 403 `unknown_bot`. A bot unassigned is no longer reached, nor is a bot made again under its name since it was assigned, which is another bot (BOT-1).
  - **A single bot's request.** A header naming another bot than the credential's is answered 403 `unknown_bot`. The header selects a bot and never widens what the credential reaches.
  - **Each bot's own.** For a host, PIN-1's pin, LIMIT-2's limit and DIAL-3's bound on an instance's dials are each bot's, so one part of the host neither steals nor starves another's.
  - **A host is one trust boundary.** Bots hosted in one instance share a trust boundary, since every part of a host holds the host's credential, so Shared Bots of one pool can act for each other through their host. A user who wants a bot isolated declares it Dedicated, which runs it as a host of one under its own ServiceAccount (ADR 0047 decision 7).
- **AUTH-2.** A client that is answered 401, whatever its code, MUST wait before its next request: from 1 second, doubling to 60 seconds, reset by an answer that is not 401. The place replaces a credential in its own time, and a server that restarted refuses the earlier one until then.

## Workspaces

- **WS-1.** `PUT` acquires the workspace of the attachment, with no body.
  - **What it does.**
    - It creates the workspace where none exists, and starts it where it is stopped.
    - Where it has failed, it recreates the workspace's workload, keeping its data volume as a stop and a start do. An interface 3 implementation whose failed workspace has lost its volume answers `failed` with that reason.
    - Otherwise it changes nothing.
    - **What a start loses.** A stop and a recovery keep the data volume alone, and the token directory is not on it, so an acquire that started or recovered the workspace leaves no token there. The client writes its tokens again with FILE-1 after such an acquire, as TOK-2 writes them.
  - **Naming.** The server names the workspace from the bot's identity and the attachment, so no bot reaches another's, and a bot made again under the same name, with a new identity, gets a new workspace.
  - **The spec.** It builds the workspace's interface 3 spec from the attachment's WorkspaceClass and the place's configuration: the image for the bot's harness, interface 2's `Port`, and the egress the place gives that provider's workspaces.
  - **What it refuses.** An attachment the server cannot serve is answered 422 `unsupported` with its reason: a provider the place does not run, a harness with no image, a class interface 3 refuses, or a form of attachment this release does not serve.
  - **No view of the bot's tools yet.** Where the bot declares tools and the place holds no view yet of which it holds available, the server MUST answer 503 `waiting_for_gateway` with `Retry-After` in place of the workspace, as TOK-1 does. The acquire is still made, and a later one changes nothing more. An answer of no tools would have a client that reads it once run without the tools it waits on.
- **WS-2.** `GET` answers the same `Workspace` and changes nothing. It answers 404 `not_found` before the first acquire, and waits as WS-1 does while the place holds no view of the bot's tools.
- **The answer.** `Workspace` is:
  - `attachment`: the attachment's name;
  - `phase`: one of interface 3's phases;
  - `reason`: why it is pending, failed or unknown, and empty otherwise;
  - `model`: `{"baseUrl": <url>, "trust": <PEM>}`, the model gateway this workspace reaches, and the roots its certificate chains to where TRUST-1 asks for them;
  - `tools`: an array of `{"name": <tool>, "url": <MCP URL>, "trust": <PEM>, "federated": {"audience": <audience>}}`, one per tool the bot may use, at the tool proxy this workspace reaches.
    - `trust` is the roots the tool proxy's certificate chains to, where TRUST-1 asks for them.
    - `federated` is present only for a tool whose token the place obtains by an exchange of the bot's own token at the tool's issuer. Its `audience` is the audience that token is issued for, which TOK-1's subject carries.
  - **A tool the place holds unavailable is absent** from `tools`, so TOK-1 waits on none of them. Among them are:
    - a `garam` tool, until the broker's B6;
    - a `secretRef` tool whose Secret does not opt in for its server (interface 1's TOOL-2);
    - a `federated` tool whose `audience` a service of the place's own accepts (TOK-1).
- **TRUST-1.** Where the workspace's system roots do not verify the model gateway's certificate, `model.trust` MUST carry the roots it chains to, as `CheckTrust` takes them: one or more PEM `CERTIFICATE` blocks, `MaxTrustBytes`, 16 KiB, at most, and nothing else. Where they do, it MAY be absent. A server MUST NOT answer a root the gateway's chain does not end in.
  - **A tool's `trust`** holds to the same rules for the tool proxy's certificate.
  - **A root that replaces another** MUST be answered beside it for `TrustOverlap`, an hour, before the gateway or the tool proxy serves a chain ending in it. The root replaced stays in the answer while a chain ending in it is still served.
  - **Why an hour.** A client writes the trust with its tokens (TRUST-2), at least every 40 minutes, so a new root reaches the workspace before the gateway's chain ends in it.
- **WS-3.** While the phase is `pending`, the answer MUST carry `Retry-After`, and the client MUST NOT read again sooner. A client that is given none backs off from 1 second, doubling to 60.
- **VER-2.** A client MUST read a phase it does not know as `unknown`.
- **What the server deletes.** It deletes a workspace once the bot that owned it is gone, as the place decides it safely (at a cluster, garam-bot-operator ADR 0099). The client deletes nothing.

## Files

- **FILE-1.** `PUT .../files` writes the files of the body, `{"files": [{"path": <path>, "content": <base64>}, ...]}`, each whole, through interface 3's `WriteFile`.
  - **The paths.** A path `p` is taken only where `path.Clean(p) == p`, `p` begins with `TokenDir`, `/run/garam-bot/`, and `p` is longer than it. Any other path MUST be answered 400 `invalid`, and nothing of the body is written.
  - **Links.** The server MUST NOT follow a symbolic link at any component of a path. Code in the workspace can plant a link, and a token written through it would land where that code chose, outside `TokenDir` among other places.
    - **At the final component**, the server replaces the link, never the file the link names.
    - **At any other component**, the directory `TokenDir` itself among them, it writes nothing through the link, and answers 400 `invalid` with that path as a failure of the order below.
    - **How a server holds it.** It resolves each component with no link followed, as `openat2` with `RESOLVE_NO_SYMLINKS` does, and not by reading the path first, which code in the workspace can change between the read and the write.
  - **The size.** The body holds 1 to 16 files. Content above 64 KiB in all MUST be answered 413 `invalid`.
  - **The order.** The files are written in the body's order. A failure answers which path it reached, `{"error": ..., "path": <path>}`, and the files before it stay written.
  - **The answer.** It is 204 once every file is written. A workspace that is not running is answered 409 `not_running`.
- There is no read. The client knows what it wrote.

## Dial

- **DIAL-1.** The dial is an HTTP/1.1 upgrade alone.
  - **The protocol.** The client MUST offer only `http/1.1` by ALPN on the connection it dials on. An upgrade does not exist in HTTP/2.
  - **The request.** `GET .../dial` carries `Connection: Upgrade` and `Upgrade: workspace-access-dial/v1alpha1`, `DialProtocol`, and no body. Any other upgrade token is answered 400 `invalid`. The request names no port.
  - **The answer.** Once the server holds a connection to interface 2's `Port`, 7700, in the workspace, it answers `101 Switching Protocols` with `Connection: Upgrade` and `Upgrade: workspace-access-dial/v1alpha1`.
  - **The splice.** From then on the server MUST pass bytes both ways unchanged until either side closes, and MUST NOT read or log them.
  - **A workspace that is not running** is answered 409 `not_running`.
- **Authentication inside.** The connection authenticates nothing. The adapter's own token, interface 2's AUTH-1, is what the adapter takes.
- **DIAL-2.** A connection broken by the server, a restart among them, MUST be dialled again by the client after a back-off from 1 second, doubling to 60, reset by a 101. The adapter keeps its session and events, so the client reads on from the last event it read.
- **DIAL-3.** The server MUST bound its dials:
  - at most 4 open at once for a workload instance, or for each bot of a host instance (BOT-2), a dial past it answered 429 `temporarily_unavailable`;
  - at most the place's configured number open in all, a dial past it answered 503 `temporarily_unavailable`;
  - a dial idle for 120 seconds closed. That is above interface 2's `MaxWait` of 50 seconds, so a long poll never idles a dial out.
- **DIAL-4.** The server MUST close an instance's open dials when the instance ends, when its bot is gone or is unassigned from its host (BOT-2), and when the workspace stops or is deleted. A dial never outlives the authority it was opened under.

## Session tokens

- **TOK-1.** `POST .../session-tokens` answers `SessionTokens`:
  - `model`: `{"token": <token>, "expiresIn": <seconds>}`;
  - `tools`: an object keyed by each tool name of WS-1's answer, each `{"token": <token>, "expiresIn": <seconds>}`.

  Each token lives at most an hour, and grants nothing outside its own service and this bot's workspace.
  - **The issuers.** The server obtains the tokens from the place's model gateway (interface 5) and tool proxy for the bot, and MUST NOT keep them past its answer.
  - **No issuer.** A server with no issuer configured MUST answer 503 `waiting_for_gateway`.
  - **No view of the bot's tools yet.** Where the bot declares tools and the place holds no view yet of which it holds available, the server MUST answer 503 `waiting_for_gateway` with `Retry-After`, and no token is issued. A tool absent from a view the place holds is unavailable, and is not waited for. WS-1 and WS-2 wait the same way.
  - **The body.** The call carries no body, or `TokensRequest`, `{"subjects": {<tool>: <token>}}`.
    - **What a subject is.** For each tool WS-1's answer names `federated`, the client sends the bot's own token issued for that tool's `audience`. The server passes it to the tool proxy, which exchanges it at the tool's issuer (interface 8's FED-1).
    - **What the server takes.** A subject is a JWT the place issued for the calling workload, as it issues the call's credential (CRED-2), and the server MUST check that it:
      - has an `aud` of exactly one audience, the tool's;
      - names the calling bot: the claims that name its workload resolve, as BOT-1 resolves the call's credential, to the same bot's namespace, name and uid. At a cluster those claims are `sub`, `system:serviceaccount:<namespace>:<name>`, and `kubernetes.io`'s `namespace` and `pod`, and the bot is the one whose Pod that is;
      - carries `exp` and `iat`, has not expired, and lives at most `MaxCredentialLife`, an hour;
      - is at most `MaxSubjectBytes`, 16 KiB.

      At a cluster the server may check it as it checks the call's credential for CRED-2, verifying its signature against the API server's ServiceAccount issuer and keys and reading the live Pod it is bound to, whose name and uid must be the calling instance's. A TokenReview of the tool's audience is another way: the API server then verifies its signature, its audience and the Pod it is bound to, but admits a token naming the tool's audience among others and answers no `exp` or `iat`. Either way the server reads the JWT's `aud`, `exp` and `iat` itself, as it reads the call's credential for CRED-2, and refuses one that names more than one audience or that the bullets above refuse.
    - **What is refused.** A subject for a tool the answer does not name `federated`, or one the server does not take, MUST be answered 400 `invalid`, and no token is issued.
    - **A federated tool with no subject.** The call MUST be answered 503 `waiting_for_gateway`, and no token is issued, the model's among them. A client of an earlier release sends none, and its bot waits as a bot with no issuer does.
    - **Keeping them.** The server MUST NOT keep a subject past its answer. A subject is a token, so SEC-1 binds it.
  - **The place's own audiences.** The place MUST NOT issue a subject for an audience any service of its own accepts, and MUST hold such a tool unavailable (WS-1). At a cluster those are `garam-workspace` (this interface), `garam-connector` (interface 6), `garam-model-gateway` (interface 5) and `garam-tool-proxy` (interface 8), and the Kubernetes API server's own audiences, its `--api-audiences`, which default to its service account issuer. Otherwise a Bot could name one of them and have its own credential for that service sent to the tool's issuer.
  - **The order.** A call is refused in this order, the first that applies answering:
    1. the body and its subjects, 400 `invalid`;
    2. a workspace not acquired, 404 `not_found`;
    3. no issuer, or no view of the bot's tools yet, 503 `waiting_for_gateway`;
    4. a federated tool with no subject, 503 `waiting_for_gateway`;
    5. the bot's limit, 429 (LIMIT-1).

    A subject is checked against the tools the view names, so a call the place holds no view for yet may be answered 503 before its subjects are checked.

    None of them takes from the bot's limit.
- **TOK-2.** The client MUST write the tokens into the workspace's token files with FILE-1, and MUST obtain and write new ones before two thirds of the shortest `expiresIn` have passed. So none in the workspace is more than an hour old (interface 2's CRED-1).
- **TRUST-2.** A client that gives its harness `model.trust` MUST write it into one file under `TokenDir` in each of TOK-2's writes, from a read of the workspace (WS-2) made for that write. Where the answer carries no trust, it writes none. A trust `CheckTrust` refuses MUST NOT be written, and the client writes no tokens with it. The trust is no secret, and interface 2's `model.trustFile` names its file to the adapter.
  - **A tool's trust.** A client that gives its harness a tool's `trust` writes it the same way, one file for each tool, and interface 2's `tools[].trustFile` names it.

## Limits

- **LIMIT-1.** The server MUST limit, for each bot, the calls that reach a provider or an issuer: acquire, a write of files, a dial, and session tokens. A call past the limit MUST be answered 429 `temporarily_unavailable` with `Retry-After`, to that bot alone.
  - **What takes from it.** A call refused before a provider or an issuer is asked takes nothing, and no bot's calls take from another bot's. A read of the workspace (WS-2) takes nothing from it.
  - **Its size.** The limit is the server's to choose, and MUST leave room for a client's course: a renewal is one session tokens call and one write of files, and a reconnect one dial.
- **LIMIT-2.** The server MUST limit, for each workload instance, every request it takes; for a host instance, for each bot assigned to it, and once more for every request naming none of them, so the limits of one instance stay bounded (BOT-2). The check comes right after the credential verifies against keys the server holds, and before anything else is read for it. A request past the limit is answered 429 `temporarily_unavailable` with `Retry-After`, refused, 404 and 401 requests among them. So a process that sends refused requests costs no one but itself.
- **LIMIT-3.** DIAL-3's bounds are limits too.
- **REN-1.** A 429 or 503 carrying `Retry-After` MUST be waited at least that long, at most 60 seconds.

## Secrets

- **SEC-1.** Neither side may write a credential, a proof, a token, a file's content or the bytes of a dial to a log, a metric, an event, a status or a refusal: each MUST NOT. The server logs a call with the bot, the call and its outcome, and nothing more.

## Versioning and compatibility

- **A release of `v1alpha1` may add:**
  - a call that reaches nothing in a workspace REACH-1 names;
  - a member of an answer;
  - an error code;
  - a form of attachment WS-1 serves;
  - a phase.

  A client ignores an answer member it does not know (T-2), and reads a phase it does not know as `unknown` (VER-2).
- **REACH-1.** The interface's reach into a workspace is FILE-1's writes under `TokenDir` and DIAL-1's one port, and nothing else. A call that runs a command in a workspace, reads anything from it, writes outside `TokenDir` or reaches another port needs a new version and a decision record. A release of this version MUST NOT add one.
- **A new version is required** to:
  - remove or rename anything, or change a path;
  - widen REACH-1;
  - make a request header required;
  - change what a status means.

  A new version is served at a new path, beside the earlier one while clients move.
- **An added member of an answer** is a release, as `model.trust` is (release 0.3.0), and a tool's `trust` and `federated` are (release 0.4.0). A client of an earlier release ignores it (T-2), and its workspace verifies the gateway against its system roots, as before. TRUST-2 binds only a client that reads it.
- **A request body that an added answer member asks for** is a release, as TOK-1's `TokensRequest` is (release 0.4.0).
  - **No earlier server is sent one.** A client sends it only to a server whose answer names that member.
  - **No earlier client loses a tool it had.** A tool answers `federated` only where its declaration names a `federated` credential, which no declaration before interface 1's release 0.2.0 does. A bot whose declaration names one waits, the model's token with its tools', until its client sends the subject, as TOK-1 states.
- **`Garam-Bot`** is a release, 0.6.0, though BOT-2 requires it of some requests: it is required only with a host's credential, which a place issues only to a host of interface 9, so no client of an earlier release holds one. A single bot's request that carries no header is answered as before.
- **CRED-2's single audience** is a tightening of release 0.4.0: a credential whose `aud` names the server's own audience with another is refused. A Kubernetes TokenRequest asked for the server's audience alone gives exactly that, so no conforming client relies on a credential of several.
- **The wait for a view of the bot's tools** of WS-1, WS-2 and TOK-1 is a tightening of release 0.5.0: a server that answered such a bot no tools and its model token alone answers 503 `waiting_for_gateway` with `Retry-After`, which every client of an earlier release already waits on (REN-1).
- **A new requirement of the server** that no conforming client relies on, a tightening, is a release, as FILE-1's refusal of a link at any component is (release 0.2.0). One a client must act on is a new version.
- **VER-1.** Each release has a number, `SpecRelease` in this package, from `0.1.0`, and the `api/` module's tag moves with every release.
- **A deprecated element** is marked so here and in its Go doc comment, stays in its version, and is removed only by a new version.
- **The first stable version, `v1`,** needs two production implementations passing the suite: the cluster connector and the daemon.

## Open questions

- **The rest of an attachment.** This release serves an attachment by `template` with the `Bot` lifetime and `Exclusive` access. A `ref` to a Workspace object, `SharedRead` access and the `Session` lifetime are refused (WS-1). ADR 0050 decides a release that serves a `ref` held `Exclusive` (garam-bot#1361). `SharedRead` stays refused, since interface 3 has no read of one workspace from another, and so does `Session`.
- **A bot's own egress.** Its `permissions.egress` names hosts, which the server does not resolve into interface 3's prefixes in this release. The daemon gives a bot that declares none no network, and one that declares any the place's rule where the place allows internet, and says in the bot's status that the hosts are not enforced.
- **The issuers' wire.** The server obtains a model token by interface 5's issue surface and a tool token by interface 8's (ADR 0045). How a server at a PC and a naru host reaches them is decided with the daemon.
- **A credential at a PC and a naru host** is decided with the daemon, as interface 6's is (ADR 0039).
- **Several workspaces for one bot.** A client drives its first attachment. Whether interface 2 reaches more than one is not decided.
