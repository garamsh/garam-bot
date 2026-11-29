# ADR 0046: A bot's availability is one condition of interface 1 that its place writes and reports, and garam ages by its own clock

> Status: accepted
> Date: 2026-11-29

A record states one current decision and is kept current: update the body when the decision evolves; delete the record when the decision stops carrying meaning. A number is never reused or changed: a record keeps its number and file name, and a deleted record's number stays unused and is listed in the index as removed (`README.md` §Rules 3). History lives in git, not in the log.

## Context

Other bots and people need to know whether a bot can take a message now, and why not. sauce marked this important (garamsh/discussions discussion 6, comments 19996127 and 19996087), under comment 19993730's bar: garam-bot is used without garam too, so what it offers there is the same.

What exists, at garam-bot `c18ca63a026a52f3c6566aff3406e345e4fb0f77` and garam `033c36d59e6bc63bcc52ba5598b0ec6bbbb44088`:

- **The status file** (`runtime.md` §The status contract). `garam-bot run` writes `/run/garam-bot/status.json` every 5 seconds: `state`, `heartbeat`, `token`, `workspace`, and `session` with the reason no task runs. `garam-bot probe` answers whether the process runs, and is the Pod's readiness and liveness probe (`operator/internal/controller/bot_workload.go`).
- **Interface 1's status** (`api/declaration/v1alpha1/README.md` §Status). STA-1's `Running` is the one Bot condition. A place's manager writes it: the operator's Bot reconciler from the container's readiness (`operator/internal/controller/bot_status.go`), the daemon from its child once built (ADR 0039).
- **Reports** (`api/cluster-connection/v1alpha1/README.md` §Reports). A place sends its whole view within 10 seconds of a change and at least every 5 minutes, every own object with its `status` (REP-1, REP-2, REP-4). garam keeps the latest and records `lastContactAt`, its own time of every authenticated request (REP-5). REP-9 and garam ADR-0188 decision 3 make every `status` display data that garam keeps and never reads.
- **The mailbox** (garam ADR-0194, garam `docs/architecture/messaging.md` §A bot's mailbox). A message to a bot is stored in garam's queue until the bot's process polls it. The queue bounds a body at 65536 characters, deletes an undelivered message after 30 days, spends an attempt on each hand-out and stops at 3. A sender reads `pending`, `claimed`, `completed` or `exhausted` by `getMessageStatus`, and 404 once swept. The claim is ordered by store time (`ORDER BY m.created_at, m.id` in garam `platform/internal/message/postgres/queries.sql`).
- **The inbox** (garam-bot-operator ADR 0104). A bot with no garam identity takes messages from files in `--inbox-dir`, in name order.
- **The driver takes a message only from an open session** (`internal/bot/driver.go`, `serve` opens the session before `step` calls `take`). So a bot that cannot run a task polls no message and spends no attempt.
- **garam's own agents** report `connected` or `disconnected` themselves, and their state "expires none; silence is not disconnected" (garam ADR-0053, `reportRuntimeState` in `platform/api/machine.yaml`). A bot needs the opposite: a place that falls silent must stop counting as available.

Options considered for each part:

- **Where the format lives.** A member of the status file alone; a new interface of its own; or a condition of interface 1 beside STA-1, which every place's manager already writes and every report already carries in `status`. The condition is a Kubernetes condition, so a cluster shows it with no new reader.
- **How a place learns its bot's reason.** At a cluster nothing reads the status file from outside the Pod: the manager has no `pods/exec`, and the runtime opens no port (ADR 0033). The options were a call from the process to its connector carrying its availability, or the container's readiness, which the kubelet already carries, with a coarser reason. Readiness was chosen while one Pod held one bot. ADR 0047 puts several bots in one process, whose one readiness cannot answer for each, so the call is taken: interface 9's report.
- **Who decides a silent place.** The place's own clocks (`observedAt`, `lastTransitionTime`), which skew and stop with the place; or garam's clock against `lastContactAt` and the time a report arrived, which garam writes itself.
- **Presence by the bot itself.** A call from each bot's process to garam, as garam's agents report state; or availability read from mailbox polls. The first is a second path beside reports, needs a garam identity that a place-declared bot lacks, and gives nothing without garam. The second sees only bots with a garam identity, gives no reason, and reads a bot working a long task, which polls nothing meanwhile, as gone.
- **Messages to an unavailable bot.** A queue of its own; refusing them; or the mailbox and the inbox as they are, which already keep a message until its bot takes it.

## Decision

1. **The format is interface 1's condition `Available`**, STA-2 in a release of `v1alpha1`. It is `True` while the bot can take a message, working on one included, and `False` while it cannot. Its `reason` is one of:
   - `Available`, with `True`;
   - `Starting`, where the process runs and names no reason yet;
   - the status file's session reasons, `WaitingForWorkspace`, `HarnessMismatch`, `AdapterUnavailable` and `MessageSourceUnavailable`, and the workspace's `WaitingForGateway`;
   - `NoWorkspace` for a Bot with no attachment, and `NoMessageSource` for one with neither a mailbox nor an inbox, since neither takes a message;
   - `Stopped`, where the process stopped or nothing runs the Bot, `BotInvalid` and `Failed`, the runtime's termination reasons, and `Unresponsive`, where the status file's heartbeat is more than 30 seconds old;
   - `NotReady`, where whoever writes it sees the bot cannot take a message and cannot see why.

   Its `observedGeneration` is the generation run, and its `message` display text. A reader that does not know a reason acts on the `status` alone (VER-2).

2. **The bot's process states it, in the status file.** `garam-bot run` writes `availability`: `available`, `reason` and `since`, the process's time of its last change. In a host of several Bots, each bot's goes in its own status file (ADR 0047 decision 3). `garam-bot probe --available` exits 0 only while the bot is available and the heartbeat is at most 30 seconds old, with `--bot NAME` in a host of several. It serves a manager outside garam-bot. `garam-bot probe` stays the liveness probe, so an unavailable bot is not restarted.

3. **The place's manager writes the condition, from the host's reports** (ADR 0047 decision 4). Each bot's part reports its `availability` to its connector by interface 9, on each change and at least every 30 seconds. The place writes `Available` from it, with the exact reason, at a cluster as at a PC and a naru host:
   - the termination reason, or `Stopped`, where the host stopped;
   - `Starting` where the host runs and has not reported the bot yet;
   - `Unresponsive` where the latest report is more than 60 seconds old.

   At a cluster `Running` is written from the container running. The Pod's readiness is `garam-bot probe --hosting`, the host running a part for every Bot assigned to it, and does not mean available.

4. **Reports carry it unchanged, and garam may read it** (interface 4 `v1alpha1`, a release adding REP-10 and REP-11; `v1alpha2` carries both for every place, 5.2):
   - **REP-10.** A Bot's `Available` condition in a report is the place's statement of its availability. The server may read its `status`, `reason` and `observedGeneration` to answer availability, and for nothing else. Its `message` stays display data under REP-9.
   - **REP-11.** A client may send `connector.contactInterval`, from 30 to 300 seconds, and then makes an authenticated request at least that often while it runs. The cluster connector's long poll (DECL-3) already does, and it sends 60.

5. **garam ages it by its own clock.** The availability garam answers for a bot is, in this order:
   - `Unknown`, reason `PlaceUnreachable`, where garam's clock is more than the place's `contactInterval` (300 seconds where it sent none) plus 60 seconds past `lastContactAt`;
   - `Unknown`, reason `ReportStale`, where it is more than 360 seconds past the arrival of the latest report, REP-4's 5 minutes and the same 60;
   - `Unknown`, reason `NotReported`, where that report holds no Available condition for the bot;
   - otherwise the reported condition.

   Its `since` is garam's time of the last change of that `status` and `reason`. A place's `observedAt` only orders its reports (REP-5), and its `lastTransitionTime` is shown, never compared. garam evaluates on each report and contact, and at least every 30 seconds for a deadline passing with nothing received. Who writes what:
   - the bot's process writes the status file, and nothing else writes it;
   - the place's manager writes the condition, and its connector reports it;
   - garam writes `lastContactAt` and the report's arrival, as now, and its own availability record with `since`.

6. **Readers and events are garam's API, pulled.**
   - A person of the bot's organization reads a bot's availability under the bot's read permission. A bot or an agent of the same organization reads it on the machine listener, as the organization's policy allows (garam ADR-0189).
   - The answer is the `status`, `reason` and `since` above, the place and its `lastContactAt`, and what the place reported.
   - Each change of `status` or `reason` is one event. A reader watches by a long poll with a version cursor that answers at once on a change, as declarations are pulled (DECL-3). A watcher behind is answered the current state, not each change it missed.

7. **Messages to an unavailable bot wait where they wait now.**
   - **Where.** A bot with a garam identity: garam's queue, its mailbox. A bot without one: its inbox directory. Nothing refuses a message because its bot is unavailable.
   - **Bound.** The queue's 65536 characters a body, and the inbox's 1 MiB a message. garam adds a bound on one bot's pending messages: past it, a post is refused with 429 so the sender knows at once (1000 recommended, garam's to set). An inbox is bounded by its volume.
   - **Expiry.** The queue's 30 days from storing. An unavailable bot polls nothing, so it spends no attempt. A bot that breaks off a task it was handed spends one when the message is handed out again. An inbox file stays until its task ends.
   - **Ordering.** Oldest stored first, one at a time. A message handed out and not acknowledged comes again before later ones (garam ADR-0194 decision 3). An exhausted or rejected message is passed over. The inbox orders by file name.
   - **What the sender sees.** `getMessageStatus` answers `pending` while the message waits. The post's answer and that read carry the recipient's availability, as decision 6 answers it, so a sender tells a message waiting on a gone bot from one waiting on a busy one. After 30 days the read answers 404 as now, since garam keeps no expired state (`messaging.md`).

