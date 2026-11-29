# ADR 0050: A Workspace is served on its own, without a Bot, and agent-sandbox is a provider of interface 3, not its kind

> Status: accepted
> Date: 2026-11-29

A record states one current decision and is kept current: update the body when the decision evolves; delete the record when the decision stops carrying meaning. A number is never reused or changed: a record keeps its number and file name, and a deleted record's number stays unused and is listed in the index as removed (`README.md` §Rules 3). History lives in git, not in the log.

## Context

sauce asked whether a workspace should be a resource declared on its own, without a bot, and whether to align it with `kubernetes-sigs/agent-sandbox` (`garamsh/discussions` discussion 6, comment 19996127, item 2). Comment 19993730 sets the bar: products usable without garam, with versioned interfaces and conformance suites.

What exists, at garam-bot `80decc0fe038963f133da7f9567839242ce1f50c`:

- **Interface 1 declares a Workspace already, and nothing serves it.**
  - **The kind.** A Workspace is "one workspace that outlives a session, made from a WorkspaceClass and attached to bots by reference" (`api/declaration/v1alpha1/README.md` SCH-1). Its spec is `class` alone, and it has a status subresource with no condition defined: "Workspace conditions" is an open question.
  - **How a Bot attaches.** By `ref` to a Workspace, `Exclusive` or `SharedRead`, or by `template`, a workspace for that Bot alone with the lifetime `Session` or `Bot`. WS-1 allows one `Exclusive` holder.
  - **The class.** A WorkspaceClass names its `provider` and the resources, and `idle.sleepAfter` is "how long a workspace runs no session before it sleeps" (`workspace_class.go`). "Handover" and "Provider parameters" are open questions.
