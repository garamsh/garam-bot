# ADR 0057: People are admitted to the daemon by a directory of uids it reads live, and reach its socket by ACL

> Status: accepted
> Date: 2026-12-06

## Context

A person reached the packaged daemon's socket by joining `garam-bot-users`. A session holds the groups it started with, so the person had to log out and in, and the daemon read the members once, at start, so it had to restart. On a first install, an app opened from the old session was refused with "permission denied" (https://github.com/garamsh/garam/issues/2235).

The socket is the authorization of interface 12 (ADR 0053): its mode lets an account connect, and the daemon checks the peer's uid.

## Decision

1. **The daemon reads who is admitted from a directory, `--admit-dir`, `/etc/garam-bot/admit.d` as packaged.** It holds one file per uid, named by the uid in decimal, whose content is not read. The daemon reads it again every second.
2. **The daemon lets each such uid reach the socket by a POSIX ACL entry:** search on the socket's directory, read and write on the socket. An ACL is checked at each `connect`, so a session that is already running reaches the socket at once. Removing the file takes the entry and the admission back within about a second, at the daemon's next read. A request already in flight, a long poll included, still finishes; the connection's next request is refused.
3. **`garam-bot admit <uid|user>`, with `--revoke`, writes and removes the file, and a polkit action lets a desktop app run it through `pkexec` after an administrator authenticates.** The command takes no directory, since it runs as root. It refuses uid 0, and a uid no account has unless `--force` is given. The action is bound to the program and its first argument, `admit`.
4. **`garam-bot-users` and `--admit-uid` stay for scripts.** Their members are admitted as before, read at start.

## Consequences

- Admitting a person needs no restart and no new login.
- Admission needs an administrator. An admitted person controls the daemon, which runs containers on an engine whose users can act as root.
- The daemon admits nobody from the directory unless it and its parent are directories, not links, owned by root or the daemon's account, that neither group nor others may write.
- At most 500 uids are admitted from the directory, so that their ACL entries stay below what an extended attribute holds. The daemon logs the ones past it.
- The socket's directory has to be on a filesystem with POSIX ACLs. Where an ACL cannot be written, nobody is admitted from the directory.
- A uid's file outlives its account, so a later account given the same uid is admitted. A purge of the Debian package, and the removal of the rpm, remove the directory.
- Admission from a directory is Linux's alone.

Rejected:

- **A group read live.** The daemon would admit at once, and the socket would still refuse a session that does not hold the group.
- **A socket any account may connect to, guarded by the peer check alone.** Every local account could then reach the daemon's HTTP server.
- **inotify.** A one-second read of a small directory is the daemon's way of watching its other directories.

## Signs the decision was wrong

- People ask for admission that an administrator did not give, as on a machine whose user is no administrator.
- A distribution the packages target mounts `/run` without POSIX ACLs.
- Revoking has to end a connection that is open.
