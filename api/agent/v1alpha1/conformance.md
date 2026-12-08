# Agent v1alpha1 conformance

The tests of `README.md`'s requirements: what each one is, and how a new adapter runs them.

## Running the suite

- **The suite** is `conformance/`: every case in `Cases()`, each a subtest named `<requirement>/<case>`. An adapter plugs in as a `conformance.Subject` (the base URL that reaches its port, the HTTP client, the token of `TokenPath`, and a session spec whose model and tools reach what its harness needs) and runs `conformance.Run(t, subject)`. The suite reaches the adapter over HTTP alone.
- **The cases run one after another** against one adapter, which holds one session at a time, and each deletes the session it made.
- **`TestReference`** runs it against `agentfake`, served by `httptest`. `make test` runs it.
- **A real adapter** runs it in a workspace of interface 3, with the conformance session's model a gateway that answers, the token written with `WriteFile`, and the base URL reached through `Dial`. The inputs are plain requests, "Reply with the word ready.", and `conformance.HoldInput`, which the harness is asked to keep working on until it is stopped.
- **The caller suite** is `CallerCases()` in the same package, run with `conformance.RunCaller(t, caller)`: the cases of the requirements that bind the caller, VER-2 and CRED-1. A caller plugs in as a `conformance.Caller` (read the events of a session, read its state, keep the workspace's tokens), and the suite serves it a scripted adapter that says what a later release may, and a recording workspace with a clock it moves 10 minutes at a time over 3 hours. It reaches no real adapter and no workspace.
- **`TestReferenceCaller`** runs it against `conformance.ReferenceCaller`, the smallest caller that keeps the obligations. The bot's driver binds its own code to the same cases in `internal/bot`'s `TestDriver_KeepsTheCallersRequirements`, and does not copy the reference. Its binding holds the events read and the token files of one write. The driver reads no session state, so the state case holds only the binding. The schedule of the rewrites, which the binding's `Keep` copies, is held instead by `TestRenewal_…` and the `TestWorkspace_…` cases against interface 7's reference server.
- **A pending case** is skipped with its reason. It counts as named, not as passing. So is MODEL-1 for a subject that gives no recording gateway, or no way to write the model token file, and MODEL-2 for one that also gives no gateway root, no way to write the trust file, or a session with no `model.trustFile`. TOOL-1 and TOOL-2 skip on the same terms, for the MCP server stub and the tools' files.
- **Not caught by design.** `TOOL-2/…` skips where the subject gives no `ToolTrust` or `WriteToolTrust`, or a session with a tool that gives no `trustFile`, so an adapter that ignores a tool's `trustFile` and says so skips the case and does not fail it. Where it runs, it reads each tool's file at once, so it does not show that an adapter verifies one tool against its own file and not another's.

## Requirements and their tests

| Requirement | Tests |
|---|---|
| T-1 | Every case: the suite reaches the adapter at `PathPrefix` alone |
| WIRE-1 | `WIRE-1/a body member the adapter does not know is refused` |
| AUTH-1 | `AUTH-1/a request without the workspace's token is refused` |
| INFO-1 | `INFO-1/info names the harness and the release` |
| SES-1 | `SES-1/a session is idempotent by identifier and one lives at a time`, `SES-1/a spec that breaks a rule is refused`, which gives a relative model token file, and `model.userLogin` with the gateway's members |
| SES-2 | `SES-2/a session answers its spec and state` |
| SES-3 | `SES-3/delete is idempotent and frees the adapter` |
| TASK-1 | `TASK-1/a task is idempotent by identifier and one runs at a time` |
| TASK-2 | `TASK-2/a stopped task ends stopped` |
| EVT-1 | `EVT-1/events are numbered from 1 and read after a sequence number`, `EVT-1/an events read holds until an event is added` |
| EVT-2 | `EVT-2/a task's last event is its one taskDone` |
| MEM-1 | `MEM-1/the harness's answer is a message event`. Tool call events are not asserted yet: `mcpfake` answers a call, but no case asks the harness for one and reads its events |
| MODEL-1 | `MODEL-1/model requests go to the gateway with the token file's token`, where the subject gives `Gateway`, interface 5's `gatewayfake`, which records each model call with the bot its token names, and `WriteModelToken`; skipped otherwise. It runs two tasks, the file rewritten between them with a token for another bot, and asserts each task's calls carry the token written before it, so a harness that keeps the token it read first fails. `TestReference` gives both, with `agentfake.WithModel`. No case runs a session with the user's login, which needs an adapter that takes it and a login the suite cannot give; the caller's choice of place is read by review. Release 0.6.0's token file is an input of the adapter's environment, which the suite, reaching the adapter over HTTP alone, cannot set: the claude-code adapter's own tests hold it (`internal/claudeadapter`'s `TestAdapter_RunsTheHarnessWithTheUsersLoginAndNoModelCredentialOrEndpoint`, `TestAdapter_RefusesUserLoginWithoutATokenFile` and `TestAdapter_WithNoTokenFileNamedLeavesTheLoginToTheHarness`) |
| MODEL-2 | `MODEL-2/model requests verify the gateway against the trust file's roots alone, read again when it changes`, where the subject gives MODEL-1's three, `GatewayTrust` and `WriteModelTrust`, and a session with `model.trustFile`; skipped otherwise. It runs two tasks: the first with the file holding a root of no gateway, asserting no request reaches the gateway, then the second with the file rewritten to the gateway's root, asserting one does. `TestReference` serves `gatewayfake` over TLS and gives all of them |
| TOOL-1 | `TOOL-1/the harness reaches only the session's MCP servers, with their token files' tokens`, where the subject gives `Tools`, `mcpfake`'s stub, `WriteToolToken`, and a session naming a tool; skipped otherwise. It runs two tasks with every token file rewritten between them, and asserts each request the stub took reached a server of the session with that server's token, and each server was reached. `TestReference` serves two tools on `mcpfake` and gives all of them |
| TOOL-2 | `TOOL-2/tool requests verify each server against its trust file's roots alone, read again when it changes`, where the subject gives TOOL-1's, `ToolTrust` and `WriteToolTrust`, and a session whose every tool gives a `trustFile`; skipped otherwise. It runs as MODEL-2 does, over every tool's trust file at once. `TestReference` serves `mcpfake` over TLS and gives all of them |
| SVC-1 | None. The suite does not see the harness's environment, so an adapter's own tests hold that it puts `ch` on the harness's `PATH` and sets `CH_SERVER` and `CH_TOKEN_FILE` from the session |
| SVC-2 | `SVC-2/a session names only services info presents`: a session naming `codehub` is created where `info` answers it and refused with 400 `invalid` where it does not. `SES-1/a spec that breaks a rule is refused` is not extended to services: `TestCheckSession_SES1` holds the service rules of `check.go` |
| CRED-1 | `CRED-1/the caller writes no credential but short-lived tokens into a workspace`, in the caller suite, over a session naming two tools and `codehub` |
| VER-1 | `INFO-1/info names the harness and the release` reads the release |
| VER-2 | `VER-2/a caller skips an event type it does not know`, `VER-2/a caller reads a session state it does not know as unknown`, in the caller suite |
