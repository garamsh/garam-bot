# Security

Governs the security model: trust domains, secret custody, and egress. Rationale: ADR 0003, ADR 0008, ADR 0010, ADR 0033, ADR 0037, ADR 0040, ADR 0055.

The target direction replaces the execution boundary and the deployment topology described here (ADR 0031). This document describes the shipped shape until P2 of ADR 0031 lands.

## Current decisions

- Two kinds of container, two trust postures:
  - **The runtime container that runs one Bot (`garam-bot run`)** holds one secret, the bot's garam token. It reads the token from a file the Pod mounts read-only, the token's value reaches no log line, error or status file, and a read that fails names the file and never the value (ADR 0033, `runtime.md`). It starts no other process and runs nothing a model supplies.
  - **The workspace (`garam-bot workspace`)** serves the gRPC data plane (files and exec) and owns the one untrusted-code path: Exec children run as the unprivileged exec UID with a scrubbed environment, rlimits, and a fresh network namespace (ADR 0008, ADR 0010). It enforces its caller's permissions at the action site with Linux users and modes.
- Secrets never materialize in the execution domain — the workspace and the Exec children it runs — and exposure there is prevented by absence, not filtering (ADR 0003).
- **The workspace's Exec path is the only place untrusted code runs.** A command a caller supplies runs as an Exec child in the workspace and can reach only the workspace, which is recreated. Where the memory store's volume is shared into the workspace container, the distinct exec UID of the privileged shape stops reads and writes of its files, which are owner-only, and leaves their names visible (ADR 0008, `deployment.md` §Volumes and ownership).
- **Where the execution boundary sits depends on the shape, and the operator chooses it** (ADR 0008). In the privileged shape a uid separates an Exec child from the workspace process. In the unprivileged shape, which PodSecurity `restricted` admits, the child runs as the workspace's own uid: the mount keeps it from other volumes, absence and a non-dumpable workspace keep secrets from it, and a per-call network namespace isolates it, but it reads what the workspace's uid can — the workspace's config file included — and **it can signal the workspace server, stopping the data plane until the container restarts.** The shape needs two host requirements, both infra artifacts: `user.max_user_namespaces` above `0`, and a seccomp profile admitting `unshare` and `clone` with `CLONE_NEWUSER|CLONE_NEWNET` — under `restricted`, a `Localhost` profile on every node, named by the workspace container alone while the caller's container stays on `RuntimeDefault`, since `RuntimeDefault` refuses the clone. The sysctl alone leaves every `NoNetwork` Exec refused (`deployment.md` §Capabilities). In both, `NoNetwork` means a fresh, empty network namespace and nothing weaker; where one cannot be made the call is refused (ADR 0010).
- Image hygiene stays a security property: minimal images, no unneeded setuid binaries, dropped capabilities. The workspace's image carries the shell its Exec path runs.
- A shared workspace means multi-tenant execution — per-caller accounts on one workspace — and is deferred until the dedicated-workspace baseline exists.

## Current state

The workspace (`garam-bot workspace`) is the data plane and owns the untrusted-code path: Exec children run through its executor (`internal/workspace/shell`) dropped to the configured exec UID in the workspace directory, with a scrubbed environment, trust-class rlimits, a per-call timeout, and a fresh, empty network namespace (privileged unshare, or unprivileged userns+netns in the unprivileged shape, ADR 0008, ADR 0010). A drop the platform cannot perform fails closed with `agent_uid unavailable`, a resource cap it cannot apply fails closed the same way, and so does a deadline it could not enforce — signalling the account it drops to needs `CAP_KILL` (#612) — so no untrusted child runs uncapped or unbounded (ADR 0008, ADR 0010). In the unprivileged shape the workspace marks itself non-dumpable, so a same-account child cannot read its `/proc/<pid>/environ` (ADR 0003). When privileged the workspace chowns the workspace directory to the exec UID, so writes over the contract and exec'd children share one owner.

A workspace of the daemon's container provider has no network unless the place's operator turns one on. With it on, a filter in the workspace's network namespace, which the workspace holds no capability to change, admits public IPv4 destinations and refuses private, link-local and the host's own addresses (ADR 0055).

Where the operator of a PC names a login folder, each `claude-code` workspace holds the owner's own Claude login, read and write, and whatever runs in it can read and use that login. The folder is one signed into for this alone, stays on the owner's computer, and is the one credential a workspace holds that outlives an hour (interface 2's MODEL-1, ADR 0056). The owner signs it in through the daemon's local API: the daemon runs the harness's own official long-lived-token flow in a container against a staging copy of the folder, swaps it into the folder only when the run exits 0, and keeps the code the owner pastes in memory alone, so no answer carries the credentials (interface 12 LOGIN-7, ADR 0058). Authentication belongs to the place owner, the uids the daemon's configuration names as the login's and not the account the daemon runs as, and garam never receives, stores or relays a credential (comment 20173077). Once ADR 0058 is built, every Bot mounts the folder read-only, so no Bot can change the place's login, and each Bot keeps its own records in a folder of its own under the daemon's state. At a cluster the model credential is an API key in the cluster's secret store, held by the model gateway alone, and no login is kept (ADR 0044, comment 20148565).

The workspace's gRPC listener is unauthenticated in this phase, so it serves loopback binds only: an unauthenticated gRPC listener carrying Exec is a remote shell into the workspace, and a non-loopback addr fails startup. The operations (`garam-bot workspace read|write|list|exec`) and the MCP server (`garam-bot workspace mcp`) reach it only through that listener (ADR 0027, ADR 0028).

The in-house agent, its gateway and its tool client are removed (ADR 0040); the model, tool and channel credentials they held have no holder in this repository. The organization's provider key is held by interface 5's model gateway at the place (ADR 0044). At a cluster it is a Secret the installer creates, mounted into the gateway alone, which the chart runs apart from the connector (garam-bot-operator ADR 0100). Where a bot's credentials live is the declaration spec's and the connector's to state (ADR 0037, ADR 0042).

## Rejected alternatives

- **Filters or guard models as the boundary** — probabilistic and bypassable by obfuscation; boundaries are structural only.
- **In-body secret substitution (shell wrapper, FUSE, LD_PRELOAD)** — a materialized secret is a stolen secret (ADR 0003).
- **Shared workspace from the start** — multi-tenant execution security before the dedicated baseline exists.

## Open questions

- Authentication between a workspace's caller and the workspace (how the workspace knows the caller is its pod's) — the gRPC listener ships pod-local and unauthenticated until this is decided. In the unprivileged shape, a key the workspace holds for it is readable by every Exec child, which runs as the workspace's uid (ADR 0008).
- The shared-workspace account model — with the multi-tenancy work.
