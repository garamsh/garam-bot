# ADR 0047: One bot's process hosts several Bots of one namespace, each with its own key, workspace, status and availability

> Status: accepted
> Date: 2026-11-29

A record states one current decision and is kept current: update the body when the decision evolves; delete the record when the decision stops carrying meaning. A number is never reused or changed: a record keeps its number and file name, and a deleted record's number stays unused and is listed in the index as removed (`README.md` §Rules 3). History lives in git, not in the log.

## Context

sauce asked for one bot process, the part of a bot outside its workspace, to serve several bots, while the harness keeps one workspace per bot (`garamsh/discussions` discussion 6, comment 19996127, item 2). Comment 19993730 sets the bar: garam-bot is used without garam too, so a host of several bots must work the same without garam.

What exists, at garam-bot `be58236c9cd0ca5e652a15c154aac8ccb1008c51`:

- **One process, one Bot.** `garam-bot run` runs the one Bot `--bot-file` names (ADR 0033, `runtime.md`). Its per-bot inputs are flags: the credential files, `--bot-grn` and `--inbox-dir`. The manager's Bot reconciler runs each Bot as one StatefulSet of one (`operator/internal/controller/bot_workload.go`). The daemon will run a child `garam-bot run` per Bot (ADR 0039).
- **A process per bot was the plan.** ADR 0031 has one pod per organization "with a process per bot". `BotPool` (interface 1) is "the pods the Shared bots that name it run in, and how many bots one pod runs", bounded by `maxBotsPerPod` at 1000. Its Go type's comment still says "one garam-bot per pod and a process per bot" (`api/declaration/v1alpha1/bot_pool.go`). The operator's `connector.md` §Open questions leaves "Several bots in one pod" for a runtime that runs them.
- **A credential names one bot.** Interface 6's CRED-1 and interface 7's CRED-1 require a place credential "naming the bot". Interface 7's BOT-1 resolves the bot "from the credential and what the place runs, never from the request". At a cluster that credential is the Pod's projected ServiceAccount token, and the binding requires a Pod "under the Bot's ServiceAccount", the Pod of the StatefulSet the Bot controls (garam-bot-operator ADR 0097). A projected `serviceAccountToken` volume holds a token of the Pod's own ServiceAccount alone (Kubernetes, "Projected Volumes", §serviceAccountToken). So a Pod running several bots holds one identity, not one per bot.
- **The process key, the pin and the limits are per instance.** Interface 7's PIN-1 pins the first key per workload instance. Its LIMIT-2 and DIAL-3 bound a workload instance. Interface 6's CRED-3 spends a credential with its first token.
- **A federated tool's subject is the bot's own workload token.** Interface 7's session tokens call takes, for a `federated` tool, a JWT the place issued "for the calling workload" that "names the calling bot". At a cluster that means its `sub`, `system:serviceaccount:<namespace>:<name>`. The tool's issuer trusts that identity.
- **Availability is per Bot** (ADR 0046). At a cluster it was read from the container's readiness, which is one answer for the whole container.
- **StatefulSet Pods share one template** (Kubernetes, "StatefulSets"). So a Pod of a pool cannot mount a ConfigMap of its own bots by its ordinal.

Options considered:

- **What hosts the bots.** One process per bot, with only the Pod shared. Or one process holding every bot of its host, each bot in a part of its own. A process per bot costs a Go runtime per bot, up to 1000 per pod, which is what sauce asked to remove.
- **How a host learns its bots.** Flags per bot, which do not scale past one. A directory of Bot files, which a manager writes and a person can write without garam. A ConfigMap per Pod, which a StatefulSet cannot mount by ordinal. Or a call to the place's connector, which pushes changes at once and also carries what a file cannot, such as a garam bot's GRN.
- **How a hosted bot authenticates.** A credential per bot, which a Kubernetes Pod cannot be given for another ServiceAccount. Or the connector minting credentials per bot, which is a credential service of its own. Or the host's own credential with the request naming its bot, where the server checks that the place assigned the bot to the host.
- **How each bot's availability leaves the host.** Container readiness, one answer for several bots. The status file, which nothing outside the Pod reads (ADR 0033). Or a report from the host to its connector: the call ADR 0046 rejected while one Pod held one bot, and named as the fix where the exact reason must leave a cluster.
- **What readiness and liveness mean.** A host ready while every bot is available, so one bot stalls a rollout of all. Ready once any is available. Or ready once the host runs a part for every Bot assigned to it, with each bot's availability its own condition.

## Decision

