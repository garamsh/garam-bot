# ADR 0056: A PC workspace gets the user's Claude login from a folder of its own, mounted read and write

> Status: accepted; the sign-in, and the mount once ADR 0058's read-only login is built, amended by ADR 0058
> Date: 2026-12-06

## Context

At a PC, interface 2's `model.userLogin` has the harness use the user's own login as the user set it up, and neither the caller nor the adapter supplies or reads it (MODEL-1). A workspace of the daemon's container provider starts with nothing of the user's. sauce decided that the login comes from a Claude configuration folder signed into once for this purpose, never the user's everyday `~/.claude`, mounted into the workspace, with no mode that runs a harness outside a container (garam#2207).

## Decision

`--user-login-dir` names a folder of the engine's host. Each workspace made from the `claude-code` image while it is set:

- mounts the folder at `/claude-login`, **read and write**, and has `CLAUDE_CONFIG_DIR` name it. A login that refreshes rewrites its credentials file, so a read-only folder would stop working when the first token expired. ADR 0058 replaces this mount with a read-only one: the official long-lived token it signs in with has no refresh token, so nothing has to be written back.
- has `HOME` at `/workspace/.home`, on its data volume, so what the harness writes under its home outlives the container.

The folder is given to the user the workspace image runs as, `65532`, and signed in once: through interface 12's login session, which the daemon runs against it (ADR 0058), or by hand ([daemon-linux.md](../../operations/daemon-linux.md)). The engine does the mount, so the daemon's account reaches the folder only through the login runs of ADR 0058, and the engine refuses a folder that does not exist. The daemon takes the flag at a PC alone.

A workspace made while the flag was unset, or before it, holds no login. One whose folder the flag no longer names is stopped when the daemon starts and is refused with `ErrConflict`, because an engine takes no mount from a container.

Rejected:

- **The user's `~/.claude`.** It holds the user's own settings, history and other credentials, and the daemon's unit hides `/home` from the daemon.
- **A read-only folder, or a copy of the credentials per workspace, while workspaces refresh.** A refresh could not be written back, and copies would drift apart once one of them refreshed. ADR 0058 mounts the login read-only once the daemon signs it in with the official long-lived token, which does not refresh.
- **The provider writing the credentials with `WriteFile`.** Neither the caller nor the adapter reads or supplies the login (MODEL-1).
- **A named volume signed into through a container.** The user could not see or remove it by a path, and it would be one engine's.

## Consequences

- Every `claude-code` Bot of the place shares one login, and its harness and tools can read it and send it wherever the workspace's network reaches. While the mount is read and write, a Bot can also change the folder's settings for the others; ADR 0058's read-only mount ends that. The user trusts each such Bot with the account.
- The harness keeps its session files and settings in the folder, which interface 2's `DELETE` does not remove, and workspaces refresh the same credentials with no lock of garam-bot's own. The daemon's login runs hold a lock of their own, which does not reach a workspace (ADR 0058). Once each Bot keeps its own records, its settings and sessions are its own.
- This mount lasts until ADR 0058's read-only login is built (garam-bot#1450 item 4). From then on every Bot mounts the folder read-only, and each Bot keeps its own records in a configuration folder of its own under the daemon's state.
- The harness reaches its model only where the workspace has the network (ADR 0055).
- The login stays on the user's computer: garam-bot copies it into no image, volume or message, and the harness alone sends it, to its provider.
- The workspace's user is the image's, so another image user needs the folder given to it again.
- A host with user-namespace remapping, rootless Podman or an enforcing SELinux has not been tried.

## Signs the decision was wrong

- Concurrent workspaces invalidate each other's refreshed token.
- A harness needs something outside its configuration folder to stay signed in.
- Users need Bots that use the login and Bots that must not see it on one place.
