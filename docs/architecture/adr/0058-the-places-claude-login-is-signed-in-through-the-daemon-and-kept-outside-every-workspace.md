# ADR 0058: The place's Claude login is signed in through the daemon and read-only in its Bots

> Status: accepted; decisions 3 and 4 replace ADR 0056's read-write mount
> Date: 2026-12-06

## Context

At a PC, a `claude-code` Bot uses the place owner's own Claude login (interface 2's MODEL-1), from the folder `--user-login-dir` names, which ADR 0056 mounts read and write into every `claude-code` workspace. Every Bot can therefore read the credentials, change them for the others, and read and change the others' Claude state. Today the owner signs the folder in by hand: a `docker run` of the harness image with the folder mounted, running the harness's login ([daemon-linux.md](../../operations/daemon-linux.md)).

sauce decided on 2026-12-06 (`garamsh/discussions` discussion 6, comment 20173077) that authentication belongs to the place owner and that garam never receives, stores or relays a credential. On a PC the owner signs in once with the official program's own long-lived-token flow — `claude setup-token` for Claude — and that owner's Bots share the login, mounted read-only so they cannot change it. At a cluster the model credential is an API key in that cluster's secret store, held by the model gateway alone, and no subscription login is accepted there (comment 20148565). No structure may let one person's subscription serve another person's request.

