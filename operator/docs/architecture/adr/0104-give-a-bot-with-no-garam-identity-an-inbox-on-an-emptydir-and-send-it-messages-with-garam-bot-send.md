# ADR 0104: Give a Bot with no garam identity an inbox on an emptyDir, and send it messages with `garam-bot send`

> Status: accepted
> Date: 2026-11-29

Append-only: once merged, the body below is not rewritten. A fact later found wrong is corrected in an appended note, not edited out; a revised decision is a new ADR that supersedes this one.

## Context

- **A Bot at its place takes tasks from an inbox.** The runtime takes a Bot's tasks from a `MessageSource`: garam's mailbox for a Bot garam declared, and otherwise the `Inbox` over `--inbox-dir`, one file per message (garam-bot `docs/architecture/runtime.md` §Messages). With neither, the session opens and is given no task.
- **The manager gave the Inbox to no Bot.** `applyStatefulSet` passes no `--inbox-dir`. A cluster-owned Bot, which has no garam identity (ADR 0099 decision 12), could therefore never take a task, and neither could a garam-owned Bot where the release names no garam machine listener. A Bot declared at its place with no garam must be able to take a task.
- **The runtime image holds no shell and no `tar`.** `build/runtime.Dockerfile` is `distroless/static`. `kubectl cp` needs `tar` in the container, and `kubectl exec` needs a program to write the file, so neither reaches an inbox as the image stands.
- **The Inbox's file form is fixed.** A name is the task's identifier, a name starting with `.` is skipped so a writer can stage a file, and a file over 1 MiB is set aside. A writer that is not this process has to follow those rules by hand.

## Decision

1. **A Bot with no garam identity gets an inbox.** For every Bot that is not garam-owned, the manager adds an `emptyDir` volume named `inbox` mounted at `/run/garam-bot/inbox`, and passes `--inbox-dir /run/garam-bot/inbox`. A garam-owned Bot gets none: its tasks are garam's, and the runtime refuses `--inbox-dir` beside `--mailbox-url`.
2. **A message is given with `garam-bot send`.** The runtime image's binary gains `send ID`, which reads the message from standard input and writes it to the inbox as task `ID`, in the Inbox's own form: it stages the content under a name starting with `.`, and links it to `ID` once whole, so the Inbox never reads half a message. It refuses an `ID` that is no task identifier or already in the inbox, and a message over 1 MiB, and leaves nothing behind. `--inbox-dir` defaults to `/run/garam-bot/inbox`.
3. **The way in is the Pod's exec.** `kubectl exec -i <bot>-0 -n <namespace> -- /garam-bot send <id> < message` gives the Bot one task. The right to do so is the one who holds `pods/exec` in the Bot's namespace, which the chart gives no program. `kubectl exec <bot>-0 -n <namespace> -- /garam-bot status` prints the status file `run` writes, since the image holds no shell to read it with, so a task's end is read from outside the Pod as `session.completed` and `session.lastTask`.
4. **The inbox does not outlive its Pod.** A message not yet done when the Pod is replaced is lost. The Inbox is a place's own convenience, not garam's mailbox, which keeps a message until it is acknowledged.

## Consequences

- A Bot declared by `kubectl apply` takes a task, and the connector's end-to-end suite sends one and reads the Bot's status end at `session.completed`.
- A user's existing Pod template for a cluster-owned Bot changes, so its StatefulSet rolls once when the manager is upgraded.
- The runtime gains two subcommands, `send` and `status`, and `runtime.md` names them.
- No program of the chart can write an inbox: the manager and the connector hold no `pods/exec`.

## Signs the decision was wrong

- A user needs tasks to survive a Pod's replacement, and writes them to a PersistentVolume instead: the inbox should then be a claim.
- A task source other than a file turns up for a place-owned Bot, such as a queue the place already runs: `--inbox-dir` should then yield to it, as it does to the mailbox.
- Users reach for `kubectl exec` rights only to send messages: a small authenticated listener in the Pod would then serve them better.
