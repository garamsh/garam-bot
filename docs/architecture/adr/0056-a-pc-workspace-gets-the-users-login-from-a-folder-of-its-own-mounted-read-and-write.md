# ADR 0056: A PC workspace gets the user's Claude login from a folder of its own, mounted read and write

> Status: accepted
> Date: 2026-12-06

## Context

At a PC, interface 2's `model.userLogin` has the harness use the user's own login as the user set it up, and neither the caller nor the adapter supplies or reads it (MODEL-1). A workspace of the daemon's container provider starts with nothing of the user's. sauce decided that the login comes from a Claude configuration folder signed into once for this purpose, never the user's everyday `~/.claude`, mounted into the workspace, with no mode that runs a harness outside a container (garam#2207).

## Decision

`--user-login-dir` names a folder of the engine's host. Each workspace made from the `claude-code` image while it is set:

- mounts the folder at `/claude-login`, **read and write**, and has `CLAUDE_CONFIG_DIR` name it. Claude Code rewrites its credentials file when it refreshes its token, so a read-only folder would stop working when the first token expired.
- has `HOME` at `/workspace/.home`, on its data volume, so what the harness writes under its home outlives the container.

The user signs in to the folder once, and gives it to the user the workspace image runs as, `65532` ([daemon-linux.md](../../operations/daemon-linux.md)). The engine does the mount, so the daemon's account reads neither the folder nor its path, and the engine refuses a folder that does not exist. The daemon takes the flag at a PC alone.

A workspace made while the flag was unset, or before it, holds no login. One whose folder the flag no longer names is stopped when the daemon starts and is refused with `ErrConflict`, because an engine takes no mount from a container.

Rejected:

- **The user's `~/.claude`.** It holds the user's own settings, history and other credentials, and the daemon's unit hides `/home` from the daemon.
- **A read-only folder, or a copy of the credentials per workspace.** A refresh could not be written back, and copies would drift apart once one of them refreshed.
- **The provider writing the credentials with `WriteFile`.** Neither the caller nor the adapter reads or supplies the login (MODEL-1).
- **A named volume signed into through a container.** The user could not see or remove it by a path, and it would be one engine's.

## Consequences

- Every `claude-code` Bot of the place shares one login, and its harness and tools can read it, send it wherever the workspace's network reaches, and change the folder's settings for the others. The user trusts each such Bot with the account.
- The harness keeps its session files and settings in the folder, which interface 2's `DELETE` does not remove, and workspaces refresh the same credentials with no lock of garam-bot's own.
- The harness reaches its model only where the workspace has the network (ADR 0055).
- The login stays on the user's computer: garam-bot copies it into no image, volume or message, and the harness alone sends it, to its provider.
- The workspace's user is the image's, so another image user needs the folder given to it again.
- A host with user-namespace remapping, rootless Podman or an enforcing SELinux has not been tried.

## Signs the decision was wrong

- Concurrent workspaces invalidate each other's refreshed token.
- A harness needs something outside its configuration folder to stay signed in.
- Users need Bots that use the login and Bots that must not see it on one place.