sauce also decided how a Bot on a subscription takes another's request (comment 20173359): a request from another person, or another account's Bot, waits for the owner's approval, one by one, and no automatic or bulk rule delivers it; a Bot on an API key takes requests directly; and every Bot's auth kind is known and reported (garam#2241).

Theo decided that the sign-in moves into the app: interface 12 gains a login session, the daemon runs the harness's login against the folder, answers the address to open, takes the code the person pastes and reports whether the place is signed in (garam#2235 decision 5). sauce's bot structure keeps each Bot's records outside its work environment (garam-bot#1450 item 4), and sauce's intent is that the login be read-only in every Bot, so no Bot can change the place's login.

The long-lived token the official flow prints has no refresh token. A read-only mount therefore works where a read-write folder was needed for a login that refreshed itself, and no run has to rewrite it after the sign-in.

## Decision

1. **The store.** The place's login store is the folder `--user-login-dir` names, `/var/lib/garam-bot-login` in the package. It is a folder of the host, outside every workspace's volume, and holds the place's login as one file, `oauth-token`: the long-lived token the official flow prints, mode 0600, owned by the harness image's uid `65532`. It is mounted read-only into every Bot, at its own path, and never as the harness's `CLAUDE_CONFIG_DIR`.
2. **Sign-in through interface 12.** An admitted peer signs the store in through a login session (interface 12 LOGIN-1 to LOGIN-9, release 0.4.0). The daemon runs the harness's own official long-lived-token flow, `claude setup-token` for the `claude-code` harness, in a container of the harness's image (`--workspace-image claude-code=…`), with a terminal: the flow is an interactive prompt, and the daemon gives it one. It takes the first `https` address the harness prints, and writes the code the person pastes to its standard input. The person signs in on Anthropic's own page, and the harness prints the long-lived token. The daemon keeps the token in memory, checks it by running the harness's own check, `claude auth status`, with `CLAUDE_CODE_OAUTH_TOKEN` set to it and a writable configuration directory, and writes it to the store under a temporary name it renames into place, so a session that fails leaves the store as it was. No log, no `message` and no watch carries the token or any other part of the harness's output but the address (LOGIN-7, DMN-6). A session ends with the run and the check: `succeeded` when the harness exits 0 and the check finds it signed in. The daemon reports the login's state from the same check, run at its start, after each session and at least every 15 minutes. The token has no refresh token, so the daemon never refreshes it; the owner signs in again when it expires.
3. **Only the daemon writes the store.** The daemon writes the token, and every Bot mounts the store read-only, so no Bot can change the place's login. ADR 0056's read-write mount is replaced by the read-only one.
4. **A Bot consumes the token through `CLAUDE_CODE_OAUTH_TOKEN`.** The store holds no configuration the harness writes, so each Bot has its own `CLAUDE_CONFIG_DIR`, a writable folder of its own on its data volume, holding its settings, sessions and transcripts; the store is mounted beside it, read-only. The Bot's adapter reads the store's token file when it starts the harness and sets `CLAUDE_CODE_OAUTH_TOKEN` in the harness process's environment alone, so the token is in no Bot's files, logs, status or events, and no Bot can change the place's login. Each Bot's records are its own; no Bot reads another's.
5. **Authentication is the place owner's.** garam never receives, stores or relays a credential. The daemon handles the login only inside the place: it runs the harness's own login against the store, and no answer of interface 12 carries a credential (LOGIN-7). The daemon serves the login routes and the login data in the watch only to the uids its configuration names as the place owner's — the person's admitted uid, not the account the daemon runs as — and answers 403 `login_forbidden` to any other admitted peer, a controller's connector included (interface 12 T-5). At a cluster the model credential is an API key in the cluster's own secret store, held by the model gateway alone (ADR 0044), and the place keeps no login.
6. **No structure lets one person's subscription serve another's request.** A request from another person, or another account's Bot, to a Bot on its owner's subscription waits for the owner's approval, one by one; there is no automatic or bulk approval. A Bot on an API key takes requests directly. The place reports each Bot's auth kind with its availability, from the credential the Bot actually uses, so the side that holds the request can tell them apart; where it cannot tell, it reports `subscription`, so that a request needing the owner's approval is never delivered directly (interface 12 OBJ-9, garam#2241).
7. **One login run at a time.** The daemon runs one login run at a time against a store — a session or a check — under a lock it holds for the length of the run. A second session is refused 409 `login_in_progress` (LOGIN-4). A store is one daemon's alone.
8. **The login runs' network.** A login run has the filtered public network of ADR 0055, whether or not `--workspace-network` gives it to workspaces: the harness signs in with its provider. It runs nothing but the harness's own login commands.
9. **The code.** The daemon keeps a session's code in memory alone and hands it to the harness's standard input once (LOGIN-6, LOGIN-7). No answer of interface 12 carries any part of the credentials.

Rejected:

- **The place's model gateway holding a subscription login.** The gateway would store the owner's Claude.ai session token and attach it to requests, which the terms forbid and which comment 20173077 keeps out of garam's hands.
- **The daemon refreshing the store and writing an access token into each Bot's folder.** A long-lived token has no refresh token, so the refresh and the copy are unnecessary; and a Bot holding a copied session token is not the owner's own sign-in, which comment 20173077 asks for.
- **A Bot with the store read-write** (ADR 0056's mount). A Bot could change the place's login for the others and read their Claude state.
- **The daemon writing the CLI's private `.credentials.json`.** It relies on an internal file format the harness can change in any release, and on the CLI accepting a hand-built file with only `accessToken`. The printed token and the documented `CLAUDE_CODE_OAUTH_TOKEN` are the harness's interface; the daemon uses those.
- **The store mounted as the harness's `CLAUDE_CONFIG_DIR`.** The harness writes its own state under that directory, so a read-only store breaks it, and every Bot would share the owner's records. The store is mounted at its own path, and each Bot has a writable configuration directory of its own.
- **Each Bot refreshing its own copy.** A refresh invalidates the token the others hold (ADR 0056's sign).
- **The person running the login on their own computer and pasting the credentials.** The credentials would pass through the app and the API, which LOGIN-7 keeps them out of.
- **The daemon's own account running the login on the host.** It would put a harness outside a container, which garam#2207 refused.
- **One person's subscription serving another's request.** The terms forbid it; a subscription Bot's requests from others wait for the owner's approval (comment 20173359).
- **A controller's connector signing the place in.** The login is the owner's, so the daemon serves it to the owner's account alone (T-5).

## Consequences

- The app signs the place in with no command typed. The hand-run login stays for a headless install.
- The daemon needs the harness's image to sign in, and a login run is one more container the engine runs.
- How the harness asks for its code and prints its address and its token is the harness's, so a change of `claude setup-token`'s output can stop sign-in, and the daemon's tests pin it with a stand-in.
- The token has no refresh token, so it is the owner's sign-in alone that keeps a subscription Bot working; when it expires, the owner signs in again.
- ADR 0056's read-write mount is replaced by the read-only one, and the harness writes its own records to its Bot's writable configuration directory instead of the store.
- A Bot's records live on its own data volume, so they outlive a restart of the harness but not the Bot's workspace; a Bot made before the change starts with an empty folder of its own.
- A hand-run login against the store is not under the daemon's lock, and it must write the token the way the daemon does for a Bot to consume it.
- garam's connector is refused a login, so garam can neither sign the place in nor read its state; the PC app does. A place that wants its login state in garam has none to report.
- A process running as one of the owner uids can sign the place into an account of its choosing; no other admitted peer reaches the login.
- The package runs the daemon as the system account `garam-bot`, which is no person's client, so the owner is a person's uid, admitted by the daemon's admission directory (ADR 0057). Where the daemon runs as the owner's own user service instead, its own uid is one of the owner uids, and a connector running as that same uid would reach the login with it.

## Signs the decision was wrong

- The harness's official flow cannot take its code on standard input, or prints its address only to a terminal.
- The harness writes its login outside the store, or a read-only mount stops the harness working.
- People need different Claude accounts for different Bots of one place.
- A subscription Bot has to take another person's request without its owner's approval.