1. **`garam-bot run` is a host of one or more Bots of one namespace.** It takes its Bots from exactly one of these:
   - `--bot-file`, a host of one, as now;
   - `--bots-dir`, a directory of Bot files in interface 1's file form, one Bot to a file, read again every 5 seconds;
   - `--hosting-url`, interface 9 from its place's connector (decision 5).

   `--hosting-url` is the server's `https` base URL. It needs `--hosting-trust-file`, the certificates that server is trusted by, and `--hosting-credential-file`, the place's credential of the host instance, each read again as interface 9 says. The host's key has no flag: the process makes it at start and holds it in memory alone (interface 9 KEY-1). The daemon's host child and a BotPool's Pods are given the same three flags. The namespace is the assignment's, so `--namespace` is refused beside them.

   A host runs Bots of one namespace only, so it never mixes organizations (ADR 0031). A Bot of another namespace is not started, and the host's status names it. The host's own flags are as now: the connector, its trust and the host's credential files, and the controller bindings of the place (ADR 0051 decision 2).

2. **Each hosted Bot runs in a part of its own.** A part holds:
   - its own ES256 key, so a token is bound to one bot (interface 6 KEY-1). The process makes it when a part of that Bot's name first starts and keeps it in memory, because a server pins the first key of the host instance for a Bot (interface 7 PIN-1), and would refuse a part started again with another;
   - its own token, its own workspace and driver, since the harness keeps one workspace per bot (ADR 0043);
   - its own message source: interface 11 at its controller binding, or its inbox at `<--inbox-dir>/<name>`;
   - its own status.

   Parts start and stop alone:
   - an added Bot starts a part;
   - a removed Bot stops its part as SIGTERM stops a host of one;
   - a Bot whose generation changed is stopped and started again, with the same key;
   - a part that cannot start stays `BotInvalid` or `Failed` while the others run, and is tried again when its Bot changes.

   A fault the runtime catches ends its part alone. A fault it cannot catch, such as running out of memory, ends the host and every part in it.

3. **Status and probes are per bot, and the host's are about the host.**
   - **The status files.** A host of one writes `/run/garam-bot/status.json` as now. A host of several writes it with the host's `state`, `heartbeat` and the names of its bots and their state. Each bot's status, in the format a host of one writes, goes in `/run/garam-bot/bots/<name>/status.json`, its `availability` (ADR 0046) included.
   - **The commands.** `garam-bot status --bot NAME` prints a bot's status, and `garam-bot send --bot NAME ID` gives that bot's inbox one message.
   - **Liveness.** `garam-bot probe` is the Pod's liveness probe. It exits 0 while the host runs and its heartbeat is at most 30 seconds old.
   - **Readiness.** `garam-bot probe --hosting` is the Pod's readiness probe. It exits 0 while the host also runs a part for every Bot assigned to it, each having read its Bot.
   - **One bot's availability.** `garam-bot probe --available --bot NAME` exits 0 while that bot is available, and serves a manager outside garam-bot. A host of several refuses it without `--bot`.
   - **One unavailable bot among several** changes neither probe. Nothing restarts and no rollout waits on it, and only its own `Available` condition goes `False`.

4. **Each bot's availability reaches its place by a report** (this changes ADR 0046 decision 3).
   - **The report.** Each part reports its `availability` to the connector by interface 9, on each change and at least every 30 seconds.
   - **Writing the condition.** The place writes each Bot's `Available` condition from the reports, with the exact reason, at a cluster as at a PC and a naru host.
   - **Where the host cannot report:**
     - where the host stopped, the condition is the termination reason, or `Stopped`;
     - where the host runs and has not reported the bot yet, it is `Starting`;
     - where the latest report is more than 60 seconds old, it is `Unresponsive`.
   - **Readiness** no longer means available.

5. **Interface 9, hosting, is `api/hosting/v1alpha1/`.** It is the protocol between a host and the place that assigns it Bots. Its client is the host process, and its server is the place's connector: the cluster connector, and the daemon for its children. It carries:
   - **the assignment:** a long poll with a cursor, answered at once on a change and held up to 50 seconds as DECL-3 holds. It answers the Bots the place assigned to the calling host instance, each in interface 1's file form, with what the place gives for each: its controller binding, for a Bot a controller declared. It also says whether the place is a PC, where alone the host has a harness use the user's own login;
   - **availability:** a part's report of its bot's `availability`, as decision 4 sends it;
   - **tasks:** a part's report that a task began, with its one-line summary, and that it ended, with its outcome, which a place keeps as the Bot's activity (ADR 0053);
   - **drain:** in the assignment, that a Bot is to take no new message and finish the one in hand (ADR 0053).

   The credential is the place's credential of the host instance, of the audience `garam-hosting`, with interface 7's proof and limits. Without garam, a manager of the user's own serves it, or uses `--bots-dir` and the status files instead. It is held to the interface rules: a specification, a conformance suite, and a reference server as the second implementation (`docs/convention/interfaces.md`).

