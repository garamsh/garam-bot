# ADR 0054: A bot's workspace reaches codehub with a short-lived token its process exchanges for codehub's audience and rewrites into a file `ch` reads

> Status: accepted
> Date: 2026-12-05

A record states one current decision and is kept current: update the body when the decision evolves; delete the record when the decision stops carrying meaning. A number is never reused or changed: a record keeps its number and file name, and a deleted record's number stays unused and is listed in the index as removed (`README.md` §Rules 3). History lives in git, not in the log.

## Context

- **The owner's decisions.**
  - A bot's code repository is codehub, used from the bot's workspace through codehub's own CLI `ch` or its HTTP API (sauce, 2026-12-05). codehub's ADR 0026, no MCP server in codehub, stands, so codehub is not a tool of interface 2's TOOL-1.
  - Credentials live only where the bot runs, and the controller's server never holds them (`garamsh/discussions` discussion 6, comment 20148565).
- **What interface 2 lets into a workspace.** CRED-1 admits the adapter's token, the model token and the tool tokens, each living at most an hour and rewritten by the caller. The bot's own token, which its controller issues by RFC 8693 and binds to the bot process's key by DPoP (RFC 9449), stays at the place (ADR 0042), because the harness cannot sign proofs with that key.
- **What codehub accepts** (codehub at `652c2d9c1744408d82814e3d2de106b745ea9c2b`, `docs/architecture/access.md` and its ADRs 0027 to 0031 and 0043):
  - an OIDC JWT bearer access token verified offline, or one introspected, bound to the deployment's one configured audience; the principal is (`iss`, `sub`), and agents are principals as people are (ADR 0027, ADR 0028, ADR 0029);
  - scope is not carried in the token: each call is decided by the AuthZEN decision point, which in the `grn` profile gets the token's `sub` as the subject and `codehub:repo.read` or `codehub:repo.write` on `grn:<org>/codehub/repo/<id>` with the path as `context.path` (ADR 0030, ADR 0043).
- **What `ch` reads** (codehub at the same revision, `crates/ch/src/cli.rs` and `token.rs`): a token from the file `CH_TOKEN_FILE` names, read on every invocation with surrounding white space removed, and the server from `CH_SERVER`. With a token source it does no login and writes no token to its state. An RFC 8693 exchange of its own is optional, by `CH_EXCHANGE_ENDPOINT`. codehub's release publishes the `codehub/server` and `codehub/runner` images and no `ch` binary or image (`.github/workflows/release.yml`).
- **Object bytes do not go through the API.** `ch` moves them by plain HTTP to presigned URLs of codehub's object store (codehub `docs/architecture/interfaces.md`), so a workspace that runs `ch` reaches that store's host as well as the server.
- **Controller tokens for outside parties.** garam, one controller, gives a party outside it that verifies offline a narrower JWT bound to that party's audience, by a further exchange of the bot's token, living no longer than it (garam ADR-0189 decision 2, at garam `26c62e1b008ff287f9c6d628a607a4a972774c0f`). garam ADR-0191 at the same revision binds by DPoP every token garam issues to a bot's process, which a workspace cannot present.
- **Alternatives weighed.**
  - **The bot's process exchanges at the place and writes the result into the workspace** (chosen). The bot's token, its key and the exchange stay at the place; the workspace holds one token of codehub's audience alone, as it holds the model and tool tokens.
  - **The harness exchanges inside the workspace,** with `ch`'s own RFC 8693 exchange. The subject token would have to be in the workspace, which is the bot's own token: CRED-1 and ADR 0042 forbid that, and a bound token there is unusable anyway.
  - **A codehub proxy at the place,** as interface 8 is for MCP tools: the workspace calls the place with a place-issued token, and the place calls codehub with a bound token. codehub verifies bearer JWTs and no DPoP proof, `ch` sends object bytes to presigned URLs that no proxy of the API carries, and every HTTP service would need a proxy of its own. The token's reach is the same codehub grants either way.
  - **A long-lived codehub credential in the declaration,** as a `secretRef` tool's is. It would sit in the workspace past an hour, against CRED-1, and name no bot to codehub's decision point.

## Decision

