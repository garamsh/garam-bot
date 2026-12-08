# ADR 0059: A Bot's home is a volume of its own, holding its definition, memory and records, and each task works in a git worktree inside it

> Status: accepted; amends ADR 0056's write path and its login at mvmd
> Date: 2026-12-08

## Context

sauce's bot structure keeps a Bot's definition and records outside its work environment (garam-bot#1450 item 4). ADR 0056 mounted one login folder read and write into every `claude-code` workspace, as the harness's `CLAUDE_CONFIG_DIR`, so every Bot's settings, sessions and transcripts shared one folder. ADR 0058 made that folder a read-only store of the owner's token and gave each Bot a writable `CLAUDE_CONFIG_DIR` of its own on its data volume, which garam-bot#1464 built. What it left open is what a task works in: today every task of a Bot runs in `/workspace` and continues one conversation of the harness, so one task's files and context are the next one's.

sauce decided the workspace unit on 2026-12-08, relayed by the COO:

- Each Bot gets one persistent volume holding its own Claude configuration folder: settings, sessions, transcripts. No other Bot's workspace mounts it.
- Each task gets a new git worktree made inside that volume, so tasks share no working tree while the Bot keeps its records across tasks.
- A security-sensitive Bot can declare an option in its spec to get a fresh volume for each task instead, keeping nothing between tasks. Persistent is the default.

sauce set a direction the same day: a garam Bot works like an Orca bot, with a SOUL of its own, its identity and way of working, and a memory of its own. The persistent volume is the Bot's home.

The lead settled the points those left open (garam-bot#1450 part 4): the worktree is made from one repository per Bot in its volume, each task starts a new conversation, a task's worktree is kept until the volume is deleted, interface 3's `Delete` removes a Bot's records and interface 2's session `DELETE` does not, the definition is written again at every task's start, the home survives a change of the Bot's egress, and at mvmd the login may reach a Machine as a read-only disk the token is copied onto.

## Decision

1. **The Bot's home is the data volume of its first attachment's workspace.** The Bot's process drives the workspace of `spec.workspaces[0]` alone, and the daemon serves it only where that attachment is a template of the `Bot` or `Task` lifetime. The daemon names the workspace from the place, the Bot's identity and the attachment (interface 7's WS-1), so its data volume is the Bot's own and is mounted into that workspace alone, at `/workspace`. A Bot with no such attachment has no home and no memory. The home holds three kinds of things:
   - **The definition**, which the place writes at every task's start (decision 4):
     - `SOUL.md`, the Bot's identity and way of working, and `INSTRUCTIONS.md`, at the home's root;
     - the harness's own settings and skills, in its configuration folder.
   - **The memory**, which the Bot writes during its tasks: `MEMORY.md` at the home's root, an index of one line per memory, and `memory/<topic>.md`, one file per topic.
   - **The records:**
     - `.claude`, the harness's `CLAUDE_CONFIG_DIR`: its sessions and transcripts beside the definition's settings and skills;
     - `.home`, the harness's `HOME`;
     - `repo`, the Bot's repository;
     - `tasks/<task-id>`, one worktree per task.

   The place's login store stays outside every volume, read-only in the workspace at `/claude-login` (ADR 0058 decision 1). No Bot's workspace mounts another's volume or a writable folder of the place.
2. **Where the volume lives.**
   - **The container provider** keeps it as the engine's named volume `garam-<place>-<workspace>-data`, in the engine's own storage, which a stop and a start keep (interface 3's DATA-1) and `Delete` removes (LIFE-4).
   - **The mvmd provider**, when garam-bot#1450 item 5 links it, MUST keep the same: one data disk per workspace, attached to that Machine alone and mounted at `/workspace`, kept across a stop and a start, removed by `Delete`. For a `claude-code` image it gives the Machine `CLAUDE_CONFIG_DIR` at `/workspace/.claude` and `HOME` at `/workspace/.home`, as the container provider does.
   - **The login at mvmd.** mvmd's runtime API attaches disks and shares no host folder, so the place's token reaches a Machine as a disk of its own, read-only, that the token is copied onto, mounted at `/claude-login`, with `CLAUDE_CODE_OAUTH_TOKEN_FILE` naming its token file. It is never the data disk. The daemon makes it again whenever the store's token changes, and a Machine takes the new one at its next start. ADR 0056's "copies it into no volume" yields to this disk alone.
   - The memory, the repository and the worktrees are the adapter's, made inside the workspace, so a provider does nothing more for them.
3. **The home survives a change of the Bot's egress.** A Bot's egress declaration selects which of the daemon's two container providers its workspace runs at, under a name of its own for each (ADR 0055). The daemon MUST carry the home's volume to the workspace at the other route, so that a change of `permissions.egress` changes the network and keeps the definition, the memory and the records.
   - **Not yet built (2026-12-08).** Today the daemon deletes the workspace under the other name with its data volume when the declaration changes (`dropOtherRoute`), so turning a Bot's network on or off loses its home. The implementation of this record closes it; where carrying the volume needs an operation interface 3 does not have, it comes in that interface's next release.
4. **The definition is written at every task's start, from the declaration.** The definition's content is carried in interface 2's `home` session member (decision 10). At each conversation's start the adapter writes it into the home, replacing a link at any of its paths rather than following it, and builds the system prompt from the session, not from the files on disk.
   - **What it replaces.** `SOUL.md` and `INSTRUCTIONS.md`, and every path the harness loads as its own configuration. For the `claude-code` harness these are `settings.json`, `CLAUDE.md`, `skills/`, `agents/` and `commands/` in its configuration folder, each replaced whole by the definition's, and empty where it names none. The harness's own state there, its sessions, transcripts and `.claude.json`, is not touched.
   - **A change of the definition goes through the declaration.** A Bot that changes its SOUL, its settings or its skills in a task keeps the change until the next task's start, and no longer. The owner changes the definition by changing the declaration. A Bot may propose a change in its result, for the owner to apply there.
   - garam-bot#1450 item 2 fills the member from the declaration's definition files. Until it is built, the member carries `persona.instructions` as `INSTRUCTIONS.md` and nothing else, and a Bot has no `SOUL.md`.
5. **Each task starts a new conversation in its own worktree, from its SOUL and its memory.** The adapter does it, in the workspace, where the session carries `home`:
   - It makes `/workspace/repo` the first time, a repository with one empty commit on `main`.
   - **The task's path and branch are its identifier.** For each task it makes `/workspace/tasks/<task-id>`, a worktree on a new branch `task/<task-id>` from `main`, and runs the harness there. Under `home` a task identifier is one that TASK-1 admits and that is also a safe path component and branch name: it does not begin with `.` or `-`, holds no `..`, and does not end in `.` or `.lock`. The adapter refuses any other with 400 `invalid`, and `internal/bot` rejects such a message before it gives it, as it rejects a message whose identifier TASK-1 does not admit.
   - **A task given again**, after a restart, works in the worktree it already has, and starts a new conversation there.
   - The harness keeps a conversation for each working directory, so one in another worktree cannot be continued, and each task starts a new one. This changes today's behaviour, where a Bot's tasks continue one conversation.
   - **At each conversation's start** the adapter gives the harness the session's SOUL and instructions, then `MEMORY.md` where it exists, and the path of `memory/`, where the Bot writes what it learns. It presents the memory as notes the Bot wrote itself, with less authority than the SOUL and the instructions. For the `claude-code` harness it appends them to the system prompt, as it does `persona.instructions` today.
   - What carries from one task to the next is its memory, its definition, and what it merges into `main` of `/workspace/repo`. Earlier tasks' transcripts stay in the configuration folder, and the model does not see them.
   - A later release may let a task name the repository its worktree is made from, codehub's among them. The worktree's path and branch stay as above; only the repository behind them changes. Nothing of it is built now.
6. **The memory is the Bot's records, and its owner reads it through the place.** It is kept with the volume and removed with it (decision 8). Interface 12, release 0.5.0, adds two routes:
   - `GET /daemon/v1alpha1/objects/Bot/{name}/memory` answers `MEMORY.md`, which indexes the topics;
   - `GET /daemon/v1alpha1/objects/Bot/{name}/memory/{topic}` answers `memory/{topic}`, where `{topic}` is one path component matching `[A-Za-z0-9_-][A-Za-z0-9._-]*\.md` that holds no `..`, and 400 `invalid` otherwise. Interface 3 lists no directory, so the routes list none: the index is how the owner finds a topic.

   **How the daemon reads.** It reads each file with interface 3's `ReadFile` from the Bot's home. Because the Bot owns the volume, the read MUST follow no link at any component of its path, as interface 7's FILE-1 writes, and MUST stop at 1 MiB; a file past it is answered 413 `memory_too_large`. `ReadFile` holds neither today, so interface 3's next release adds both, and the routes are served only over a provider that holds them.

   **What the routes answer otherwise.**
   - A Bot with no home: 404 `no_home`.
   - A Bot whose workspace is stopped or failed: 409 `workspace_stopped`, since `ReadFile` reads a running workspace alone.
   - A missing file: 404 `not_found`.

   **Who reads it.** The routes are served to the uids the daemon's configuration names as the login's owner, `--login-uid`, and any other admitted peer is answered 403 `memory_forbidden`, as ADR 0058 decision 5 serves the login. The boundary is the uid, not the program: a controller's connector is refused where it runs under a uid `--login-uid` does not name, and reaches the memory where it runs under one it does. The memory holds whatever the Bot saw, so serving it to a controller would relay what garam must not receive (ADR 0058 decision 5). The app shows it later.
7. **Nothing removes a task's worktree before its volume goes.** A worktree outlives its task, uncommitted changes included, until the Bot's volume is deleted. Pruning is garam-bot#1469.
8. **What removes a Bot's home.**
   - Interface 3's `Delete` of the Bot's workspace removes its data volume, and the definition's copy, the memory and the records with it (LIFE-4). The daemon calls it when the Bot is gone, deleted or no longer assigned (garam-bot#1439, interface 7's "What the server deletes").
   - Interface 2's session `DELETE` (SES-3) removes nothing of the volume: a caller sends it on every change of the session's spec, so a home removed there would be lost on every reconnect.
9. **A fresh volume for each task is a lifetime, `Task`.** The existing `spec.workspaces[].template.lifetime` of a Bot takes a third value, `Task`: a new workspace, with a new data volume, for each task, deleted once the task ends. `Bot` stays the default the daemon serves; `Session` stays refused. Such a Bot keeps its definition, which the adapter writes into each new volume from the session (decision 4), and starts every task with empty memory, no repository and no transcript. Its task still works in `/workspace/tasks/<task-id>`, so the layout is one.
10. **The releases.**
    - **Interface 1, release 0.7.0,** adds `Task` to `Lifetime`.
    - **Interface 2, release 0.7.0,** adds an optional session member, `home`, which carries the definition's content and has the adapter work as decisions 4 and 5 say: the definition written at each task's start, a worktree for each task, a new conversation for each, and the SOUL, the instructions and the memory given at its start. Under it, a task identifier that decision 5 refuses is answered 400 `invalid`, and a session spec that names `workingDir` too is answered 400 `invalid`. Its absence keeps release 0.6.0's single working directory and one conversation. A caller sends it to an adapter of release 0.7.0 or later, and `internal/bot` sends it always. The `claude-code` image gains `git`.
    - **Interface 3, its next release,** has `ReadFile` follow no link at any component of its path and take a bound past which it fails (decision 6), and gives the daemon what it needs to carry a home across a change of route where no existing operation does (decision 3).
    - **Interface 7, release 0.7.0,** lets an acquire name its task, an optional `task` query parameter of WS-1. For a `Task` attachment the server requires it, names the workspace from the task as well, and deletes the attachment's workspace of any other task, since a Bot runs one task at a time (interface 2's TASK-1). The client still deletes nothing. A place that hears a task end, as the daemon does by interface 9, deletes that task's workspace then.
    - **Interface 12, release 0.5.0,** adds the memory's two read routes of decision 6, served to `--login-uid`'s uids, with the refusals `no_home`, `workspace_stopped`, `memory_too_large` and `memory_forbidden`.
11. **The order of garam-bot#1450's parts 2 and 4 stays.** Part 4 builds the home's layout, the carrying of the definition in `home` and its writing at each task's start, the worktrees, the memory and its read routes, the `Task` lifetime and the home's survival of a change of egress, and needs nothing of part 2. Part 2 then fills `home`'s definition from the declaration's files, and needs no change of part 4.

Rejected:

- **A host folder under the daemon's state for each Bot's records**, as garam-bot#1450's item 4 first wrote. The daemon's account would own folders a workspace's uid writes, and the engine's volume already holds DATA-1 and LIFE-4.
- **A volume apart from the workspace's data volume.** A Bot has one workspace per attachment, named for the Bot, so a second volume would hold nothing the data volume does not, and would be one more object to delete.
- **The memory in the harness's own memory files under its configuration folder alone.** They are the harness's format, which another harness does not read and the place cannot name a path into for the owner; `MEMORY.md` and `memory/` are the Bot's, whatever its harness.
- **Writing the definition only when the declaration changes.** A Bot, or a prompt that turns it, could change its SOUL or add a hook to its settings, which the harness runs on every task, and keep it indefinitely.
- **The place writing the definition through interface 3's `WriteFile`.** It needs the workspace running, races a new `Task` workspace's first conversation, and fails where the Bot planted a link (FILE-3), leaving the changed definition in place.
- **The definition mounted read-only from the place.** A `Task` workspace would need a second mount for it, and an mvmd Machine a disk rebuilt on every change; carried in the session, it reaches both with nothing mounted.
- **One working tree for all of a Bot's tasks**, as today. One task's leftovers are the next one's input.
- **Keeping one conversation across tasks**, with `/workspace` as the harness's directory and the worktree only named in the prompt. Nothing keeps the harness inside the worktree, so the separation would be a request, not a structure; the memory carries what one task should give the next.
- **A task naming its repository now.** A task carries no repository today, and codehub is another lead's area; decision 5 leaves room for it.
- **Naming a task's worktree from a hash of its identifier.** Every identifier would be admitted, but the owner could not tell one task's worktree and branch from another's.
- **Removing a worktree when its task ends.** Uncommitted work would be lost.
- **A new field for the fresh volume.** `lifetime` already says how long a template's workspace lives.
- **The adapter emptying the volume between tasks.** Whatever a task left outside the volume would stay, and the volume would not be new.
- **Interface 2's session `DELETE` removing the home.** See decision 8.
- **Serving a Bot's memory to every admitted peer.** A controller's connector would relay to garam what the Bot saw, the owner's token among it where a prompt had the Bot copy it there.

## Consequences

- No Bot reads or changes another Bot's definition, memory, settings, sessions or transcripts: each sits on a volume that only that Bot's workspace mounts.
- A Bot with an earlier task in its conversation no longer has it: what should carry over is in its memory or merged into `main`. A Bot's first task after the change starts a new conversation with an empty memory.
- A restored definition does not make a Bot clean. A Bot, or a prompt that turns it, can still carry itself from one task to the next through:
  - `MEMORY.md` and `memory/`, which by design reach every task's system prompt, as notes with less authority than the SOUL; the owner's read of the memory is the check on it;
  - `/workspace/.home`, its shell's startup files and a `.gitconfig` naming `core.hooksPath`;
  - `/workspace/repo/.git/hooks`, which every worktree shares, so a hook planted in one task runs on the next task's commit;
  - what it merges into `main`, a `CLAUDE.md` of the repository among it.
- The owner changes a Bot's SOUL through the declaration alone; asked in a task, the Bot can only propose the change.
- The owner reads a Bot's memory only while its workspace runs. At the daemon an idle Bot's workspace runs too, since nothing stops it between tasks today.
- A Bot's transcripts hold whatever its harness printed, the owner's token among it where the Bot read the token file. That is the Bot's own act, not garam-bot copying the login, and the token is then in the Bot's home until the home is deleted.
- Some task identifiers that TASK-1 admits are rejected under `home`.
- A Bot's volume grows with every task until pruning exists (garam-bot#1469), since worktrees are kept.
- A `Task` Bot pays for a new workspace on every task, an image start, a helper install and a new volume, and learns nothing from one task to the next.
- A `Task` workspace whose task never ends stays until the next acquire or until the Bot is gone.
- At mvmd the owner's token is copied onto a disk of its own, which a Machine holds until its next start after the owner signs in again.
- The `claude-code` image grows by `git`.
- The home is removed only with the Bot's workspace. Until garam-bot#1439 is built, a gone Bot's volume stays at the engine.
- The layout is the adapter's, so another harness's adapter makes the same memory, repository and worktrees in the same places.

## Signs the decision was wrong

- Owners merge into `main` by hand, or copy memory, to give one task's work to the next, or ask for one conversation across tasks.
- Owners need a Bot to change its own SOUL without a change of the declaration.
- Memory grows past what a conversation's start can take, or Bots carry instructions to themselves through it that the owner does not catch.
- Once a WorkspaceClass's idle sleep is served (ADR 0050, garam-bot#1361), an idle Bot's memory becomes unreadable, and the read has to move to the provider, a read of a stopped workspace's volume.
- Real task identifiers are refused under `home`.
- Volumes fill disks before pruning exists.
- A Bot needs a home that outlives another change of its workspace's spec, which has the workspace deleted and made again.
- A `Task` Bot's per-task start is too slow to use.
- A provider cannot keep a data volume attached to one workspace alone, or carry it across a change of route.
