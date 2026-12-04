# github.com/garamsh/garam-bot/api

garam-bot's public interfaces: the boundaries that implementations outside this repository take, each a versioned specification with a conformance suite (ADR 0031, ADR 0032).

This directory is a Go module of its own, so a consumer imports an interface without importing garam-bot. Each interface has its own directory and each version its own directory inside it, holding the normative specification (`README.md`), the conformance test list (`conformance.md`), and the schemas, Go types and conformance harness the specification names.

| Interface | Directory | Versions |
|---|---|---|
| 1. Declaration spec: Bot, Workspace, WorkspaceClass, BotPool | `declaration/` | `v1alpha1` |
| 2. Agent: the protocol between a bot's process and the adapter running its harness in the workspace | `agent/` | `v1alpha1` |
| 3. Workspace provider: the driver a program at an execution place makes and reaches workspaces through | `workspace/` | `v1alpha1` |
| 4. Control connection protocol: between garam's connection service and the connector a user's cluster runs | `cluster-connection/` | `v1alpha1` |
| 5. Model gateway: how a workspace's harness calls a model through its place's gateway, and how the place's issuer obtains the model token | `model-gateway/` | `v1alpha1` |
| 6. Bot token: how a bot's process obtains its garam token from its place's connector | `bot-token/` | `v1alpha1` |
| 7. Workspace access: how a bot's process acquires its workspace, writes its token files and dials its adapter through its place's connector | `workspace-access/` | `v1alpha1` |
| 8. Tool proxy: how a workspace's harness calls a bot's MCP servers through its place's tool proxy with a short-lived token for each tool, and how the place's issuer obtains those tokens | `tool-proxy/` | `v1alpha1` |
| 9. Hosting: how a host of Bots takes the Bots its place assigns it and reports each one's availability and tasks | `hosting/` | `v1alpha1` |
| 12. Daemon local API: how a program on the same computer reads and drives `garam-bot daemon`'s place, over a Unix socket (ADR 0053) | `daemon/` | `v1alpha1` |