- **Only a Bot's own workspace is made.**
  - **What the server serves.** Interface 7's server serves a `template` attachment with the `Bot` lifetime. "A `ref` to a Workspace object, `SharedRead` access and the `Session` lifetime are refused" (`api/workspace-access/v1alpha1/README.md`, open questions; `operator/internal/workspaceaccess/kube/kube.go:121`).
  - **Names and deletion.** A workspace is named `w<release>-<bot>`, and a sweep deletes it 10 minutes after its Bot is gone (`operator/docs/architecture/connector.md` §Bots' workspaces).
  - **No reconciler.** No program reconciles Workspace objects.
- **Interface 3**, `api/workspace/v1alpha1/`, is the Go driver `Provider`: create, get, list, start, stop, delete, exec, files, dial and snapshot (ADR 0034).
  - **Its implementations.** `workspacefake`, the Pod provider and the naru Machine provider are built, and the container and mvmd providers are to build.
  - **What it keeps out.** Its `Spec` carries no secret, and the image comes from the place's configuration, never a declaration (IMG-1).
  - **Its guarantees.** One data volume at `/workspace` is what survives (DATA-1), and egress is denied but for its rules (NET-1).
- **A bot's process may not reach into a workspace.** It may acquire, write under `/run/garam-bot/`, dial 7700 and obtain its tokens, with no exec, no read and no delete (ADR 0043).
- **agent-sandbox** (`kubernetes-sigs/agent-sandbox` at `bc731ac9751bcf5cf204ffa611cdc14916f85330`, 2026-11-28; release v1.0.12, 2026-11-20; first v1.0.0, 2026-08-28; read 2026-11-29). It is a SIG Apps controller for "isolated, stateful, singleton workloads" on Kubernetes, and "delegates low-level container isolation to secure Sandbox Runtimes (like gVisor or Kata Containers)" through a Pod's `RuntimeClass` (`README.md`).
  - **`Sandbox`, `agents.x-k8s.io/v1beta1`** (`api/v1beta1/sandbox_types.go`).
    - **Its spec.** A `podTemplate`, which is a whole `PodSpec`, and `volumeClaimTemplates`. An optional headless `service`, a `failedPodPolicy`, a `shutdownTime` with a `shutdownPolicy` of `Delete` or `Retain`, and an `operatingMode` of `Running` or `Suspended`.
    - **Its status.** The conditions `Ready`, `Suspended`, `PodScheduled` and `Finished`, `podIPs` and `serviceFQDN`. The Pod's name is in the annotation `agents.x-k8s.io/pod-name`.
    - **Suspension.** "Suspend / Resume (PVC-based)" is completed: the Pod goes and the claim stays (`roadmap.md`).
  - **The extensions, `extensions.agents.x-k8s.io/v1beta1`** (`extensions/api/v1beta1/`).
    - **`SandboxTemplate`** is a `podTemplate` with a `networkPolicy`.
    - **`SandboxWarmPool`** keeps `replicas` Sandboxes of a template ready.
    - **`SandboxClaim`** takes one from a `warmPoolRef`, with `env` and `volumeClaimTemplates` added and a lifecycle of its own.
  - **sandboxd** runs in a sandbox Pod (`packages/sandboxd/USER_GUIDE.md`, KEP-539.2).
    - **What it serves.** A process service by gRPC on 9090 and a filesystem service by REST on 8080, with a token of its own.
    - **Its clients.** The Go and Python SDKs speak to it, and the Sandbox Router proxies them into the cluster.
  - **Its API is still `v1beta1`** across its v1.0 releases.

Options considered:

- **What a Workspace is.**
  - **An object a Bot names, served only through a Bot.** That is what runs today. A Workspace then means nothing until a Bot holds it, and its data dies with whichever Bot made it.
  - **A resource served on its own.** It is made when declared, kept and put to sleep with no Bot, and attached by a Bot that names it. Its data then outlives every Bot that holds it, as a PersistentVolumeClaim's outlives its Pods.
  - **A sandbox that people use directly,** with exec and files served to whoever declared it. That is a second product, a developer sandbox. It needs an authenticated person-facing surface that no interface has, and ADR 0043 keeps exec away from bots' processes for a reason that holds for people at the place too.
- **How to align with agent-sandbox.**
  - **Adopt `Sandbox` as interface 1's workspace kind.** It is Kubernetes-only, while interface 1 is read from a file at a PC and a naru host too (ADR 0032). It carries a whole `PodSpec`, so a declaration would name an image and could name a secret, against IMG-1 and SEC-1. It has no egress rules of its own, and it stays `v1beta1`.
  - **Map `Workspace` onto `Sandbox` in the declaration.** That keeps two kinds for one thing and binds interface 1's fields to another project's beta.
  - **A provider of interface 3 that makes a Sandbox for each workspace.** It reaches agent-sandbox's controller, its runtime classes and its suspension where a cluster runs it, and leaves interface 1 and interface 3 as they are.
  - **sandboxd as interface 2 or 3's surface.** Interface 3 is a driver the place links, not a protocol in the workspace. Interface 2 carries AUTH-1, MODEL-1 and TOOL-1, which sandboxd's exec and files do not.
  - **None.** agent-sandbox is SIG Apps' and widely adopted, and a cluster that runs it holds its policies, runtime classes and quotas on Sandboxes. A garam-bot that ignores it asks that cluster for a second path.

## Decision

1. **A Workspace is served on its own: its place makes it when it is admitted, and keeps it until it is deleted, whether or not a Bot holds it.**
   - **Who serves it.** At a cluster, the connector reconciles the Workspaces of its claimed namespaces, as it serves interface 7. At a PC and a naru host, the daemon does it for its namespace, from the declaration feed or from files.
   - **How it is made.** From its WorkspaceClass, through interface 3, in the workspace namespace. It is named `w<release>-<workspace>`, hashes of the release and of the Workspace's namespace, name and UID, so it never shares a name with a Bot's `template` workspace. Its labels name the release and the Workspace.
   - **No session, no run.** A Workspace that no Bot holds runs no session, so its class's `idle.sleepAfter` stops it after that long, and one without `idle` keeps running. Its data is under `/workspace` alone (DATA-1).
   - **Deletion.** Deleting the Workspace deletes its workspace and its data. The sweep deletes it 10 minutes after a live read of the Workspace answers NotFound or another UID, as it does a Bot's. A Bot's deletion never deletes a Workspace's workspace.

2. **A Workspace has a condition `Ready`, in a release of interface 1** after release 0.3.0, which resolves the open question "Workspace conditions".
   - **`True`, with reason `Running`,** while its workspace runs.
   - **`False`,** with one of these reasons:
     - `Pending`: being made, started or restored;
     - `Asleep`: stopped by `idle.sleepAfter`;
     - `ClassNotFound`: the WorkspaceClass does not exist;
     - `ProviderUnavailable`: the place serves no provider of that name;
     - `Failed`: the provider answers it failed, with its reason as the message.

   Its `observedGeneration` is the spec's. A reader that does not know a reason acts on the status alone (VER-2). What serves a Workspace writes it, so the connector's Role gains `get` on Workspaces and `patch` on their status.

3. **A Bot attaches a Workspace by `ref` with `Exclusive` access, in a release of interface 7.**
   - **Acquiring it.** Acquire answers the Workspace's workspace to its holder under WS-1, and starts it where it sleeps.
   - **What the holder may do.** The same as with a `template` workspace: no exec, no read, no delete.
   - **A missing or unready Workspace.** A `ref` to one that does not exist, is not `Ready` or is held by an earlier Bot is answered as waiting. The Bot's `Available` condition is `False` with `WaitingForWorkspace`, and the Bot's message says why.
   - **What stays refused.** `SharedRead` stays refused, since interface 3 has no read of one workspace's volume from another, and ISO-1 forbids one. So does the `Session` lifetime. Each stays an open question of interface 7.

4. **Handover is the release of one holder and the reference of the next.** A Workspace whose `Exclusive` holder changes, by the holder's deletion or by its attachment being removed, is stopped and started again before the next holder acquires it. So no process of the earlier session survives in it, and the next holder writes its own tokens. This resolves interface 1's open question "Handover".

5. **Standalone use is a Workspace declared at its place, with no garam.** It is `kubectl apply` at a cluster with the connector's chart, and a file at a PC or a naru host with the daemon. Using it means attaching it to a Bot that place runs. A person's exec or files in a Workspace are not served by this decision, and a person-facing surface is an open question of interface 1. A program that wants a workspace without a Bot links interface 3, which is a library of its own (ADR 0034).

6. **agent-sandbox is a provider of interface 3, `agent-sandbox`, in `pkg/sandboxworkspace/`, not interface 1's kind.** A WorkspaceClass names it by `spec.provider` like any other.

   | Interface 3 | agent-sandbox `v1beta1` |
   |---|---|
   | One workspace is | a core `Sandbox` in the workspace namespace, with one volume claim template of `DiskBytes` mounted at `/workspace` and no `service` |
   | The Pod | made from `Spec`: the image, resources, env and ports, with the runtime class the place's configuration names, never the declaration (IMG-1) |
   | `Create`, `Delete` | create the Sandbox; delete it with its claim |
   | `Stop`, `Start` | `operatingMode` `Suspended` and `Running`, which keeps the claim |
   | Phases | `Ready` `True` is running; `Suspended` `True` is stopped; `Finished` `True` is failed; otherwise pending |
   | `Exec`, files, `Dial` | the Pod provider's: the `exec` subresource with its file helper, and `portforward`, on the Pod the annotation names. sandboxd is not used |
   | `Egress` | a NetworkPolicy of `ipBlock` rules, as the Pod provider's |
   | `Labels` | the Sandbox's, its Pod's and its claim's |
   | `Snapshot` | a VolumeSnapshot of the claim, where the cluster serves the API |

   - **What it leaves out.** `shutdownTime` is never set, since a Workspace lives until it is deleted. The extensions are not used in its first version, warm pools included.
   - **Where it runs.** At a cluster that runs agent-sandbox, whose CRDs and controller the cluster's operator installs, not the connector's chart. The connector's Role gains `sandboxes.agents.x-k8s.io` where the provider is on.
   - **Its suite.** It passes interface 3's suite on kind with agent-sandbox installed, outside `make ci`, as the Pod provider does. It follows agent-sandbox's releases and moves to its `v1` API when there is one.

7. **Implementation:**
   - **garam-bot#1361:** the Workspace reconciler and its sweep, the `Ready` condition, the `ref` attachment and handover, at the cluster connector, with its operator ADR. The daemon's side is 5.4's.
   - **garam-bot#1362:** the agent-sandbox provider.

## Consequences

- A Workspace means something without a Bot. Its data outlives every Bot that holds it, and one Bot after another can work in it.
- Deleting a Workspace a Bot still holds deletes its data 10 minutes later, and the Bot waits for a workspace. Nothing protects a held Workspace from its deletion, as `kubernetes.io/pvc-protection` protects a claim in use.
- A cluster that runs agent-sandbox sees each garam-bot workspace as a Sandbox, under its runtime classes and its policies, and a gVisor or Kata runtime is the place's choice of configuration.
- A cluster without agent-sandbox loses nothing, since the Pod provider stays.
- garam-bot takes a dependency on agent-sandbox's `v1beta1` API in one provider, and follows its releases there alone.
- Interface 1 keeps its own kinds, so a Workspace is read the same from a file and from an API server, and a Sandbox's fields never become a declaration's.

## Signs the decision was wrong

- Users ask to open a shell or read files in a Workspace with no Bot, so the developer sandbox was the product and a person-facing surface is needed.
- Workspaces are deleted with their Bots still holding them, often enough that a finalizer protecting a held Workspace is needed.
- Bots need to read a shared Workspace beside their own, so `SharedRead` needs a read of one workspace from another, and interface 3 needs an operation for it.
- Clusters that run agent-sandbox want warm pools for garam-bot's workspaces, so the provider should claim from a `SandboxWarmPool` rather than create.
- agent-sandbox's `Sandbox` takes egress, files and snapshots of its own, so the provider's borrowing of the Pod provider's code costs more than using them.
- agent-sandbox's API changes in ways a provider cannot follow without a new version of interface 3.
