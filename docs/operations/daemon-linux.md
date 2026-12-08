# The daemon on Linux

This file governs how a person installs, configures, runs and removes `garam-bot daemon` from the Linux packages. How the daemon behaves is [runtime.md](../architecture/runtime.md) §A host of several Bots.

The packages are built from a checkout of this repository and installed on a machine with systemd. No package and no image is published.

## What the package installs

| Path | What it is |
|---|---|
| `/usr/bin/garam-bot` | The binary |
| `/usr/lib/garam-bot/daemon-start` | The unit's start script, which gives the daemon its socket group and the uids of the group's members |
| `/usr/lib/systemd/system/garam-bot-daemon.service` | The system unit, `garam-bot-daemon.service` |
| `/etc/garam-bot/daemon.env` | The daemon's flags |
| `/etc/garam-bot/declarations/workspaceclass-standard.yaml` | The WorkspaceClass `standard`, provider `container` |
| `/etc/garam-bot/bindings/` | The daemon's bindings directory, empty |
| `/etc/garam-bot/admit.d/` | Who is admitted: one file per uid |
| `/usr/lib/sysusers.d/garam-bot.conf` | The account and groups `systemd-sysusers` makes |
| `/usr/lib/tmpfiles.d/garam-bot.conf` | The directories under `/etc` `systemd-tmpfiles` makes |
| `/usr/share/polkit-1/actions/sh.garam.bot.admit.policy` | The polkit action that lets `pkexec` run `garam-bot admit` |

It creates the system account `garam-bot`, the groups `garam-bot` and `garam-bot-users`, and a `docker` group where none exists. It adds `garam-bot` to `docker`, and admits `garam-connector`, the account of garam's host connector, where that account exists already, on the first install alone. The daemon keeps its state in `/var/lib/garam-bot-daemon` and serves interface 12 on `/run/garam-bot-daemon/api.sock`.

A member of `docker` can act as root on the machine, so the daemon can, and so can whoever takes it over. The unit's hardening does not change that.

## Build and install

Building needs Go, at the version `go.mod` names, and a container engine for the images.

```sh
make packages
sudo apt-get install ./dist/packages/*.deb   # Debian, Ubuntu
sudo dnf install ./dist/packages/*.rpm       # Fedora
sudo pacman -U ./dist/packages/*.pkg.tar.zst # Arch
```

The packages are for the building machine's architecture. Installing neither enables nor starts the service.

## Give the daemon workspaces

The daemon runs the images of the engine it reaches, so build them on that machine, from a clean checkout:

```sh
make local-images
```

It ends by printing a `DAEMON_WORKSPACE_FLAGS=` line. Put that line in `/etc/garam-bot/daemon.env` in place of the commented one. The line names both images by digest, as interface 3 requires, which an image that was never pushed has only on Docker's containerd image store (`docker info` lists `io.containerd.snapshotter.v1`); on another store `make local-images` fails and says so.

Without that line the daemon starts, and a Bot it runs has no workspace.

A workspace has no network. To give it the public internet, uncomment `DAEMON_EXTRA_FLAGS=--workspace-network` in the same file; what that reaches and what it needs of the host kernel is [runtime.md](../architecture/runtime.md) §A host of several Bots.

