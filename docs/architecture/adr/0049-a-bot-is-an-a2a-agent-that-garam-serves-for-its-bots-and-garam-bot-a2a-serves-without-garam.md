# ADR 0049: A bot is an A2A agent that garam serves for its bots and `garam-bot a2a` serves without garam

> Status: accepted
> Date: 2026-11-29

A record states one current decision and is kept current: update the body when the decision evolves; delete the record when the decision stops carrying meaning. A number is never reused or changed: a record keeps its number and file name, and a deleted record's number stays unused and is listed in the index as removed (`README.md` §Rules 3). History lives in git, not in the log.

## Context

sauce asked for an A2A endpoint through which agents outside garam reach a bot, after goal ④ (`garamsh/discussions` discussion 6, comment 19996127, item 2). Comment 19993730 sets the bar: products usable without garam, with versioned interfaces and conformance suites.

What exists, at garam-bot `b85afde15a5f5d52799c2a8a3a46804181b80be1` and garam `033c36d59e6bc63bcc52ba5598b0ec6bbbb44088`:

- **How a message reaches a bot.**
  - **A bot garam declared** takes messages from its mailbox in garam's queue, by a long poll with its own token. The next poll's cursor acknowledges each one (garam ADR-0194, garam `docs/architecture/messaging.md` §A bot's mailbox).
  - **A sender** reads a message's state, `pending`, `claimed`, `completed` or `exhausted`, and no body (garam ADR-0055). An agent of the bot's organization posts to a bot with `postMessage`, and a post across organizations needs both organizations' consent (garam ADR-0035).
  - **A bot with no garam identity** takes messages from files in its inbox, which `garam-bot send` writes (`runtime.md`, garam-bot-operator ADR 0104).
- **What a bot answers goes nowhere yet.** The harness's answers are interface 2's `message` events, and each task ends with one `taskDone` (EVT-2, MEM-1). `garam-bot run` keeps a task's end and the bot's memory, and sends no answer anywhere (`internal/bot/driver.go`).
- **Pull only.** A place opens no inbound port, and what crosses toward a place is pulled by it (`bot-system.md` §Pull only, ADR 0036). The daemon opens none (ADR 0039).
- **A host runs several Bots** of one namespace, each with its own status file at `/run/garam-bot/bots/<name>/` and its own inbox (ADR 0047).
- **A bot's availability** is interface 1's `Available` condition, and a message to an unavailable bot waits in its mailbox or inbox (ADR 0046).
- **A2A 1.0** (a2a-protocol.org `latest/specification`; `a2aproject/A2A` releases, read 2026-11-29). It is the Linux Foundation's agent-to-agent protocol, at release v1.0.1 (2026-05-28), first stable as 1.0.0 (2026-03-12).
  - **The agent card.** An agent describes itself in an agent card: `name`, `description`, `version`, `supportedInterfaces` (each a `url`, `protocolBinding` and `protocolVersion`), `capabilities`, `defaultInputModes`, `defaultOutputModes`, `skills` and `securitySchemes`. It is served at `/.well-known/agent-card.json` or found by a registry or configuration, and may be signed by JWS.
  - **The operations,** over JSON-RPC 2.0, gRPC or HTTP+JSON, are `SendMessage`, `SendStreamingMessage`, `GetTask`, `ListTasks`, `CancelTask`, `SubscribeToTask`, push-notification configuration and `GetExtendedAgentCard`.
  - **Tasks** are `SUBMITTED`, `WORKING`, `COMPLETED`, `FAILED`, `CANCELED`, `REJECTED`, `INPUT_REQUIRED` or `AUTH_REQUIRED`. A message carries `parts`: text, a file or data.
  - **Identity** travels in the transport. The server authenticates every request, the card's `securitySchemes` say how, and the `A2A-Version` header names the version.
  - **Tools.** `a2aproject/a2a-go` is its Go SDK (v2.9.0, 2026-11-17), and `a2aproject/a2a-tck` is its compatibility kit.

Options considered:

- **Where the endpoint is served.**
  - At the place, by its connector or the bot's process. That opens an inbound port at every place, against pull only, and at a PC or a naru host behind NAT it is not reachable at all.
  - At garam, for the bots it declared. A message then enters the mailbox it already has, under garam's authentication, its policy and its consent across organizations.
  - Only at garam. That leaves a bot without garam with no A2A at all, against comment 19993730.
- **How the answer gets back.**
  - The bot posts its answer as a garam message to the sender. An agent outside garam has no queue to read it from.
  - The A2A endpoint reads the harness's events. They live in the workspace, beyond the place's boundary.
  - The bot's process sends a result for each message it took. It holds the task's end and its `message` events already.
- **Whose mapping.** garam's endpoint and a standalone one each define how a bot looks in A2A. Or one versioned profile of A2A that both serve and one suite checks (`docs/convention/interfaces.md`).
- **How much of A2A.** All of it at once, streaming and push notifications included, or the request and the read first, with the rest as releases.

## Decision

1. **A bot is reached by A2A where its messages already arrive, and no place opens a port for it.**
   - **At garam.** garam serves A2A for each bot with a garam identity. An A2A message becomes a message of the bot's mailbox from the authenticated caller, under garam's send policy and its consent across organizations, as `postMessage` is.
   - **Without garam.** `garam-bot a2a` serves A2A for the bots of a host on its machine. An A2A message becomes a file of the bot's inbox, written as `garam-bot send` writes one.

2. **Interface 10, A2A, is `api/a2a/v1alpha1/`:** the profile of A2A 1.0 that a bot's server serves, so garam's server and `garam-bot a2a` are two implementations of one interface. It holds:
   - **The card.** One card per bot, at a path of the server's base named for the bot, with its `name` the bot's name and its `description` `Bot <name>`. Its one skill is the bot's work. It names `text/plain` as the input and output modes, and the card is kept apart from the bot's `instructions`, which it never carries. A server of one bot also serves its card at `/.well-known/agent-card.json`.
   - **The bindings.** JSON-RPC 2.0 and HTTP+JSON. gRPC is a release.
   - **The operations of `v1alpha1`:**
     - **`SendMessage`** takes text parts only, joined as the task's input. Any other part is refused as a content type not supported. It answers the task as `SUBMITTED` at once, under a task identifier the server gives: garam's message identifier at garam, and a task identifier of the inbox for `garam-bot a2a`.
     - **`GetTask` and `ListTasks`** answer only the caller's own tasks.
     - **`CancelTask`** is answered that the task is not cancelable.
     - **Streaming, subscription and push notifications** are answered as not supported, and the card says so in `capabilities`.
   - **The states.**
     - A message waiting in the mailbox or inbox is `SUBMITTED`.
     - A message given to the harness is `WORKING`.
     - Its `taskDone` outcome makes it `COMPLETED`, `FAILED` or `CANCELED`.
     - A message rejected or with its attempts spent is `REJECTED`.
     - `INPUT_REQUIRED` and `AUTH_REQUIRED` are not used in `v1alpha1`.
   - **The answer.** A `COMPLETED` task's artifact is the bot's answer: the text of the task's `message` events, in order. A `FAILED` one carries its reason in its status message.
   - **The context.** A caller's `contextId` is kept on the task and answered, or given by the server where absent. The bot's memory is the bot's own, and `contextId` does not partition it in `v1alpha1`.
   - **Availability.** A message to an unavailable bot is taken and waits, as ADR 0046 decides. The card does not change with availability, and a caller of garam reads the bot's `Available` condition in garam's API.
   - **Its suite** runs the profile's cases and `a2aproject/a2a-tck` against both servers. `garam-bot a2a` is the reference implementation, and `make ci` runs the suite against it.

3. **The host records each task's result, and sends it where the message came from.**
   - **Without garam.** For every task, the host writes `/run/garam-bot/bots/<name>/results/<task>.json`: its state, its outcome and reason, the text of its `message` events, and when it was taken and done. `garam-bot a2a` reads it there. The host removes a result seven days after its task is done.
   - **At garam.** For a mailbox message, the host also sends the result to garam with the bot's token, bound to the message it answers. garam keeps it with the message for as long as it keeps the message's state, and its A2A server answers from it. The call is garam's, decided in its own ADR (garam issue below).

4. **Authentication is the server's.**
   - **At garam.** The card names garam's OpenID Connect issuer, and a caller is any identity garam authenticates. garam's policy decides whether it may send to that bot.
   - **For `garam-bot a2a`.** The card names HTTP bearer. The server takes the tokens of `--token-file`, read again as it changes, one caller per line, and answers each caller its own tasks. It serves TLS with `--tls-cert-file` and `--tls-key-file`, or plain HTTP on a Unix socket or loopback behind a proxy of the user's.

5. **It is built after goal ④.** Implementation: garam-bot#1359 (interface 10, `garam-bot a2a` and the host's results), garam#2131 (garam's A2A server and a bot's results).

## Consequences

- An agent outside garam reaches a bot of garam by A2A with a garam identity, and garam's policy decides it as it decides any message.
- A bot without garam is an A2A agent with `garam-bot a2a` beside its host, with no garam account.
- The bot's answer leaves the bot for the first time. A sender of a mailbox message can read its answer, not only its state.
- `v1alpha1` is a poll: an A2A caller asks `GetTask` until a task ends. A bot that takes several minutes costs callers polls until streaming is added.
- garam keeps an answer after it drops the message's body, so a result is data of the bot's organization that garam stores, under its retention.
- garam-bot takes an A2A dependency of its own, the TCK in its suite, and follows A2A's releases.

## Signs the decision was wrong

- Callers need streaming or push notifications for every task, so the poll was too little for the first version.
- Callers need a bot to ask back for input (`INPUT_REQUIRED`), so a task is more than one message and one answer, and interface 2 needs a turn that waits for a sender.
- A2A callers expect a `contextId` to carry a conversation, and a bot's one memory answers them across each other's contexts.
- Users of `garam-bot a2a` put it on a public address with bearer tokens and need OAuth, so the standalone server needs an issuer.
- A bot's answer is too large to keep as text, or holds files, so a result needs artifacts stored apart.