1. **A bot's workspace reaches codehub with a short-lived token of codehub's audience, under the bot's own identity.** The token's subject is the bot's identity at its controller, so codehub's decision point decides each call for that bot, as for any other principal. No credential is added to codehub for bots.
2. **The bot's process obtains it at the place, by an RFC 8693 exchange of its controller token.** It presents its controller token as `subject_token` with a DPoP proof for the controller's token endpoint that names that token by `ath`, the base64url SHA-256 of it (RFC 9449), asks `audience` the service's audience and `requested_token_type` `urn:ietf:params:oauth:token-type:jwt`, and takes a JWT that is not bound to a key, lives at most an hour and no longer than the controller token. The token endpoint is the controller binding's (ADR 0051 decision 2). The bot's token and its key never leave the process; the workspace holds the service token alone. **The process's endpoint rule:** it posts to the `htu` the connector names (interface 6) only where that URL's origin is the one `--mailbox-origin` names, dialling it at `--mailbox-url` and trusting `--garam-root-file` alone, as it does the mailbox. For any other origin it sends nothing, holds the service unavailable and logs the refusal, with no fallback to the system's roots, so the bot's token reaches no host the place did not configure. The exchange carries no client authentication beyond `subject_token` and the DPoP proof. The binding file of garam-bot#1367 replaces this rule later.
3. **The process writes the token into the workspace as a file, and rewrites it** before it expires, with the other tokens, every 40 minutes. Interface 2's CRED-1 gains the service tokens beside the adapter's, the model's and the tools'.
4. **A Bot names the service in `permissions.services`** (interface 1 release 0.6.0): an entry keyed by `name`, whose one value in this release is `codehub`, with the deployment's `server` and its `audience`. A reader obtains a service token only for a Bot of a controller binding, never for an audience a service of its own place accepts, and holds the service unavailable otherwise. A Bot declared at its place has no controller token, so it has no codehub service in this release.
5. **The adapter presents the service to the harness** (interface 2 release 0.5.0). A session names `services`, each `{name, url, tokenFile}`; the adapter answers in `info` the services it presents and refuses any other. For `codehub` it runs the harness with `CH_SERVER` the service's `url` and `CH_TOKEN_FILE` its `tokenFile`, and `ch` on its `PATH`, and gives it no exchange setting of `ch`'s. The token file is `/run/garam-bot/services/codehub/token`, under interface 7's token directory.
6. **The workspace image carries `ch`.** An adapter image that answers `codehub` in `info` carries `ch` at a pinned codehub release, built from its source at that tag until codehub publishes `ch`, then copied from codehub's artifact by digest (ADR 0020).
7. **Egress to codehub is the place's.** The workspace's egress rules (interface 3's NET-1) allow the codehub server's host and its object store's host, as the place gives its workspaces the model gateway and the tool proxy. A Bot's own `permissions.egress` is not applied by interface 7 in its release (its §Open questions), so the place configures both hosts until it is.

What the other repositories own, stated as obligations, not descriptions. The garam items are a non-normative note on one controller (ADR 0051 decision 1); garam-bot's specifications name the controller binding's token endpoint alone.

- **garam, as a controller,** issues the exchange of decision 2: a JWT signed by its OIDC issuer, whose `iss` codehub's verifier is configured with, `sub` the bot's GRN `grn:<org>/iam/bot/<declaration id>`, `aud` the audience asked, `act.sub` the place's GRN, an expiry within an hour and no later than the subject token's, and no `cnf`. It refuses an audience that names no codehub deployment it registered, so a Bot cannot have garam sign a token for another party that trusts garam's issuer; it refuses a bot whose live declaration names no service of that audience. Decision 2's unbound token is an exception ADR-0191 has to state.
- **codehub** accepts that token as any principal's: its OIDC JWT verifier configured with garam's issuer and the deployment's audience, the `grn` AuthZEN profile sending the bot's GRN as the subject, and `repo.read` and `repo.write` decided per call as for its other callers. Its release publishes `ch`.
- **garam's policy** holds the grants that allow `grn:<org>/iam/bot/<id>` the `codehub:` actions on a repository, which the decision point answers.

## Consequences

- A bot uses codehub with codehub's own CLI and API, and no codehub surface is added for bots: no MCP server, no proxy and no credential codehub stores.
- A token read out of a workspace is a bearer token codehub accepts from anywhere for at most an hour, worth what the bot's grants allow in that hour. The model and tool tokens reach only the place's own gateway and proxy; this one reaches codehub directly. A leak is bounded by the hour and by codehub's per-call decision, not by the network.
- The process makes one exchange per service every 40 minutes, and a failed exchange leaves the earlier token until it expires, after which `ch` exits 3, not logged in.
- An adapter image grows by `ch`, and its build follows codehub's releases.
- The workspace needs egress to codehub's object store, so the place's egress list names a host codehub chooses.
- A Bot declared at its place, run without a controller, has no codehub service. An issuer of its own at a standalone place is a later release.
- Adding a service is a value of interface 1's `name` and an entry of interface 2's presentation table, each a compatible release.

## Signs the decision was wrong

- Leaked service tokens are used against codehub from outside the place, which would make a binding the workspace can carry, such as a proxy at the place, worth its cost.
- `ch` invocations fail on an expired token often enough to be noticed, which would show the rewrite schedule or the exchange's availability does not fit an hour.
- codehub's decision point cannot tell a bot's call from a person's where a policy needs to, which would show one kind of principal (codehub ADR 0027) does not hold for bots.
- A second service needs a presentation the adapter cannot state as environment and a file, which would make a generic service entry the wrong shape.