The internet reaches only a Bot that declares `permissions.egress`: the daemon runs a second container provider with no network, and a Bot that declares none has its workspace there, even with the flag on. A Bot that declares egress has its workspace narrowed to the hosts it names: the daemon resolves them and writes the addresses the place's rule allows into the workspace's spec, and its `EgressNarrowed` condition is `True` with the reason `HostsEnforced`, naming any host the rule drops. Where every declared host is outside the rule the daemon acquires no workspace, and the condition is `False` with the reason `NoAllowedHosts`. Changing whether a Bot declares egress, or which hosts it declares, makes its workspace again, and its data in the old one is lost until interface 3 has an operation that keeps it (garam-bot#1473); so does the first start after an upgrade of a Bot that declares none, where the flag is on.

## Log in once

This gives the Bots' `claude-code` workspaces your own Claude login. Do it after `make local-images` and before the first Bot runs. Everything stays on this computer: garam never receives, stores or relays the login, and the daemon reaches the folder only by running the harness's own login ([ADR 0058](../architecture/adr/0058-the-places-claude-login-is-signed-in-through-the-daemon-and-kept-outside-every-workspace.md)).

Use a folder made for this, not your `~/.claude`. Keep it outside `/home`. It belongs to uid `65532`, the user the workspace image runs as, and nobody else on the host reads it:

```sh
sudo install -d -m 0700 -o 65532 -g 65532 /var/lib/garam-bot-login
```

In `/etc/garam-bot/daemon.env`, beside the `DAEMON_WORKSPACE_FLAGS` line, set:

```sh
DAEMON_EXTRA_FLAGS="--workspace-network --user-login-dir=/var/lib/garam-bot-login --login-uid=1000"
```

`--login-uid` names the uids a login is served to; it is the person's own uid, which `id -u` prints, never the daemon's account and never the `garam-connector` account's, which the daemon refuses. Repeat it for each owner. systemd reads the file literally, so write the number, not a command. `--workspace-network` is needed: without it the harness cannot reach its model. Then restart the daemon where it runs already.

Sign in from the app or the CLI, which runs the harness's own long-lived-token flow in its image and writes the token it prints to the folder:

```sh
curl --unix-socket /run/garam-bot-daemon/api.sock -X POST \
  http://localhost/daemon/v1alpha1/logins/claude-code/session
```

Open the `url` it answers, sign in, and paste the code back with `POST .../logins/claude-code/session/code`. The daemon writes the token only once one small call of the harness with it succeeds, and `GET .../logins/claude-code` then answers `loggedIn`. It makes that call again at its start, when the token in the folder changes, after a task of a Bot that uses it fails, and at least every 12 hours; between calls it reads the folder alone every 15 minutes. Each call is one short request on your subscription. A call that cannot reach Anthropic leaves the state as the last call found it, and `message` says when the token was last verified.

A headless install signs in by hand instead. Run the harness's own flow in the image you built, from the checkout you ran `make local-images` in, and write the token it prints to the folder:

```sh
sudo docker run --rm -it --user 65532:65532 \
  -e HOME=/tmp -e CLAUDE_CONFIG_DIR=/tmp \
  --entrypoint claude "garam-bot-claude-code:$(git rev-parse HEAD)" setup-token
```

Open the address it prints, sign in, and copy the token it prints, whole: it begins `sk-ant-oat`, and a terminal narrower than the token wraps it. Write it to the folder as the image's user, with nothing else in the file:

```sh
sudo sh -c 'umask 077; cat > /var/lib/garam-bot-login/oauth-token; chown 65532:65532 /var/lib/garam-bot-login/oauth-token'
```

The daemon reports a token it has not verified as `unknown`, and verifies it within 15 minutes, or at once when it restarts.

An install signed in by hand before this release holds `.credentials.json` in the folder and no `oauth-token`. The daemon reports it `missing`, and its Bots wait. Sign in again as above; then remove the old file with `sudo rm /var/lib/garam-bot-login/.credentials.json`.

Know what this grants:

- Every process of every `claude-code` Bot on this computer can read the token and use your account with it, and no Bot can change it. Each Bot mounts the folder read-only, as the uid that owns the token file, and its adapter puts the token in the harness's environment as `CLAUDE_CODE_OAUTH_TOKEN`, which every command the harness runs inherits.
- A Bot that a prompt turns can therefore send the token off this computer, where its workspace has a network. If you suspect that, revoke the token in your Claude account's settings and sign in again.
- The token is in no answer of the daemon's API, no log of the daemon's, no Bot's status, and no container's configuration. Each Bot's own `CLAUDE_CONFIG_DIR` holds its records, separate from the folder.
- A Bot whose login is not signed in is reported `Available` `False` with the reason `WaitingForGateway`, so the app asks you to sign in before it takes a task.
- A workspace made before the setting holds no login. Remove its containers and volumes, named `garam-<place>-gb-...`, so that it is made again.
- Removing the flag and restarting the daemon stops the workspaces that hold the login. To end the login itself, remove the folder's `oauth-token`.

## Start

```sh
sudo systemctl enable --now garam-bot-daemon
systemctl status garam-bot-daemon
journalctl -u garam-bot-daemon
```

## Admit yourself

The package admits no person. Admit one, by name or uid:

```sh
sudo garam-bot admit "$USER"
```

The running daemon admits them, or takes it back, within about a second: no restart, and no logging out. A request already in flight, a long poll included, still finishes. A desktop app runs `pkexec garam-bot admit <uid>` instead, which asks for an administrator's password. To take it back:

```sh
sudo garam-bot admit --revoke "$USER"
```

An admitted person can do everything the daemon's API does, but sign a login in: a login is the place owner's, and the daemon serves it to the owner uids its configuration names, not to every admitted uid ([interface 12](../../api/daemon/v1alpha1/README.md) T-5).

The command writes or removes the file `/etc/garam-bot/admit.d/<uid>`, whose content is not read. The daemon takes only names that are a uid in decimal, 500 at most, and nobody unless the directory and `/etc/garam-bot` are directories, not links, owned by root or `garam-bot`, that neither group nor others may write. The command refuses uid 0, and a uid no local account has unless `--force` is given, which an account known only to a directory service needs. It lets each such uid reach the socket by a POSIX ACL entry, which `getfacl /run/garam-bot-daemon/api.sock` shows (ADR 0057).

Check the socket, as the admitted person, with:

```sh
curl --unix-socket /run/garam-bot-daemon/api.sock http://localhost/daemon/versions
```

### The group, for scripts

A member of `garam-bot-users` reaches the socket by the group. The unit's start script reads the members once, so add one, restart the daemon, and start a new login session for that account:

```sh
sudo usermod -aG garam-bot-users <name>
sudo systemctl restart garam-bot-daemon
```

A member stays admitted until the next restart after leaving the group, whatever `--revoke` removed. An account whose primary group is `garam-bot-users` is not among the members the script reads.

## Uninstall

```sh
sudo apt-get remove garam-bot-daemon   # Debian, Ubuntu; purge also removes /etc/garam-bot
sudo dnf remove garam-bot-daemon       # Fedora
sudo pacman -R garam-bot-daemon        # Arch
```

Removal stops and disables the service. A purge of the Debian package, and the removal of the rpm or the Arch package, also forget who was admitted. The accounts, the groups, the state directory, the login folder and the workspaces' containers and volumes stay. To remove the state and the accounts:

```sh
sudo rm -rf /var/lib/garam-bot-daemon
sudo userdel garam-bot
sudo groupdel garam-bot-users
sudo groupdel garam-bot   # where userdel did not already remove it
```

Leave `docker` where an engine is installed.

## Test the packages

`make test-packages` installs the .deb and .rpm in a privileged Debian and Fedora container that boot systemd, verifies the unit, starts the service, reaches the socket as a member and not as another account, admits and revokes an account whose process was already running, through `pkexec` too, checks that the daemon itself refuses a revoked member of the group, checks the polkit action, checks that installing again does not admit `garam-connector` again, and removes the package.

`make test-package-arch` installs the Arch package in an unprivileged container that runs no systemd, and checks the files, the account and groups `systemd-sysusers` makes and the unit, without starting the service. A privileged Arch container, or systemd inside one, is not run on this host. It configures no workspaces.
