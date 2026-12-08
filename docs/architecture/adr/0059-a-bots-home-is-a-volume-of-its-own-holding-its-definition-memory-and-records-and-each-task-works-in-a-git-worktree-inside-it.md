# ADR 0059: A Bot's home is a volume of its own, holding its definition, memory and records, and each task works in a git worktree inside it

> Status: accepted; amends ADR 0056's write path
> Date: 2026-12-08

## Context

sauce's bot structure keeps a Bot's definition and records outside its work environment (garam-bot#1450 item 4). ADR 0056 mounted one login folder read and write into every `claude-code` workspace, as the harness's `CLAUDE_CONFIG_DIR`, so every Bot's settings, sessions and transcripts shared one folder. ADR 0058 made that folder a read-only store of the owner's token and gave each Bot a writable `CLAUDE_CONFIG_DIR` of its own on its data volume, which garam-bot#1464 built. What it left open is what a task works in: today every task of a Bot runs in `/workspace` and continues one conversation of the harness, so one task's files and context are the next one's.

sauce decided the workspace unit on 2026-12-08, relayed by the COO:

- Each Bot gets one persistent volume holding its own Claude configuration folder: settings, sessions, transcripts. No other Bot's workspace mounts it.
- Each task gets a new git worktree made inside that volume, so tasks share no working tree while the Bot keeps its records across tasks.
- A security-sensitive Bot can declare an option in its spec to get a fresh volume for each task instead, keeping nothing between tasks. Persistent is the default.

sauce set a direction the same day: a garam Bot works like an Orca bot, with a SOUL of its own, its identity and way of working, and a memory of its own. The persistent volume is the Bot's home.

The lead settled the points those left open (garam-bot#1450 part 4): the worktree is made from one repository per Bot in its volume, each task starts a new conversation, a task's worktree is kept until the volume is deleted, and interface 3's `Delete` removes a Bot's records, not interface 2's session `DELETE`.

## Decision

1. **The Bot's home is its workspace's data volume.** The daemon names a Bot's workspace from the place, the Bot's identity and the attachment (interface 7's WS-1), so the data volume of a `Bot`-lifetime workspace is the Bot's own and is mounted into that workspace alone, at `/workspace`. It holds three kinds of things:
   - **The definition**, which the Bot reads and does not change unless its owner asks it to in a task (decision 4):
     - `SOUL.md`, the Bot's identity and way of working, and its instructions, at the home's root;
     - the harness's own settings and skills, in its configuration folder.
   - **The memory**, which the Bot writes during its tasks: `MEMORY.md` at the home's root, an index of one line per memory, and `memory/<topic>.md`, one file per topic.
   - **The records:**
     - `.claude`, the harness's `CLAUDE_CONFIG_DIR`: its sessions and transcripts beside the definition's settings and skills;
     - `.home`, the harness's `HOME`;
     - `repo`, the Bot's repository;
     - `tasks/<task-id>`, one worktree per task.

   The place's login store stays a host folder outside every volume, mounted read-only beside it at `/claude-login` (ADR 0058 decision 1). No Bot's workspace mounts another's volume or a writable folder of the place.
2. **Where the volume lives.**
   - **The container provider** keeps it as the engine's named volume `garam-<place>-<workspace>-data`, in the engine's own storage, which a stop and a start keep (interface 3's DATA-1) and `Delete` removes (LIFE-4).
   - **The mvmd provider**, when garam-bot#1450 item 5 links it, MUST keep the same: one data disk per workspace mounted at `/workspace` in that machine alone, kept across a stop and a start, removed by `Delete`. For a `claude-code` image it MUST give the machine the place's login store read-only at `/claude-login`, `CLAUDE_CODE_OAUTH_TOKEN_FILE` naming its token file, `CLAUDE_CONFIG_DIR` at `/workspace/.claude` and `HOME` at `/workspace/.home`, as the container provider does. The memory, the repository and the worktrees are the adapter's, made inside the workspace, so a provider does nothing more for them.
3. **Each task starts a new conversation in its own worktree, from its SOUL and its memory.** The adapter does it, in the workspace, where the session asks for it (decision 8):
   - It makes `/workspace/repo` the first time, a repository with one empty commit on `main`.
   - For each task it makes `/workspace/tasks/<task-id>`, a worktree on a new branch `task/<task-id>` from `main`, and runs the harness there. A task given again, after a restart, works in the worktree it already has.
   - The harness keeps a conversation for each working directory, so one in another worktree cannot be continued, and each task starts a new one. This changes today's behaviour, where a Bot's tasks continue one conversation.
   - At each conversation's start the adapter gives the harness `SOUL.md`, the instructions and `MEMORY.md`, each where it exists, and the path of `memory/`, where the Bot writes what it learns. For the `claude-code` harness it appends them to the system prompt, as it does `persona.instructions` today.
   - What carries from one task to the next is therefore its memory, its definition, and what it merges into `main` of `/workspace/repo`. Earlier tasks' transcripts stay in the configuration folder, and the model does not see them.
   - A later release may let a task name the repository its worktree is made from, codehub's among them. The worktree's path and branch stay as above; only the repository behind them changes. Nothing of it is built now.
4. **The definition is written by the place.** garam-bot#1450 item 2 supplies the definition's files from the Bot's declaration and writes them into the home when the place makes the volume and whenever the declaration's definition changes; until it is built a Bot has no `SOUL.md`, and `persona.instructions` stays its instructions. The Bot changes its definition only when its owner asks it to in a task; nothing in the workspace stops it, since the Bot runs with its harness's permissions bypassed and owns the volume, so this is a rule the adapter states to the Bot with the definition, not a boundary. A change of the declaration's definition overwrites the files it names.
5. **The memory is the Bot's records.** It is kept with the volume and removed with it (decision 7). The place owner reads it through the place: interface 12, release 0.5.0, adds `GET /daemon/v1alpha1/objects/Bot/{name}/memory`, which answers `MEMORY.md` and the names of the topic files, and `GET /daemon/v1alpha1/objects/Bot/{name}/memory/{topic}`, which answers one topic file. The daemon reads them with interface 3's `ReadFile` from the Bot's running workspace, and answers 409 `workspace_not_running` while it is not. It serves them to the uids its configuration names as the place owner's alone, and answers any other admitted peer 403 `memory_forbidden`, as ADR 0058 decision 5 serves the login. The app shows them later.
6. **Nothing removes a task's worktree before its volume goes.** A worktree outlives its task, uncommitted changes included, until the Bot's volume is deleted. Pruning is garam-bot#1469.
7. **What removes a Bot's home.**
   - Interface 3's `Delete` of the Bot's workspace removes its data volume, and the definition's copy, the memory and the records with it (LIFE-4). The daemon calls it when the Bot is gone, deleted or no longer assigned (garam-bot#1439, interface 7's "What the server deletes").
   - Interface 2's session `DELETE` (SES-3) removes nothing of the volume: a caller sends it on every change of the session's spec, so a home removed there would be lost on every reconnect.
8. **A fresh volume for each task is a lifetime, `Task`.** The existing `spec.workspaces[].template.lifetime` of a Bot takes a third value, `Task`: a new workspace, with a new data volume, for each task, deleted once the task ends. `Bot` stays the default the daemon serves; `Session` stays refused. Such a Bot keeps its definition, which the place writes into each new volume (decision 4), and starts every task with empty memory, no configuration folder of its own past the definition's, no repository and no transcript. Its task still works in `/workspace/tasks/<task-id>`, so the layout is one.
9. **The releases.**
   - **Interface 1, release 0.7.0,** adds `Task` to `Lifetime`.
   - **Interface 2, release 0.7.0,** adds an optional session member, `home`, which has the adapter work as decision 3 says: a worktree for each task, a new conversation for each, and the SOUL, the instructions and the memory given at its start. Its absence keeps release 0.6.0's single working directory and one conversation. A caller sends it to an adapter of release 0.7.0 or later, and `internal/bot` sends it always. The `claude-code` image gains `git`.
   - **Interface 7, release 0.7.0,** lets an acquire name its task, an optional `task` query parameter of WS-1. For a `Task` attachment the server requires it, names the workspace from the task as well, and deletes the attachment's workspace of any other task, since a Bot runs one task at a time (interface 2's TASK-1). The client still deletes nothing. A place that hears a task end, as the daemon does by interface 9, deletes that task's workspace then.
   - **Interface 12, release 0.5.0,** adds the memory's two read routes of decision 5.
10. **The order of garam-bot#1450's parts 2 and 4 stays.** Part 4 builds the home's layout, the worktrees, the memory and its read routes, and the `Task` lifetime, and needs nothing of part 2: the adapter gives the harness the definition's files where they exist. Part 2 then writes the definition into the layout this record fixes, into each new `Task` volume included, and needs no change of part 4.

Rejected:

- **A host folder under the daemon's state for each Bot's records**, as garam-bot#1450's item 4 first wrote. The daemon's account would own folders a workspace's uid writes, and the engine's volume already holds DATA-1 and LIFE-4.
- **A volume apart from the workspace's data volume.** A Bot has one workspace per attachment, named for the Bot, so a second volume would hold nothing the data volume does not, and would be one more object to delete.
- **The memory in the harness's own memory files under its configuration folder alone.** They are the harness's format, which another harness does not read and the place cannot name a path into for the owner; `MEMORY.md` and `memory/` are the Bot's, whatever its harness.
- **The definition mounted read-only from the place.** The owner could not have the Bot change its own SOUL, which sauce's direction allows, and a `Task` workspace would need a second mount for it.
- **One working tree for all of a Bot's tasks**, as today. One task's leftovers are the next one's input.
- **Keeping one conversation across tasks**, with `/workspace` as the harness's directory and the worktree only named in the prompt. Nothing keeps the harness inside the worktree, so the separation would be a request, not a structure; the memory carries what one task should give the next.
- **A task naming its repository now.** A task carries no repository today, and codehub is another lead's area; decision 3 leaves room for it.
- **Removing a worktree when its task ends.** Uncommitted work would be lost.
- **A new field for the fresh volume.** `lifetime` already says how long a template's workspace lives.
- **The adapter emptying the volume between tasks.** Whatever a task left outside the volume would stay, and the volume would not be new.
- **Interface 2's session `DELETE` removing the home.** See decision 7.

## Consequences

- No Bot reads or changes another Bot's definition, memory, settings, sessions or transcripts: each sits on a volume that only that Bot's workspace mounts.
- A Bot with an earlier task in its conversation no longer has it: what should carry over is in its memory or merged into `main`. A Bot's first task after the change starts a new conversation with an empty memory.
- The owner reads a Bot's memory only while its workspace runs.
- A Bot can change its own SOUL and instructions without its owner's request; only the next change of the declaration's definition undoes it.
- A Bot's volume grows with every task until pruning exists (garam-bot#1469), since worktrees are kept.
- A `Task` Bot pays for a new workspace on every task, an image start, a helper install and a new volume, and learns nothing from one task to the next.
- A `Task` workspace whose task never ends stays until the next acquire or until the Bot is gone.
- The `claude-code` image grows by `git`.
- The home is removed only with the Bot's workspace. Until garam-bot#1439 is built, a gone Bot's volume stays at the engine.
- The layout is the adapter's, so another harness's adapter makes the same memory, repository and worktrees in the same places.

## Signs the decision was wrong

- Owners merge into `main` by hand, or copy memory, to give one task's work to the next, or ask for one conversation across tasks.
- Bots change their SOUL without being asked, or memory grows past what a conversation's start can take.
- Owners need a stopped Bot's memory.
- Volumes fill disks before pruning exists.
- A Bot needs a home that outlives a change of its workspace's spec, which has the workspace deleted and made again.
- A `Task` Bot's per-task start is too slow to use.
- A provider cannot keep a data volume mounted in one workspace alone.
