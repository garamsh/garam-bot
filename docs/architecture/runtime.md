# Runtime

Governs the runtime that runs one Bot or hosts several: what `garam-bot run` reads, the status contract a manager reads to learn the bot's process runs, and what the runtime image asks of the Pod that runs it. What a Bot is, is interface 1's (`api/declaration/v1alpha1/README.md`).

## Current decisions

### What it reads

- **One Bot, from `--bot-file`,** in interface 1's file form, read once at start with `manifest.Parse` (ADR 0033). A flag not given, or a file that is absent, unreadable, not one admissible object or not a Bot fails the start with `BotInvalid`. The Bot's `metadata.namespace` and `metadata.generation`, where the file carries them, are what the status reports.
- **The bot's garam token, from its place's connector, where `--connector-url` and `--credential-file` are given** (ADR 0042, interface 6 `api/bot-token/v1alpha1/`).
  - **The key.** At start the process makes one ES256 key, kept in memory and never written or sent. The token and every interface 7 proof are bound to it, so a new process obtains a new token and pins a new key.
  - **What it reads.** `--connector-trust-file` holds the certificates the connector is trusted by, and is read again at each attempt so a replaced certificate is trusted. `--credential-file` holds the place's credential naming the bot, and is read again for each request because the place replaces it. A URL given without the trust file, or without either credential file, fails the start with `Failed`, and so does a credential file given without a URL.
  - **When.** It obtains the token at start, then again once two thirds of its life have passed, and at once when it is told garam refused the token held with 401 (`TokenSource.Refused`), which drops that token. An attempt that fails, whether the connector is unreachable or refuses, keeps the token held, marks it stale and is retried after 1 second, doubling to 60, or after the `Retry-After` the connector answers. The bot goes on running.
  - **Expiry.** A token is not answered once its `expires_in` has passed, whether or not a new one was obtained.
  - **No token.** Without `--credential-file` or a controller binding (§The daemon's host child), the bot runs with no garam identity, as a cluster-owned bot does.
  - **Confinement.** The token, the proof and the credential reach no log line, error or status. The token is held in memory alone.
  - **Presented.** The mailbox's poll presents it, with a proof of each request bound to it (below), and calls `TokenSource.Refused` where garam answers 401.
- **The workspace of the Bot's first attachment, through its connector, where `--connector-url` and `--workspace-credential-file` are given** (ADR 0043, interface 7 `api/workspace-access/v1alpha1/`). A Bot with no attachment runs with no workspace. It is `Workspace` in `internal/bot`.
  - **What it reads.** `--workspace-credential-file` holds the place's credential of interface 7's audience, read again for each request. The connector's trust is `--connector-trust-file`'s, as interface 6's is. Where `--tool-subject-dir` is given, each session tokens call sends, as TOK-1's subjects, each federated tool's subject read from the file of the tool's name there, again for each call and trimmed; a missing or empty file sends none for that tool, so the call waits (`waitingForGateway`), and one over 16 KiB fails the call. No subject is logged or reported (garam-bot-operator ADR 0106).
  - **Acquiring.** It acquires the workspace until it runs. It reads a pending workspace again with a `GET` no sooner than its `Retry-After`, or after a back-off from 1 second doubling to 60 where it has none (WS-3), and acquires a stopped or failed one again, which starts or recovers it.
  - **Token files.** After every acquire it writes a fresh adapter token, at least 128 random bits (AUTH-1), at `/run/garam-bot/agent/token`. It then obtains the session's tokens and writes them, with another fresh adapter token, in one write: the model token at `/run/garam-bot/model/token` and each tool's at `/run/garam-bot/tools/<tool>/token`. It writes them again after 40 minutes, or two thirds of the shortest token's life where that is sooner (TOK-2), and after any acquire, since one that started or recovered the workspace left no token there (WS-1).
  - **The gateway's trust** (TRUST-2). Before each write of the session's tokens it reads the workspace again, and where the answer carries `model.trust` it writes the roots to `/run/garam-bot/model/trust.pem` in the same write. A trust `CheckTrust` refuses is written nowhere, and no tokens are written with it. So a root the gateway takes on reaches the workspace within one renewal.
  - **A tool's trust** (TRUST-2). Each tool's `trust` is written the same way, to `/run/garam-bot/tools/<tool>/trust.pem`. Where one renewal's files exceed FILE-1's bounds, they go in several writes, the adapter token in the first.
  - **No issuer.** While the connector answers `waiting_for_gateway`, the adapter's token is written, the status says `waitingForGateway`, and the session tokens are asked for again after the back-off.
  - **Not running.** A write or a dial answered `not_running` makes it acquire again.
  - **Waits.** After a 401 it waits before its next request from 1 second, doubling to 60, until an answer is not 401 (AUTH-2). A 429 or 503 with `Retry-After` waits at least that, at most 60 seconds (REN-1). Any other failure waits from 1 second, doubling to 60, and the bot goes on running.
  - **The dial.** `Workspace.Dial` opens one connection to the adapter's port, offering HTTP/1.1 alone (DIAL-1). The driver below dials through it.
  - **Confinement.** No token, credential, proof or file content reaches a log line, error or the status. The status names a refusal by its code alone.
- **What the bot does.** It holds its Bot until SIGTERM, which exits 0. With a workspace, it drives its adapter.
- **Driving its adapter** (ADR 0043 decision 7, interface 2 `api/agent/v1alpha1/`). It is `Driver` in `internal/bot`, interface 2's caller, and it starts with the workspace.
  - **The connection.** Each request goes over a connection `Workspace.Dial` opens, at most two at once. It carries the adapter token the workspace last wrote, read again for each request (AUTH-1). Where the adapter answers 401, the request is made once more with the token a write under way carries, or one whose write's answer was lost.
  - **The session.**
    - Once the adapter's token is written, it checks the adapter's `info` against `spec.agent.harness`, and opens no session on another harness. So a mismatch is reported while the session's tokens still wait for the place's gateway.
    - Once the session's tokens are written, it opens the session `bot` with the Bot's name, `spec.persona.instructions`, the workspace's model gateway and tools, and the token file of each. Where the place gives the model's trust and the adapter's `info` names release 0.2.0 or later, it names the trust file as `model.trustFile` (MODEL-2). An earlier adapter would refuse the member, and verifies the gateway against its system's roots. Where the place gives a tool's trust and the adapter names release 0.3.0 or later, it names that tool's file as `tools[].trustFile` (TOOL-2).
    - A session the adapter holds under another spec, from an earlier process or generation, is deleted and opened again.
    - While the workspace is not ready, it looks again every half second.
  - **Messages.** The tasks come from a `MessageSource`, one message at a time: the driver asks for the next only once the last is acknowledged, and never twice at once.
    - A message's identifier, stable across its deliveries, is its task's identifier, so a message delivered twice runs once (TASK-1).
    - **Reports.** Each message handled is a task a `TaskReporter` is told of. It is told the start with a summary naming the sender alone, one line of at most 200 characters, and the end as `done`, `failed` or `cancelled`: a stopped task, or one in hand as the process ends, is `cancelled`. Interface 2's events carry no link, so none is reported.
    - **Drain.** While a bot's `Drain` is set, the driver ends its wait for a message and asks for none, and the task in hand runs to its end. Clearing it resumes. A message is done with before its end is reported, which removes an inbox's file. A mailbox's message cannot be acknowledged then: `pollBotMailbox` acknowledges only by a poll's cursor, and that poll goes on to take a message. So a process that ends while drained is handed the last message again, and runs its task a second time, until garam offers an acknowledgement of its own.
    - A host gives both through `Options.TaskHooks`, for each Bot. `garam-bot run` and `host` give none.
    - A source that asks to be polled later is polled again after the time it asks, at most 60 seconds. One that fails is polled again after a back-off from 1 second, doubling to 60.
    - For a bot garam declared, the source is `Mailbox`, garam's long poll of the bot's mailbox (`pollBotMailbox`, garam ADR-0194), where `--mailbox-url`, `--mailbox-origin`, `--garam-root-file` and `--bot-grn` are given:
      - **What it reads.** `--mailbox-url` is garam's machine listener as the process dials it, and `--mailbox-origin` garam's machine origin, which every proof's `htu` names and every signature's `iss` is, compared as written: an origin other than `https://<lowercase host>[:<port>]` fails the start, since another spelling of it would refuse every message. `--garam-root-file` holds the root garam's certificates chain to, read again as it changes, and trusted alone. `--bot-grn` is the bot's GRN, the mailbox polled and every signature's audience. Some of them without the rest, the mailbox without `--credential-file`, or with `--inbox-dir`, fails the start with `Failed` too.
      - **The poll.** `POST /bots/{grn}/mailbox` carries the bot's token as `DPoP` with a proof of the request, and the cursor of the last message done, which acknowledges it. garam holds a poll up to 30 seconds, so one is read for 75. It goes through the proxy `HTTPS_PROXY` names, read as the client is built, and follows no redirect. A poll that fails names no URL, so no cursor, in its error.
      - **garam's answers.** A 204 polls again. A 409 polls with no cursor, and the message it named is handed out again. A 401 tells `TokenSource` the token was refused. A 429 waits its `Retry-After`. Any other refusal, 503 among them, is polled again after the back-off with the same cursor.
      - **The signature** (garam ADR-0101). Each hand-out's signature is verified before its task is given: one ES256 compact JWS of type `agent-message+jwt`, issued by the origin, addressed to the bot's GRN alone, over the message's identifier and the SHA-256 of its content, valid now within 60 seconds of skew. The keys are garam's `/message-signing-keys`, held an hour and used a day more while a read fails. A key not held reads them again, unless they were read in the last minute, and is refused only where a set read in the last minute lacks it.
      - **The message.** Its content is a `garam-message.v1` object, and its input the body, from the sender the signature's `sub` names. Its task's identifier is garam's message identifier where it is a task identifier, and `m-` and the hex of the first 16 bytes of its SHA-256 otherwise.
      - **Refused.** A hand-out whose signature or content is refused is rejected, and so acknowledged. The log names its task's identifier, its attempt and why, and nothing of its content.
      - **Unjudged** (garam ADR-0101: a redelivery, not a loss). While no keys are held, or the keys held are past their day, no poll is made, so no attempt of a message is spent. A hand-out whose key cannot be read is held unjudged and not acknowledged, and no poll is made while it is held: each `Next` reads the keys again and judges it, after the driver's back-off from 1 second, doubling to 60. Held past its signature's `exp`, it is let go unacknowledged, so the next poll is handed it again, signed anew.
    - Otherwise, and for a bot with no garam identity, the source is `Inbox` over `--inbox-dir`:
      - each regular file is one message, given in the order of the names, its name the identifier and its content the input;
      - a name starting with `.` is skipped, so a writer can rename a file into place, and so is a name that is no task identifier;
      - a file is removed once its task is done;
      - a file larger than 1 MiB, or a message rejected, is set aside as `.<name>.rejected`.
    - **`garam-bot send ID`** gives an inbox one message, read from standard input, under the task identifier `ID`: it stages the content under a name starting with `.` and links it to `ID` once whole. It refuses an `ID` that is no task identifier or is already in the inbox, and a message over 1 MiB, and leaves nothing behind. `--inbox-dir` defaults to `/run/garam-bot/inbox`, where a manager mounts a Bot's inbox. The image holds no shell, so `kubectl exec -i <pod> -- /garam-bot send <id>` is how a message reaches a Pod (garam-bot-operator ADR 0104).
    - With neither, the session is opened and given no task.
  - **Events.** It long-polls the session's events, holding up to 50 seconds (`MaxWait`), from the last it read, and skips a type it does not know (VER-2). It keeps the end of every task the events show.
    - A task is done at its `taskDone`, read now or earlier: one that ended while another task was current, or that an earlier process gave, is not waited on.
    - A task refused `busy` waits for the session's running task to end, reading its events, and is given after it.
  - **Rejection.** A message the adapter refuses as invalid, or as conflicting with another task of its identifier, three times is rejected and acknowledged, so the messages after it are given. So is a message whose identifier is no task identifier.
  - **Dialling again.**
    - A connection the adapter breaks, or a dial that fails, is dialled again after a back-off from 1 second, doubling to 60, reset by a dial answered 101 (DIAL-2).
    - It reads on from the last event it read, and gives the current task again, which the adapter runs once (TASK-1). Nothing repeats where the connector restarted.
    - A restarted workspace or adapter holds no session, and the current task is given to the session opened again, so it runs a second time: delivery is at least once.
  - **A restarted adapter.** An adapter that refuses both tokens, as one restarted with an empty token directory does, has the workspace write its tokens again at once, rather than when they are due in up to 40 minutes. It then has the session opened again. The adapter's token is written even while the session's tokens wait for the place's gateway.
  - **Failures.** Any other failure, a refusal or the harness mismatch among them, leaves it running. It is tried again after a back-off from 1 second, doubling to 60, reset once a task is given or an event read. The status file names the reason.
  - **Confinement.** No input, event content, file content, adapter message or token reaches a log line or the status file. The log names task identifiers, event types and outcomes alone.

### The status contract

- **The status file.** `run` writes it at `--status-file`, `/run/garam-bot/status.json` by default, every 5 seconds, replacing it by a rename. It holds:
  - `state`: `Running`, or `Stopped` once SIGTERM has stopped the bot;
  - `heartbeat`: when it was written;
  - `bot`: namespace, name and generation;
  - `token`: when the token held was obtained (`obtainedAt`) and when it expires (`expiresAt`), both absent before the first, and whether the latest attempt failed (`stale`). It is absent for a bot with no garam identity.
  - `workspace`: the `attachment`, its `phase` and `reason` as the connector last answered, `waitingForGateway`, when the session's tokens were last written (`tokensWrittenAt`), and the code of the latest refusal (`refusal`). It is absent for a bot with no workspace.
  - `availability`: whether the bot can take a message now (`available`), why not (`reason`) and the process's time of its last change of either (`since`), for every bot with or without a workspace or a garam identity (ADR 0046 decision 2).
  - `session`: the session's `state`, the `reason` no task runs where none can (`waitingForWorkspace`, `harnessMismatch`, `adapterUnavailable` or `messageSourceUnavailable`), the last task's `id` and `outcome` (`lastTask`), and how many messages were `completed`, `failed`, `stopped` and `rejected`. It is absent for a bot with no workspace.
- **`garam-bot status`** prints the status file as it holds it, with `--status-file` as `run` has it, and fails where there is none. The image holds no shell to read the file with, so `kubectl exec <pod> -- /garam-bot status` is how it is read from outside the Pod (garam-bot-operator ADR 0104).
- **`garam-bot probe`** exits 0 only while the file says `Running` and its heartbeat is at most 30 seconds old. Otherwise it exits 1 and prints why. The Pod declares it as the container's liveness probe and, for a host of one, its readiness probe; a host of several's readiness probe is `garam-bot probe --hosting` (ADR 0047 decision 3, below). The kubelet reports the answer on the Pod, and nothing dials the container.
- **A failed start** exits 1 and writes `<Reason>: <message>` to `--termination-log`, `/dev/termination-log` by default, which the kubelet reports as the container's termination message. `Reason` is `BotInvalid` or `Failed`, the second for a start the first does not name, such as a `--connector-url` without its files.
- **How a manager reads it.** A Bot's `Running` condition (interface 1 STA-1) is `True` while the container is ready and `False` otherwise. While the container is not ready, the condition's reason is the termination message's reason where the container last terminated, and `Starting` otherwise. Writing the condition is the manager's. garam-bot#1352 changes this at a cluster: `Running` from the container running, and interface 1's `Available` (STA-2) from the host's interface 9 reports (ADR 0046 decision 3, ADR 0047 decision 4).
- **Availability (ADR 0046 decision 2).** `reason` is one of interface 1's STA-2 reasons the process can know, the first that holds in this order:
  - `Stopped`, once SIGTERM has stopped the bot;
  - `NoWorkspace`, for a bot the process runs with no workspace;
  - `NoMessageSource`, for one with neither a mailbox nor an inbox;
  - `WaitingForGateway`, where the session's reason is `waitingForWorkspace` and the workspace waits for the place's gateway, otherwise `WaitingForWorkspace`, `HarnessMismatch`, `AdapterUnavailable` or `MessageSourceUnavailable` for the session's reason of that name;
  - `Starting`, while the session has no state yet;
  - `Available`, while the session is open and no reason is set, working on a task included.

  `garam-bot probe --available` exits 0 only while `available` is true and the heartbeat is at most 30 seconds old, and prints the reason otherwise, a status that states none included. `garam-bot probe` keeps its meaning and stays the Pod's liveness probe. This is the form for a host of one bot, at `--status-file`; a host of several writes each bot's `availability` in its own status file and takes `--bot NAME` (ADR 0047 decision 3, below).

### A host of several Bots

ADR 0047. `--bots-dir` is built (garam-bot#1355), as are `--hosting-url`, interface 9's reports and the `Garam-Bot` header of interfaces 6 and 7 (garam-bot#1231). `garam-bot daemon` starts a host with `--hosting-url` as its one host child; a BotPool's hosts are garam-bot#1357.

**The daemon's host child** is `garam-bot run` from the daemon's own binary (ADR 0047 decision 8):

- The daemon serves it interface 9 over TLS on loopback. The trust, the credential, the child's status and its termination message are files in `--host-dir`, and the credential is replaced in place before it expires.
- Each Bot's inbox is under the daemon's state directory, so waiting messages outlive a restart.
- **Who reaches the daemon.** Its own uid, each `--admit-uid`, and each uid that has a file in `--admit-dir`, named by the uid. The directory is read every second, so admitting and revoking need no restart; it names nobody unless it and its parent are directories only root or the daemon's account may change, and 500 uids at most. Each uid of the directory is let reach the socket by a POSIX ACL entry, which a session that is already running holds at once; a revoked peer is refused from its next request. `garam-bot admit` writes the files of the packaged `/etc/garam-bot/admit.d` (ADR 0057).
- It runs whether or not the place holds a Bot. A child that ends is started again, as a new instance, after a delay that grows while it keeps ending soon. Its termination reason is each Bot's `Available` reason until the next start.
- On stop the daemon sends SIGTERM, waits for the child and kills it after a grace period. On Linux the kernel also signals the child where the daemon is gone without stopping it.
- **Workspaces.** With `--container-host`, `--workspace-helper-image` and `--workspace-image HARNESS=IMAGE`, given together, the daemon links the container provider and serves the child interface 7 on the same listener, under the same trust, with a second credential of the audience `garam-workspace`, replaced as the first is. With none of them the child is given no connector flags, and a Bot runs with no workspace and reports `NoWorkspace`. Giving some of them fails the start. A WorkspaceClass the daemon serves names `provider: container`; any other is answered `unsupported`. On a Linux PC the three are set in the package's `/etc/garam-bot/daemon.env`, which leaves them unset, and the package ships a class ([daemon-linux.md](../operations/daemon-linux.md)).
- **A workspace's network** is off by default. `--workspace-network`, with the three flags above and refused without them, gives each workspace made from then on the public IPv4 internet, where the Bot declares `permissions.egress`: the daemon links a second container provider with no network, and a Bot that declares none has its workspace there. Such a workspace MUST NOT reach any private address (RFC 1918, `fc00::/7`, `100.64.0.0/10`), any link-local address (`169.254.0.0/16`, `fe80::/10`), any loopback address but its own, or any address of the host (ADR 0055). DNS is answered by public resolvers. The container provider cannot narrow to the hosts a Bot declares, so its `EgressNarrowed` condition is `False` with the reason `HostsNotEnforced`. A workspace made while the flag was off keeps no network. When the daemon starts with the flag off, it stops the holders of the place's networked workspaces, so a running one loses its network, and each is refused until it is deleted. The filter needs the host kernel's nftables, with `inet` reject and connection tracking; without them every networked Create fails.
- **The user's login** is off by default. `--user-login-dir DIR`, at a PC and with a `claude-code` image among `--workspace-image`, mounts the host folder DIR read and write at `/claude-login` into each `claude-code` workspace made from then on, with `CLAUDE_CONFIG_DIR` naming it and `HOME` at `/workspace/.home` on the data volume (ADR 0056). The engine reads DIR, not the daemon. A workspace made while the flag was unset holds no login. When the daemon starts without the folder a running workspace mounts, it stops it, and refuses it until it is deleted. The harness reaches its model with the login only with `--workspace-network`. ADR 0058 replaces this read-write mount with a read-only one, and gives each Bot its own Claude state, once it is built.
- **What that server does not serve yet.** It has no model gateway, so its model base URL is empty and only a PC's user's login reaches a model. It has no tool proxy, so a Bot with tools waits for the gateway. It issues no session token. It deletes no workspace of a Bot that is gone (garam-bot#1439). A workspace has no network unless the daemon is started with `--workspace-network` and the Bot declares `permissions.egress`. It serves interface 12 at release 0.3.0, with no login session, so the login folder is signed in by hand until it serves 0.4.0's (ADR 0058); it will then name the login's owner uids in its configuration, which at the package's system account are the people admitted by uid.
- The daemon serves no interface 6 (garam-bot#1231). A Bot's controller serves it, as below.
- **A Bot's controller token.** For each controller binding the daemon writes a credential of the audience `<binding name>-connector` (interface 12's CRED-2) into `--host-dir`, and replaces it every 10 seconds, since a server takes one once for a Bot and refuses one issued before it started. It gives the child that directory as `--binding-credential-dir`. A part whose assignment carries a binding obtains the Bot's token from the binding's `botTokenUrl`, trusting its `trust` alone, with that credential, `Garam-Bot` and the part's key, on the schedule above.
  - **No binding.** A Bot the place declared has none, and runs with no controller identity.
  - **Server unreachable or refusing.** The Bot starts and takes its inbox's messages without a token: the token is no part of `Available`. The status says `token.stale`, and the part retries as above.
  - **A binding it cannot use,** one whose `botTokenUrl` is not `https` or whose `trust` holds no certificate, leaves the Bot not started, `Failed`.
  - **A changed binding,** as a controller makes by writing new roots, restarts the parts of its Bots and cancels a task in hand (interface 9's ASSIGN-3).
  - **No token exchange.** A binding names no token endpoint a part exchanges its token at, so a declared service is `tokenEndpointRefused`.

- **Its Bots, of one namespace,** come from exactly one of `--bot-file`, a host of one as above, `--bots-dir`, a directory of Bot files read again every 5 seconds, or `--hosting-url`, interface 9's assignment from its connector. Giving more than one of them, or none, fails the start.
  - `--bots-dir` needs `--namespace`, a DNS label: the one namespace the host runs Bots of. A Bot that states no namespace is of the host's; one of another namespace is not started.
  - Each regular file of the directory is one Bot, read with `manifest.Parse`, following links and skipping a name starting with `.`, so a writer can rename a file into place.
  - Two files of one Bot name: the file whose name sorts first runs it, and the other is not started.
  - A directory that cannot be read at start fails the start; one that cannot be read later leaves every part as it is.
  - `--hosting-url` needs `--hosting-trust-file` and `--hosting-credential-file`, takes its namespace from the assignment and refuses `--namespace`. The host makes its own key at start, apart from every part's, and long-polls the assignment. An assignment it cannot read leaves every part as it is.
  - `--mailbox-url` and its flags, and `--tool-subject-dir`, name one bot's mailbox and tool subjects, so they fail the start of a host of several. A Bot with a federated tool, or that garam declared, runs in a host of one until interface 11 gives each part its own (garam-bot#1365).
- **A part per Bot.** Each part holds its own key, token, workspace, driver, message source and status, with every other flag as the host was given it:
  - its inbox is `<--inbox-dir>/<name>`, made by the part, and `garam-bot send --bot NAME ID` gives it a message;
  - each request to its connector names it in `Garam-Bot`, beside the host's credential, where the host takes its Bots from `--hosting-url`; a part of a `--bots-dir` host presents the credential alone;
  - an added Bot starts a part, and a removed one stops it, as SIGTERM stops a host of one;
  - a changed Bot, its generation or anything else it states, restarts the part with the same key, which the process makes once for each Bot name and a server has pinned (interface 7 PIN-1), and a part whose Bot is unchanged runs on;
  - a part that cannot start stays `BotInvalid` or `Failed` while the others run, and is started again only once its file changes.

  Of an assignment, a part is restarted where its Bot or its binding changed, and a change of `drain` reaches the running part, which then takes no new message and finishes the task in hand. Where the place is a PC, each part's session asks for the user's own login (interface 2's `model.userLogin`), and an adapter of a release before 0.4.0 is opened no session.

  A fault the runtime cannot catch ends the host and every part.
- **Status.**
  - `--status-file` holds the host's `state` and `heartbeat`, its `namespace`, and its `bots`: each file read, or each Bot assigned, with the `name` and `generation` of its Bot, the `state` of its part, `Starting`, `Running`, `Stopped` or the reason it could not start, its `message`, and `since`, when it entered that state. It is written every 5 seconds, replacing it by a rename. A host of an assignment that has read none yet says `awaitingAssignment`.
  - Each bot's status, in the format above, is `bots/<name>/status.json` beside it, `/run/garam-bot/bots/<name>/status.json` by default, and `garam-bot status --bot NAME` prints it.
  - A host of an assignment reports each assigned bot's `availability` by interface 9, on each change and every 20 seconds, and a Bot it cannot run with that reason. It reports each task's start and end in order, repeating one the server did not take, and a stopping host spends 5 seconds at most on those still queued. garam's mailbox cannot acknowledge a message without claiming it, so a drained part leaves its mailbox unread (garam#2185).
- **Probes.**
  - `garam-bot probe` is liveness: the host runs, with a heartbeat at most 30 seconds old.
  - `garam-bot probe --hosting` is readiness: a part also runs for every Bot file or assigned Bot, so one that cannot start keeps the host unready and is named. A host of an assignment is not ready before it has read one. A host of one runs its one part while it runs.
  - `garam-bot probe --available --bot NAME` answers one bot from its status file. A host of several refuses `--available` without `--bot`, and a host of one refuses a `--bot` other than its own. `--bot` without `--available`, or `--available` with `--hosting`, is refused.

  One unavailable bot changes neither the liveness nor the readiness probe, and only its own condition goes `False`.
- **Results** (ADR 0049, garam-bot#1359, after goal ④). For every task, the host writes `/run/garam-bot/bots/<name>/results/<task>.json`: the task's state, its outcome and reason, the text of its `message` events, and when it was taken and done. It removes a result seven days after its task is done. For a mailbox message it also sends the result to garam with the bot's token (garam#2131). `garam-bot a2a` serves a host's bots by A2A from their inboxes and these results (interface 10).

### What the image asks of the Pod

- **User.** It runs as uid and gid 65532 (`build/runtime.Dockerfile`), named by number in the image so the kubelet can verify it, with no capability. So the Pod can assert `runAsNonRoot` without a `runAsUser`, drop every capability, forbid privilege escalation and use the RuntimeDefault seccomp profile, which is what PodSecurity `restricted` asks.
- **Inbox.** A Bot with no garam identity mounts an `emptyDir` at `/run/garam-bot/inbox`, writable by the Pod's group, and runs with `--inbox-dir` on it.
- **Tool subjects.** A Bot with a federated tool at a place with a tool proxy mounts a projected volume of ServiceAccount tokens at `/var/run/secrets/garam-tools`, one per tool named by the tool, and runs with `--tool-subject-dir` on it.
- **Status directory.** `/run/garam-bot` is writable by that user in the image. A Pod with a read-only root filesystem mounts an `emptyDir` there.
- **Files.** The Bot file, the connector's trust file, garam's root and the credential files are mounted read-only, and readable by uid 65532 or the Pod's group. At a cluster the credential is the Bot's projected ServiceAccount token (garam-bot-operator ADR 0097).
- **Network.** It reaches its connector, at a cluster a Service in the release namespace, and for a bot garam declared garam's machine listener, through the proxy `HTTPS_PROXY` names where one stands between. Its clients of the connector use no proxy.
- **Image.** It is `garam-bot-runtime:<revision>` from `make build-images`, published to `garam-bot/runtime` and referenced by digest (`deployment.md` §Images and tags).

## Rationale

- ADR 0032: the file form it reads.
- ADR 0033: why a separate binary, why an exec probe over an endpoint, and the image's shape.
- ADR 0042: why the process holds the key its token is bound to, and obtains the token from its connector rather than from a file.
- ADR 0043: why it reaches its workspace through its connector, and how it drives interface 2.
- ADR 0046: why the process states its availability in the status file, and why liveness means running.
- ADR 0057: why people are admitted to the daemon by a directory of uids and an ACL rather than a group.
- ADR 0047: why one process hosts several Bots of one namespace in parts of their own, and why readiness means hosting while each bot's availability is reported.
- ADR 0049: why the host records each task's result, and why `garam-bot a2a` serves a host's bots by A2A from their inboxes and results.

## Open questions

- **A stale or expiring token as its own condition**, rather than only in the status file.