6. **Interfaces 6 and 7 take a host's credential, each in a release of `v1alpha1`.**
   - **The bot named by the request.** Where the place's credential names a host instance, each request names its bot in `Garam-Bot: <name>`. The server resolves the bot from the credential's instance and the place's assignment. The header selects among the bots assigned to that instance and never widens the set: a bot not assigned to it is answered 403 `unknown_bot`, so BOT-1's "never from the request" still holds for authority. A credential that names one bot, as now, needs no header, and one that disagrees with it is answered the same 403.
   - **Keys, pins, spent credentials and limits are per bot.**
     - A key is pinned per instance and bot (interface 7 PIN-1).
     - A credential is spent per bot (interface 6 CRED-3).
     - The bounds per workload instance hold per instance and bot (interface 7 LIMIT-2, DIAL-3), under a bound of the whole instance that the place sets.
   - **Interfaces 5 and 8 change nothing.** Their issuer is the place's interface 7 server, which names the bot it resolved.

7. **At a cluster, a BotPool is a set of hosts.**
   - **The hosts.** The operator runs a BotPool as Pods that each run one host of at most `maxBotsPerPod` Bots, under the pool's own ServiceAccount.
   - **Assignment.** A Shared Bot naming the pool stays on the Pod it was assigned to. A new one goes to the lowest ordinal with room, the pool grows when every Pod is full, and it shrinks only when its last Pod is empty.
   - **The Pod's credential.** It is its projected ServiceAccount token, and the connector binds it to the Pod and to the Bots assigned there, widening ADR 0097's binding.
   - **A Dedicated Bot** is a host of one under its own ServiceAccount, as now. So is a Shared Bot that names no pool, until interface 1's open question on BotPool membership is decided.
   - **A Shared Bot that declares a `federated` tool** runs in a host of one under its own ServiceAccount, since the tool's subject must be that bot's own workload identity and a pool Pod holds only the pool's.

8. **At a PC and a naru host, the daemon runs one host child.** A place there holds one namespace (`bot-system.md` §Execution places), so the daemon runs one host child for all of its Bots. It serves interfaces 6, 7 and 9 to that child, writes each Bot's condition from interface 9's reports, and issues the host's credential as it is decided with the daemon (ADR 0039, garam-bot#1207). This changes ADR 0039 decision 1's child per Bot.
   - **A session asks its place only for the tokens it needs.** With `model.userLogin`, which a PC's part sets, it needs no model token, since the model credential there is the user's own login, and with no tools it needs no tool token. A part with neither writes its adapter token alone and does not call interface 7's session tokens.

9. **Without garam, the same host.** `garam-bot run --bots-dir` runs several bots under systemd, a container engine or any other manager. They read each bot's status file and its probe, give messages by `garam-bot send --bot`, and serve interface 9 where they want assignment by a call.

Implementation: garam-bot#1355 (the host in `garam-bot run`), garam-bot#1356 (interface 9, and the releases of interfaces 6 and 7), garam-bot#1357 (the operator's BotPool hosts and its connector's side). ADR 0046's cluster condition, garam-bot#1352, is written from interface 9's reports. The daemon's host child is 5.4's.

## Consequences

- A host of 1000 bots is one Go process rather than 1000, so a pool Pod's memory is one runtime and 1000 parts.
- Bots of one namespace share a process. One bot's part reaches every other part's keys and tokens in that memory, as one Pod already reached every process's files. Organizations stay apart because a host holds one namespace.
- A fault the runtime cannot catch stops every bot of the host. Each comes back with a new key when the host restarts.
- The exact reason a bot cannot take a message now reaches garam from a cluster too, and a cluster's rollouts no longer wait on any bot's availability. That reverses ADR 0046's coarse cluster reason and its readiness that meant availability.
- A host holds one interface 11 long poll per Bot of a controller binding, so up to 1000 at once to garam from a pool Pod.
- A new interface, 9, has to be specified, with its suite and reference server, and interfaces 6 and 7 each take a release.
- A Shared Bot with a `federated` tool costs a Pod of its own.
- At a PC and a naru host, every bot of the place stops together when the host child does.

## Signs the decision was wrong

- Hosts restart for faults the runtime cannot catch often enough that one bot takes down its neighbours. A host's size, or a process per bot, is then the measure to bring back.
- Many Shared Bots declare `federated` tools, so pools hold few bots and density is lost. The place then has to issue each bot's subject, such as a ServiceAccount token per bot obtained by TokenRequest, rather than place the bot alone.
- garam's mailbox cannot hold 1000 long polls per Pod, and a poll of several mailboxes at once becomes garam's to add.
- The `Garam-Bot` header is set by a part for another bot of its host, so a bot acts as its neighbour. A credential per bot is then needed even inside a host.
- Interface 9's assignment and the files of `--bots-dir` diverge until a manager outside garam-bot needs both. One of them then has to go.
- The 30-second report from each of 1000 parts loads the connector, and the report has to be batched per host.
