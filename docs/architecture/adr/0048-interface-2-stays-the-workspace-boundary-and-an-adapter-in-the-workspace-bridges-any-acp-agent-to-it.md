# ADR 0048: Interface 2 stays the workspace boundary, and an adapter in the workspace bridges any ACP agent to it

> Status: accepted
> Date: 2026-11-29

A record states one current decision and is kept current: update the body when the decision evolves; delete the record when the decision stops carrying meaning. A number is never reused or changed: a record keeps its number and file name, and a deleted record's number stays unused and is listed in the index as removed (`README.md` §Rules 3). History lives in git, not in the log.

## Context

sauce asked whether interface 2, the agent, should align with the Agent Client Protocol (ACP), either by being compatible with it or by a bridge (`garamsh/discussions` discussion 6, comment 19996127, item 2). Comment 19993730 sets the bar: products usable without garam, with versioned interfaces and conformance suites.

What exists, at garam-bot `b85afde15a5f5d52799c2a8a3a46804181b80be1`:

- **Interface 2** (`api/agent/v1alpha1/README.md`, ADR 0035) is an HTTP protocol that an adapter in the workspace serves on port 7700. The bot's process reaches it across the workspace's isolation boundary, a microVM's among them, through interface 7's dial (ADR 0043).
  - **The adapter's token.** A request is taken only with the workspace's own token, read from a file at each request (AUTH-1).
  - **Model and tools.** The harness reaches the model only at `model.baseUrl`, with a token file read again for each request (MODEL-1). It reaches only the session's MCP servers, each with its own token file (TOOL-1).
  - **No secret in the workspace.** No credential enters it but tokens of at most an hour that the caller rewrites (CRED-1).
  - **Sessions and tasks.** A session runs one harness, a task is one message, and the events, `message`, `toolCall`, `toolResult` and `taskDone`, are long-polled (EVT-1, EVT-2, MEM-1).
- **The claude-code adapter** runs one `claude -p` per task with `--permission-mode bypassPermissions`. It points Claude Code at loopback proxies that add the tokens, since Claude Code reads neither a token file nor a header per request (ADR 0035 decision 6, `internal/claudeadapter/adapter.go`). The codex adapter is to build, after a check of Codex's terms (garam-bot#1235, `bot-system.md` 5.10).
- **ACP v1** (agentclientprotocol.com, `protocol/v1/overview`, `initialization`, `session-setup`, `prompt-turn`, `tool-calls`, `authentication`, `file-system`, read 2026-11-29). It is JSON-RPC 2.0 between a client, an editor, and an agent, a harness.
  - **Transport.** Its one defined transport is stdio, with the client starting the agent as a subprocess. A Streamable HTTP transport is still an RFD (`protocol/v2/transports`).
  - **The calls.** `initialize` agrees `protocolVersion`, an integer, now `1`, and the capabilities of both sides. `session/new` takes `cwd` and `mcpServers`, whose HTTP entries carry `headers` as fixed values. `session/prompt` takes content blocks and answers a `stopReason`: `end_turn`, `max_tokens`, `max_turn_requests`, `refusal` or `cancelled`. `session/cancel` stops a turn.
  - **What the agent sends back.** `session/update` notifications carry `agent_message_chunk`, `tool_call` and `tool_call_update`, among others. `session/request_permission` asks the client to allow a tool call.
  - **What the client may serve.** The agent may call the client's `fs/*` and `terminal/*` where the client advertises them, and `authenticate` takes one of the agent's `authMethods`.
  - **Who keeps it, and what changes.** Zed and JetBrains govern it. A v2 is in preview: it renames `authenticate`, answers `session/prompt` once a prompt is accepted, and adds `session/close` among others (`protocol/v2/overview`).
- **ACP agents exist for the harnesses interface 2 targets.** `agentclientprotocol/codex-acp` serves Codex (v2.12.1, 2026-11-26), and `zed-industries/claude-agent-acp` serves the Claude Agent SDK (v0.113.0, 2026-11-26). Gemini CLI speaks ACP itself (agentclientprotocol.com `get-started/agents`). `coder/acp-go-sdk` is a Go SDK (v0.20.0).

Options considered:

- **Interface 2 becomes ACP.** That puts a JSON-RPC session across the isolation boundary, carried by interface 7's dial in place of HTTP. It loses three things:
  - AUTH-1's workspace token, since ACP has no request credential beyond `authenticate`'s logins;
  - MODEL-1's model endpoint, since ACP has no member for one and each agent takes it from its own configuration;
  - TOOL-1's per-request token files, since an MCP entry's `headers` are fixed for the session, so a credential would sit in the session for its life.

  It also makes the bot's process the editor that ACP expects, answering `fs/*`, `terminal/*` and permission requests across the boundary. And it binds the boundary to a protocol whose remote transport is not specified and whose next version is in preview.
- **Interface 2 is compatible with ACP:** its calls and events renamed or shaped to ACP's. That gives an ACP client nothing, since an editor still cannot reach a workspace, and it breaks the release rules of `v1alpha1` for no caller.
- **A bridge inside the workspace.** An adapter of interface 2 drives an ACP agent over stdio, as an editor does, and keeps interface 2's rules toward the bot's process. One adapter then serves every ACP agent.
- **A bridge outward:** a bot served as an ACP agent to editors. Nothing asks an editor to attach to a bot, and messages already reach it through its mailbox and its inbox.