8. **Without garam it is the same record, read at the place.**
   - A cluster's Bot shows `Available` in `kubectl get bot`.
   - The daemon's local API answers each Bot's condition and watches it (garam-bot#1234).
   - `garam-bot status` prints the status file's `availability`, and `garam-bot probe --available` serves any other manager: systemd, a container engine, or another orchestrator.
   - A controller other than garam reads each Bot's `Available` condition at its place, through the kube API or the daemon's local API, as garam's connector reads it to report (ADR 0051 decision 6).
   - Queueing is the inbox. A file is pending while it exists, done once removed and rejected as `.<name>.rejected`.

   No place falls silent to a reader at the place itself. The heartbeat's 30 seconds is the staleness there.

Implementation: garam-bot#1350 (the status file and the probe), garam-bot#1351 (interface 1's and interface 4's releases), garam-bot#1352 (the cluster's manager and connector, its condition from interface 9's reports as garam-bot#1357 builds them), garam#2129 (availability read, aged, answered and watched), garam#2130 (the mailbox's bound and the sender's view). The daemon writes the condition in 5.4 and answers it in garam-bot#1234.

## Consequences

- One condition reads the same at a cluster, a PC, a naru host and in garam. A reader without garam reads it where the bot runs.
- Every place's reason is exact, since it comes from the bot's own part. A place's view lags its bot by up to 30 seconds where nothing changed.
- Readiness does not mean available, so no rollout waits on a bot's availability, and liveness does not either, so no bot restarts for it.
- garam reads one member of a report it read none of. That needs a garam record beside ADR-0188's decision 3, which is append-only, and a validated, enumerated read of an untrusted member.
- garam detects a silent place within its `contactInterval` and 60 seconds, about 2 minutes for the cluster connector and 6 minutes for a client that sends none. A dead bot at a live place shows within REP-4's 10 seconds.
- garam evaluates every bot's availability at least every 30 seconds, which costs a sweep over every place record.
- A message to a bot never polled still costs 30 days of storage, now within a bound per bot.
- No new interface is added. Interface 1 and interface 4 each take a release of `v1alpha1`, and the status file and the probe gain a member and a flag.

## Signs the decision was wrong

- garam shows `PlaceUnreachable` for a place that is up, because its contact is sparser than it promised or the one-second write of `lastContactAt` hides a request.
- A bot shows `True` while it takes no message, because a failure the driver does not name in its status keeps it from tasks. The reasons then miss a case.
- A report lost between a part and its connector shows a live bot `Unresponsive`, often enough that the place must read the bot another way.
- A manager outside garam-bot needs the status file pinned by a version. The status contract then becomes an interface under `api/`.
- Senders keep posting to bots that stay unavailable for days, and the bound per bot or the 30 days turns out to be the wrong measure of what to keep.
