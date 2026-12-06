# ADR 0058: The place's Claude login is signed in through the daemon and kept outside every workspace

> Status: accepted for the sign-in and the store (decisions 1 to 3, 7 to 9); proposed for how a Bot uses the login (decisions 4 to 6), pending the terms finding below
> Date: 2026-12-06

## Context

At a PC, a `claude-code` Bot uses the user's own Claude login (interface 2's MODEL-1), from the folder `--user-login-dir` names, which ADR 0056 mounts read and write into every `claude-code` workspace. Every Bot can therefore read the credentials, refresh them for the others, and read and change the others' Claude state. Today the user signs the folder in by hand: a `docker run` of the harness image with the folder mounted, running `claude auth login` ([daemon-linux.md](../../operations/daemon-linux.md)).

Theo decided that the sign-in moves into the app: interface 12 gains a login session, the daemon runs the harness's login against the folder, answers the address to open, takes the code the person pastes and reports whether the place is signed in (garam#2235 decision 5). sauce's bot structure keeps each Bot's records outside its work environment and the user's login out of every Bot's reach (garam-bot#1450 item 4), and sauce's intent is that no credential that outlives a session is inside a workspace at all, not even read-only. Claude Code itself stays inside the workspace, since its built-in tools cannot be routed out.

### The terms

Read on 2026-12-06, as published that day:

- Claude Code Docs, "Legal and compliance" (<https://code.claude.com/docs/en/legal-and-compliance>), §Authentication and credential use: OAuth authentication "is designed to support ordinary use of Claude Code and other native Anthropic applications"; "Anthropic does not permit third-party developers to offer Claude.ai login into their own applications, or to route requests through Free, Pro, Max, or Ultra plan credentials on behalf of their users"; "developers may not collect, store, or intermediate Claude.ai credentials or session tokens — sign-in to a Claude account must complete through Anthropic's own flow". The same section does not restrict configuring an API key "for use by the customer's own authorized users", billed to the key owner, nor "an end user from signing in to the unmodified Claude Code binary with their own Claude subscription".
- Claude Code Docs, "LLM gateway" (<https://code.claude.com/docs/en/llm-gateway>), §Subscriptions and gateways: with `ANTHROPIC_BASE_URL` alone, "a saved claude.ai login remains the active credential", and a gateway passing that traffic on "must forward `Authorization` and the OAuth capability in `anthropic-beta`". The login a gateway forwards is the one Claude Code itself holds and sends.
- Anthropic's Consumer Terms (<https://www.anthropic.com/legal/consumer-terms>, effective 2025-10-08), §3 forbids reaching the services by automated or non-human means, such as a bot or a script, except through an API key or where Anthropic expressly permits it (read in its Korean version, which the page served; paraphrased). This binds every Bot that uses a subscription, whichever option below is taken, ADR 0056's included.

Finding: a gateway that holds the user's subscription login and attaches it to requests Claude Code did not authenticate is, as these pages read, garam-bot storing and intermediating Claude.ai credentials, which is not allowed. Writing a subscription's access token into each Bot's folder is closer to the allowed side, because the unmodified binary signs in and refreshes, but garam-bot still copies a session token, so it is unclear. The sign-in of decision 2 relays the code the person pastes from Anthropic's page to the unmodified binary's own login; whether relaying it is "collecting" a credential is also unclear. A Bot's use of a subscription at all meets the Consumer Terms' rule on automated access. None of this is a legal conclusion; garam-bot#1210 recorded the API-key side the same way.

### The options

- **A. The login in the daemon, Bots through the place's model gateway.** The workspace gets `ANTHROPIC_BASE_URL` naming the gateway (interface 5) and an `apiKeyHelper` that reads a short-lived token of the Bot's own, as at a cluster; the gateway forwards with the place's credential. No credential of the account is in a workspace. With a subscription, this is the intermediating the legal page forbids.
- **B. The login in the daemon's store, each Bot an access token alone.** The unmodified binary signs in and refreshes in the daemon's runs; each Bot's folder gets the access token and its expiry, never the refresh token, rewritten after each refresh. A Bot holds a credential for at most the token's lifetime. Unclear under the terms, as above.
- **C. An API key.** A Console key, held by the gateway alone, as A does. Allowed: the key is configured by its owner for their own use and billed to them, which is how a cluster's gateway already works (ADR 0044, garam-bot#1210).

## Decision

1. **The store.** The place's login store is the folder `--user-login-dir` names, `/var/lib/garam-bot-login` in the package. It is a folder of the host, outside every workspace's volume, and holds the harness's whole login: its credentials, refresh token included, and the settings the login writes.
2. **Sign-in through interface 12.** An admitted peer signs the store in through a login session (interface 12 LOGIN-1 to LOGIN-9, release 0.4.0). The daemon runs the harness's own login, the unmodified `claude auth login`, in a container of the harness's image (`--workspace-image claude-code=…`) with the store mounted as its `CLAUDE_CONFIG_DIR`, takes the first `https` address it prints, and writes the code the person pastes to its standard input. The person signs in on Anthropic's own page. A session ends with the run: `succeeded` when the harness exits 0. The daemon reports the login's state from the harness's own check, `claude auth status`, run the same way at its start, after each session and at least every 15 minutes.
3. **Only the daemon's runs mount the store.** The store is mounted into the daemon's login runs alone. No workspace mounts it, read-only or otherwise, so no Bot can read or write the place's login.
4. **Each Bot's Claude state is its own.** Each `claude-code` Bot gets a configuration folder of its own under the daemon's state directory, named by the Bot, mounted into its workspace alone as its `CLAUDE_CONFIG_DIR`. Its settings, sessions and transcripts stay there, outside its workspace's volume, and no other Bot's workspace mounts it. Deleting the Bot removes the folder with its records (interface 2's `DELETE`, garam-bot#1439).
5. **Recommended: C where the place has an API key, B for a subscription, never A with a subscription.** With a key, the place's model gateway holds it and each Bot calls through the gateway with a token of its own, so no credential of the account is in a workspace. With a subscription, a login run refreshes the store before the access token expires and writes each Bot's folder a credentials file with the access token and its expiry alone, again after each refresh. A Bot can use and leak an access token for at most its lifetime, and can neither refresh nor sign the place out, nor reach another Bot's folder. B is built only once sauce accepts the terms finding above for it; until then the daemon builds decisions 1 to 4 and 7 to 9, and ADR 0056's mount stays for a subscription.
6. **Not read-only.** No option gives a Bot the store read-only: a refresh token readable by a Bot outlives every session.
7. **Refresh is locked.** The daemon runs one login run at a time against a store — a session, a check, a refresh or a Bot's copy — under a lock it holds for the length of the run. A second session is refused 409 `login_in_progress` (LOGIN-4). A store is one daemon's alone.
8. **The login runs' network.** A login run has the filtered public network of ADR 0055, whether or not `--workspace-network` gives it to workspaces: the harness signs in and refreshes with its provider. It runs nothing but the harness's own login commands.
9. **The code.** The daemon keeps a session's code in memory alone and hands it to the harness's standard input once (LOGIN-6, LOGIN-7). Its own account reads the store only through the runs, and no answer of interface 12 carries any part of the credentials.

**Until decisions 4 to 6 are built** (garam-bot#1450 item 4), ADR 0056's shared read and write mount stays: each `claude-code` workspace mounts the store and refreshes it itself, which the daemon's lock does not reach. They supersede that mount.

Rejected:

- **A with a subscription.** The gateway would store the user's Claude.ai session tokens and attach them to requests, which the legal page forbids.
- **The login read-only in every workspace, refreshed by the daemon.** Each Bot could read and send away the refresh token, and sauce's intent keeps it out of every workspace.
- **Each Bot refreshing its own copy.** A refresh invalidates the refresh token the others hold (ADR 0056's sign).
- **The person running the login on their own computer and pasting the credentials.** The credentials would pass through the app and the API, which LOGIN-7 keeps them out of.
- **The daemon's own account running the login on the host.** It would put a harness outside a container, which garam#2207 refused.

## Consequences

- The app signs the place in with no command typed. The hand-run `docker run … auth login` stays for a headless install.
- The daemon needs the harness's image to sign in, and a login run is one more container the engine runs.
- How the harness asks for its code and prints its address is the harness's, so a change of `claude auth login`'s output can stop sign-in, and the daemon's tests pin it with a stand-in.
- A place with an API key needs a model gateway at the PC, which the daemon does not serve yet (`runtime.md`).
- Until decisions 4 to 6 are built, workspaces still refresh the shared credentials with no lock, and every Bot can read them, as ADR 0056 says.
- A Bot's records outlive its workspace and are the daemon's to remove, and a Bot made before the change starts with an empty folder of its own.
- Under B, the daemon's refresh is the one thing keeping Bots signed in: while it fails, each Bot's token runs out.
- A hand-run login against the store is not under the daemon's lock.

## Signs the decision was wrong

- Anthropic's terms, or an answer from Anthropic, settle B as not allowed, or A as allowed for a person's own subscription on their own computer.
- The harness refuses a credentials file with no refresh token, or does not read a token the daemon rewrote while it runs.
- `claude auth login` cannot take its code on standard input, or prints its address only to a terminal.
- The access token lives so long that a Bot holding it is little safer than one holding the refresh token.
- People need different Claude accounts for different Bots of one place.