## Decision

1. **Interface 2 stays the protocol across the workspace boundary, and is neither ACP nor shaped to it.** AUTH-1, MODEL-1, TOOL-1 and CRED-1 are the boundary's rules, and ACP carries none of them.

2. **The ACP bridge is an adapter of interface 2 that drives one ACP agent as its harness.** It lives in `internal/acpadapter/`, beside the claude-code adapter, and runs in the workspace image of its harness.
   - **Driving the agent.** It starts the ACP agent as a subprocess and speaks ACP v1 to it over stdio, with `protocolVersion` 1. An agent that answers another version is not run. "Not run", here and below, means the session's `PUT` is answered 500 `internal`, with the reason in its message, and the agent is stopped.
   - **The harness.** `info` answers the harness the agent's `agentInfo` names, which a Bot's `spec.agent.harness` names in turn, and the bridge's own `SpecRelease`.
   - **One profile per harness.** Each harness has a profile that names its agent's command and how that agent is pointed at the loopback model proxy, such as an environment variable for a base URL and one for a placeholder key.

3. **The bridge maps one protocol onto the other.**

   | Interface 2 | ACP |
   |---|---|
   | `PUT` a session | `initialize`, then `session/new` with `cwd` from `workingDir` and the tools as `mcpServers`. `instructions` go as `systemPrompt` where the agent's `sessionCapabilities.systemPrompt` allows it, and otherwise as the first content block of each prompt |
   | a task | one `session/prompt`, its inputs as text content blocks |
   | a stop (TASK-2) | `session/cancel` |
   | `message` events | `agent_message_chunk` updates, joined into one `message` event per run of chunks |
   | `toolCall` and `toolResult` events | `tool_call`, and the `tool_call_update` that ends it as `completed` or `failed` |
   | `taskDone` | the prompt's `stopReason`: `end_turn` is `completed`, `cancelled` is `stopped`, and `refusal`, `max_tokens` and `max_turn_requests` are `failed` with that reason. An agent that exits is `failed`, and the next task starts it again |
   | `DELETE` a session | the agent is stopped |

   Other updates are not events in `v1alpha1`. A plan or a thought is an event type that a release of interface 2 may add (VER-2).

4. **No credential enters the ACP session.**
   - **Tools.** Each tool is given as an HTTP entry of `mcpServers` whose URL is a loopback proxy of ADR 0035 decision 6, with no `headers`. So TOOL-1's token file is read for each request, and the session holds no token. An agent that lacks `mcpCapabilities.http` is not run.
   - **The model.** The agent reaches the model through the loopback model proxy its profile names. The bridge calls `authenticate` with no login method, and an agent that refuses a prompt without a login is not run (MODEL-1).
   - **The client's side.** The bridge advertises neither `fs` nor `terminal`, so the agent uses its own tools inside the workspace. It answers `session/request_permission` with the `allow_once` option, as the claude-code adapter runs with `bypassPermissions`: the workspace is the sandbox, and a bot's tool permissions are enforced at the tool proxy (ADR 0045). A request that offers no `allow_once` is answered with `reject_once`.

5. **The codex adapter is the bridge with codex-acp's profile** (garam-bot#1235, 5.10). Its terms check stays a condition of shipping it. The bridge passes interface 2's suite against its image with a stand-in ACP agent, as `make test-claude-code` does for Claude Code, outside `make ci`. In `make test`, it passes the suite against an ACP agent stand-in written in Go.

6. **The claude-code adapter stays as built.** It drives the `claude` CLI, whose terms were checked for this use (garam-bot#1210). Bridging `claude-agent-acp` instead runs the Claude Agent SDK, which needs a check of its own before a profile names it.

7. **ACP v2 is taken by a release of the bridge, not of interface 2.** The bridge offers ACP v2 once it is no longer a preview, and still drives v1 agents while they exist. Interface 2 does not change for it.

## Consequences

- Any harness with an ACP agent runs behind interface 2 with a profile, not with an adapter of its own.
- Interface 2's second production implementation, which `v1` needs, is the bridge running Codex.
- The bridge carries what ACP adds beyond a turn, such as plans, modes, compaction and subagents, only when interface 2 adds an event for it.
- An agent's ACP conformance is the agent's. The bridge relies on the subset it drives, so an agent outside that subset fails at its session, with its reason.
- Editors do not attach to a bot. A bot is reached by its mailbox, its inbox and, after goal ④, by A2A (ADR 0049).

## Signs the decision was wrong

- An ACP agent cannot be pointed at a model base URL by its profile, so the bridge cannot meet MODEL-1 without a credential in the workspace.
- ACP agents need `fs/*` or `terminal/*` from the client to work, so the bridge has to serve the workspace's files through ACP.
- `session/request_permission` is how a harness asks a person, and bots need a person to approve inside a task. Approvals then belong in interface 2 (its open question §Approvals).
- ACP's remote transport is specified and adopted by harnesses, and a second protocol inside the workspace costs more than carrying ACP across the boundary with interface 2's rules added.
- The bridge's mapping drifts per agent until each profile carries its own code, so an adapter per harness was the cheaper form.
