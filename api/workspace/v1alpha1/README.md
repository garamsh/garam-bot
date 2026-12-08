# Workspace provider v1alpha1

The normative specification of garam-bot's interface 3, the workspace provider, at version `v1alpha1`: the `Provider` a program at an execution place drives to make a workspace, run it, reach into it, snapshot it and delete it. The key words MUST, MUST NOT, SHOULD and MAY are used as RFC 2119 defines them. The conformance tests are `conformance.md` beside this file.

## Contents
- Scope and implementations
- Workspaces and names
- Lifecycle
- Guest access
- Network
- Snapshots
- Errors
- The wire
- Mapping onto naru's Machine API
- Mapping onto the other implementations
- Versioning and compatibility
- Open questions

## Scope and implementations

A workspace is where a bot's agent runs and keeps its files: interface 2's adapter runs inside it, and the bot's process runs outside it (ADR 0031). A workspace provider makes workspaces of one kind. The caller is the program that runs bots at an execution place: the cluster connector, the PC daemon or the naru-host connector (`docs/architecture/bot-system.md`, garam-bot#1208). garam never calls a provider. A WorkspaceClass of interface 1 names its provider by `spec.provider`.

The interface is the Go interface `Provider` in this package, a driver API: an implementation is a Go package that the caller links, and it reaches its backend however that backend is reached. From release 0.6.0 it is also a wire, §The wire: an implementation in any language is a program the caller reaches on a Unix socket, and every requirement below binds it as it binds a linked one (ADR 0052). `workspacewire/` holds its `.proto` file, the generated stubs, the caller's adapter and the provider's. The types in this package are the schema, and `workspace.go` holds the rules every implementation applies (`ParseName`, `Spec.Check`, `SameSpec`).

| Implementation | Backend | Places | State |
|---|---|---|---|
| `workspacefake` | memory | the conformance suite | the reference implementation, built, passing the suite |
| naru Machine | naru's Machine API `machines/v1alpha1` | a naru host | first production implementation; built (`pkg/naruworkspace`), passing the suite against naru's `machineapifake`; the run against orch is pending |
| Pod | the Kubernetes API | a cluster | built (`pkg/podworkspace`), passing the suite against a kind cluster |
| container | a container engine's API: Docker or Podman, or Apple's container framework | a Linux PC, a Mac | built for Docker and Podman on Linux (`pkg/containerworkspace`), passing the suite against Docker's engine; Apple's container framework is to build (garam-bot#1263) |
| mvmd | mvmd's runtime API `v1alpha2` | a Linux PC | built (`pkg/mvmdworkspace`), passing the suite against an in-memory stand-in for mvmd; `WriteFile` answers `ErrUnsupported` until mvmd releases a write that follows no link (mvmd#854), and the run against a real mvmd is pending (garam-bot#1233) |
| agent-sandbox | `kubernetes-sigs/agent-sandbox`'s `Sandbox`, `agents.x-k8s.io/v1beta1` | a cluster that runs agent-sandbox | to build (`pkg/sandboxworkspace`, garam-bot#1362); its mapping is ADR 0050 decision 6 |

The first two implementations the suite runs against are `workspacefake` and the naru Machine provider. The suite drives each through `Provider` alone.

What this interface does not carry:

- **No secret.** `Spec` has no field for one. The only credentials in a workspace are the short-lived token files interface 2 names, which the caller writes with `WriteFile` and rewrites before they expire.
- **No image choice.** `Spec.Image` comes from the execution place's configuration. Interface 1 names no image (its IMG-1).
- **No placement.** A provider decides where a workspace runs inside its backend. The caller names a provider, never a host.

## Workspaces and names

- **NAME-1.** A workspace and a snapshot are named by the caller, with a DNS label of at most 63 characters (`ParseName`). An implementation MUST refuse any other name with `ErrInvalid`. Names are the caller's own: an implementation MUST answer a name another caller holds as `ErrNotFound`.
- **SPEC-1.** An implementation MUST refuse with `ErrInvalid` a spec that `Spec.Check` refuses: an image that is not `repository@sha256:<digest>`, a resource that is zero, port 0 or a repeated port, an env name that is empty or holds `=`, a label that LABEL-1's form refuses, or an egress rule that is malformed or whose prefix is not in canonical form. `Spec.Check` refuses at least what naru's Machine API refuses of the fields it maps to, so no spec it takes is refused there.
- `Resources.CPU` is whole CPUs. A caller rounds a WorkspaceClass's `cpu` up to whole CPUs before it creates, so every field of a spec reaches the backend as the caller wrote it.
- A workspace has one data volume of `Resources.DiskBytes`, mounted at `DataPath`, `/workspace`. What survives a stop, a start, a move inside the backend and a restore is what is under it, and nothing else is promised to (DATA-1).

## Lifecycle

- **LIFE-1.** `Create` is idempotent by name: a name that holds a spec `SameSpec` takes as equal answers that workspace with `created` false, and a name that holds another spec MUST be refused with `ErrConflict`. A spec is never changed in place: a resize is a delete and a create.
- **LIFE-2.** A workspace `Create` made reaches `PhaseRunning` unless it fails, and `Get` and `List` answer it. `List` is ordered by name. A read answers the spec as created, except that it MUST answer each `Env` value as `Redacted`, `<set>`: no read returns a value a caller put in.
- **LABEL-1.** An implementation that reports `Capabilities.Labels` keeps a spec's `Labels` and answers them, as written, in every read: `Get`, `List`, and the answer of `Create`. `SameSpec` compares them, so a `Create` of a name under other labels is `ErrConflict`. One that cannot keep them reports `Capabilities.Labels` false, and MUST refuse a spec carrying any label with `ErrUnsupported`, never run it and drop them.
  - **The form.** A key is a Kubernetes label key: a name of at most 63 characters, `[A-Za-z0-9]` at both ends and `-`, `_` or `.` between, optionally behind a DNS subdomain prefix of at most 253 characters and a `/`. A value is such a name or empty. `Spec.Check` refuses any other with `ErrInvalid` (SPEC-1).
  - **What they are for.** A caller marks each workspace with who owns it, so that it can tell its own from another's without a record of its own. Labels hold no secret, and a read never redacts them.
- **LIFE-3.** `Stop` and `Start` set the desired state and are idempotent, and the workspace reaches `PhaseStopped` and `PhaseRunning`. `Stop` gives the workspace `grace` to stop before it is ended.
- **LIFE-4.** `Delete` is idempotent. It deletes the workspace and its data volume and keeps its snapshots. Once the backend has let go of the workspace, `Get` MUST answer `ErrNotFound` and the name MUST take a new `Create`. Until then a `Create` of the name MAY answer `ErrDeleting`.
- **LIFE-5.** A call that names a workspace or a snapshot the caller does not have MUST answer `ErrNotFound`.
- The phases are `pending` (recorded and not yet running: being placed, started, restored or moved), `running`, `stopping`, `stopped`, `failed` and `unknown`. `Status.Reason` says why a workspace is pending, failed or unknown.
- **DATA-1.** What is written under `DataPath` MUST read back the same after a stop and a start.

## Guest access

- **RUN-1.** `Exec`, `ReadFile`, `WriteFile` and `Dial` reach a running workspace only. An implementation MUST answer each with `ErrNotRunning` for a workspace that is not running.
- **EXEC-1.** `Exec` runs `Command[0]` with the rest as arguments, not through a shell, and returns its exit code, stdout and stderr whole. A command that exits non-zero is a result, not an error. A `Timeout` above zero bounds the run.
- **EXEC-2.** An implementation that reports `Capabilities.Stdin` gives the command `Stdin` as its input. One that cannot reports `Capabilities.Stdin` false, and MUST refuse an `Exec` with a non-empty `Stdin` with `ErrUnsupported`, never run the command without it. A caller with input for such an implementation writes it with `WriteFile` and names the file in the command.
- **FILE-1.** `WriteFile` replaces the file at a path with its content, whole, and `ReadFile` returns it whole. An implementation MUST refuse with `ErrInvalid` a path `CheckPath` refuses: one that is not absolute and clean, is `/`, or is under `/proc`, `/sys` or `/dev`.
- **FILE-2.** A read of a path that holds no file MUST answer `ErrFileNotFound`.
- **FILE-3.** `WriteFile` MUST NOT follow a symbolic link at any component of its path, since code in the workspace can plant one where the caller writes.
  - **At the final component**, it replaces the link, never the file the link names.
  - **At any other component**, it writes nothing, and answers `ErrInvalid`.
- **FILE-4.** `WriteFile` creates each directory of its path that does not exist, below the path's first existing directory, and writes the file in it. A caller need not make the directories it writes into.
  - **No link is followed** to create or to enter a directory (FILE-3), and a component that exists and is no directory is refused, with nothing written.
  - **Nothing is created outside the workspace.** A directory is made only on the path the caller named, inside the workspace's own file system, never on the node or in another workspace (ISO-1).
  - **A directory it creates** is readable and writable by its owner alone (mode 0700), and its owner is the user the implementation writes files as.
- **ISO-1.** A workspace MUST NOT see another workspace's files, whichever caller holds the other.
- **DIAL-1.** `Dial` opens a connection to one of the spec's `Ports` in the workspace, carried as the implementation reaches its backend. An implementation MUST refuse a port the spec does not name with `ErrInvalid`. Interface 2's adapter listens on such a port, and the caller speaks to it through `Dial`.
- **`Dial` is not an authentication.** A backend may serve a port to more than its caller: naru-proxy serves a Machine's services to whoever reaches it (naru `docs/architecture/proxy.md`). So the listener behind every port MUST authenticate each connection itself, as interface 2's AUTH-1 does with a token that lives at most an hour.

## Network

- **NET-1.** A workspace MUST NOT send anything that its spec's `Egress` rules do not allow. With no rule, it sends nothing out, unless it was made while the implementation reports `Capabilities.PublicNetwork` (release 0.7.0): then the workspace reaches public addresses, and it MUST NOT reach any private address (RFC 1918, `fc00::/7`, `100.64.0.0/10`), any link-local address (`169.254.0.0/16`, the cloud metadata address among them, and `fe80::/10`), any loopback address but its own, or any address of its host. An implementation reports it only where the place's operator turned it on, which is how a caller learns that they did; off, which is the default, a rule-less workspace sends nothing out. A spec with rules is held to its rules whatever the capability. An implementation that cannot enforce rules reports `Capabilities.Egress` false, and MUST then refuse a spec carrying any rule with `ErrUnsupported`, never run it with wider egress.
- What reaches a workspace is a connection to one of its spec's `Ports`, and nothing else.
- The rules are prefixes, not host names: the caller resolves what a bot's `permissions.egress` names, the model gateway and the tool endpoints of interface 2, and writes their addresses as rules.
- **The place's own services are reached by egress too.** A workspace reaches the bot's tool proxy and the model gateway only through an egress rule to their address. So the place runs them where its workspaces can reach them. A naru host drops every connection from a Machine to the host's own addresses (naru `docs/architecture/host.md`, its Networks entry: "The input chain drops and counts a new connection from a tap … to any address of the host"), so for naru Machines they run off the host: in the cluster whose connector drives the Machines.

## Snapshots

- **SNAP-1.** `Snapshot` takes the data volume of one workspace, consistent when taken stopped and crash-consistent when taken running. It is idempotent by name: the same workspace answers that snapshot with `created` false, and a name holding a snapshot of another workspace MUST be refused with `ErrConflict`. A snapshot reaches `SnapshotReady` unless it fails.
- **SNAP-2.** A `Create` with `FromSnapshot` makes the data volume from the snapshot, which outlives the workspace it was taken of until `DeleteSnapshot`. A snapshot the caller does not have MUST be refused with `ErrSnapshotNotFound`. The spec's `DiskBytes` MUST equal the snapshot's, which `Snapshot.DiskBytes` answers, and another size MUST be refused with `ErrInvalid`.
- **SNAP-3.** An implementation that offers no snapshot reports `Capabilities.Snapshot` false, and MUST answer `Snapshot` and a `Create` with `FromSnapshot` with `ErrUnsupported`.
- A snapshot holds no memory. A WorkspaceClass's `idle.sleepAfter` is served by `Stop` and `Start`, not by a memory snapshot.

## Errors

Every refusal is one of the sentinels in `errors.go`, wrapped with `%w`, read with `errors.Is`. An implementation translates its backend's errors into them before it returns, and returns any other failure as an error none of them matches. A caller treats such an error as a failure of the backend and retries with backoff.

## The wire

How a caller reaches an implementation that it does not link (ADR 0052, release 0.6.0). Every other section binds an implementation reached this way as written; this section adds only how the calls travel.

- **WIRE-1. The transport.** The wire is the gRPC service `garam.workspace.v1alpha1.Provider`, on a Unix domain socket, in plaintext.
  - **The endpoint** is `unix://<absolute path>`, the path ending in `.sock`. The caller is configured with it and with the provider's name, which a WorkspaceClass's `spec.provider` selects. It is a DNS label and none of the names of the providers the caller links.
  - **Who starts the provider.** The caller never launches it, and watches no directory for one. The place's operator runs it and names its endpoint.
  - **No TCP.** `v1alpha1` defines no other transport. A provider whose backend is remote proxies to it from the place.
- **WIRE-2. Who may connect.** Only the caller's account and the provider's.
  - **The socket.** A provider MUST make its socket with mode 0600 or 0660, in a directory no other account may write to or enter. It MAY also check the peer's credentials and refuse others.
  - **One caller per endpoint.** A provider serves each endpoint to one caller, so every name on it is that caller's (NAME-1, LIFE-5).
  - **The socket is the authorization.** Whoever connects can make, exec in, read and delete every workspace on that endpoint, and receives the token files the caller writes. A place installs a provider as it would install code it links.
- **WIRE-3. `Info`.** Besides one RPC per method of `Provider`, the service has `Info`, which answers the provider's name, its `SpecRelease` and its own version, free text. The caller calls it when it connects, and MUST hold a provider whose name is not the one it is configured with unavailable. It compares the release on major and minor alone, and decides what it calls by `Capabilities`.
- **WIRE-4. Values.** Each message carries the Go type's fields as written.
  - **Strings.** A phase, a snapshot phase and a protocol are their strings, so a value a later release adds passes through, and VER-2 holds for it at the caller.
  - **Durations** are `google.protobuf.Duration`.
  - **Ports** are `uint32`. A provider MUST refuse a value above 65535 with `invalid`.
  - **A prefix** is its canonical text. One that does not parse is refused with `invalid`.
  - **Names are not parsed on the way.** A name reaches the implementation as the caller sent it, so NAME-1 refuses it there.
- **WIRE-5. Data in chunks.** File content, an `Exec`'s `Stdin`, `Stdout` and `Stderr` travel in chunks of at most 1 MiB, and `List` answers one workspace per message, so no message nears gRPC's default bound of 4 MiB.
  - **The whole is what counts.** An implementation acts on the whole: `WriteFile` writes once its last chunk has arrived, and a stream cut before its end writes nothing. An `Exec` runs once its last `Stdin` chunk has arrived.
  - **FILE-1 and EXEC-1 are unchanged.** A caller reads a file and an `Exec`'s output whole, as a linked implementation answers them.
- **WIRE-6. `Dial`.** `Dial` is a bidirectional stream.
  - **Opening.** The caller's first message names the workspace and the port. The provider answers that the connection is open before any byte flows, or ends the stream with its refusal: DIAL-1's `invalid`, RUN-1's `not-running`.
  - **Its life.** The bytes of the connection then flow both ways in chunks of at most 1 MiB, until either side ends the stream, which closes the connection. The context of the call that opened it bounds the opening, not the connection.
- **WIRE-7. Refusals.** A refusal is a gRPC status carrying a `google.rpc.ErrorInfo` of the domain `workspace.garam.sh`, whose `reason` names the sentinel.
  - **The caller maps the reason, never the code alone.** A status with no `ErrorInfo` of the domain, or with a reason it does not know, is a failure matching no sentinel, retried with backoff as §Errors requires.
  - **The code** follows the reason, for a generic client:

    | Sentinel | `reason` | Code |
    |---|---|---|
    | `ErrInvalid` | `invalid` | `INVALID_ARGUMENT` |
    | `ErrNotFound` | `not-found` | `NOT_FOUND` |
    | `ErrSnapshotNotFound` | `snapshot-not-found` | `NOT_FOUND` |
    | `ErrConflict` | `conflict` | `ALREADY_EXISTS` |
    | `ErrDeleting` | `deleting` | `FAILED_PRECONDITION` |
    | `ErrNotRunning` | `not-running` | `FAILED_PRECONDITION` |
    | `ErrFileNotFound` | `file-not-found` | `NOT_FOUND` |
    | `ErrUnsupported` | `unsupported` | `UNIMPLEMENTED` |

  - **Deadlines and cancellation are gRPC's.** A call's deadline is its context's, and a call the caller cancels is cancelled at the implementation.
- **WIRE-8. State outlives the process.** A workspace or a snapshot made before the provider's process restarts MUST be answered after it, since the caller cannot tell that it restarted: a provider's state is its backend's. `workspacefake`, the reference, keeps its state in memory and holds it for its own life only.

## Mapping onto naru's Machine API

The naru Machine provider is a client of `machines/v1alpha1` (`garamsh/naru` `lib/machineapi` at `fd356f26c62aa97bec8eab3252d46966a24cca87`, `docs/architecture/machines.md` §The API), linked by the program that runs bots at the place, the cluster connector first. It holds a `caller` certificate that it gets by registering once with a one-time token and a key it makes on site, and renews itself (`garamsh/naru#409`). One workspace is one Machine, named by the workspace's name.

- **Idempotency is naru's.** Every field of a spec reaches the Machine API as written (`cpu` is whole CPUs on both sides), so naru's create comparison is `SameSpec`'s, and the provider compares nothing itself.
- **A read is the provider's own record.** naru answers env values as `<set>` and file content not at all, so the provider answers `Get` from the spec as naru's read answers it, which is the spec it created with, its env redacted as LIFE-2 requires, and naru's status. It lists the Machines when it starts, so a restart keeps the record.
- **Status is followed, not polled.** naru's `machines.md` §The first user has a use "follow `GET .../events` for status, not polling". The provider follows the event log itself and answers `Get` and `List` from what it learned, listing again on `cursor-expired`. naru's `GET .../events` answers at once, holding nothing open, so the provider asks again a second after a page that held no event. A caller's `Get` reaches no naru call.
- **`Dial` goes through naru-proxy** (naru `docs/architecture/proxy.md`), which serves a service to whoever reaches it. The adapter's own token (interface 2's AUTH-1) is what refuses anyone else. A proxy route open to the Machine's caller alone is an addition naru may make.

| Provider | Machine API |
|---|---|
| `Create(name, spec)` | `PUT .../machines/{name}`, `state` running. 201 is created, 200 is the same spec, 409 `conflict` is `ErrConflict`, 409 `deleting` is `ErrDeleting` |
| `spec.Image` | `image`, the same digest reference |
| `spec.Resources.CPU` | `cpu` |
| `spec.Resources.MemoryBytes` | `memoryBytes` |
| `spec.Resources.DiskBytes` | one volume `{name: workspace, sizeBytes, mountPath: /workspace}`. `rootDiskBytes` is the provider's configuration |
| `spec.Env` | `env`. A read answers each value as `<set>` |
| `spec.Ports` | `services`, one `tcp` service per port, named `p<port>` |
| `spec.Egress` | `networkPolicy.egress`, one rule each: `prefix` in canonical form, `protocol` and `ports`. `Capabilities.Egress` is true |
| `spec.FromSnapshot` | `fromSnapshot.snapshot`. 422 `snapshot-not-found` is `ErrSnapshotNotFound`, and 422 `snapshot-mismatch` is `ErrInvalid` |
| `Get`, `List` | the provider's record, kept current from `GET .../machines` and `GET .../events?since=` |
| `Start`, `Stop(grace)` | `POST .../start`, `POST .../stop` with `graceSeconds`, `grace` rounded up to whole seconds. Above naru's bound, 240 seconds, the 422 `invalid` is `ErrInvalid` |
| `Delete` | `DELETE .../machines/{name}`, 202. Its volumes go, its snapshots stay, and the name is held until the volumes are gone |
| `Exec` | `POST .../machines/{name}/exec`: `command`, `timeoutSeconds`. The Machine API takes no input (naru ADR 0118), so `Capabilities.Stdin` is false and a non-empty `Stdin` is `ErrUnsupported` (EXEC-2). `Timeout` is rounded up to whole seconds, and 0 is naru's bound, 600 seconds; above it the 422 `invalid` is `ErrInvalid`. A command ended at its timeout or by a signal is a result: its `exitCode` is 128 plus the signal |
| `ReadFile`, `WriteFile` | `GET`, `PUT .../machines/{name}/files?path=`. The Machine API promises nothing about links, so the provider does not hold FILE-3 until naru#455 asks it of the file write |
| `Dial(port)` | TLS to naru-proxy with the SNI of the port's service, then plain TCP to the Machine. The first of `spec.Ports` is the Machine's default service, named by the Machine's `address.name`, `m-<id>.<zone>`; another is `m-p<port>--<id>.<zone>` under the same zone (naru ADR 0120) |
| `Snapshot(name, of)` | `PUT .../snapshots/{name}` with `machine`. Phases map one to one, and `DiskBytes` is the snapshot spec's one volume's `sizeBytes` |
| `GetSnapshot`, `DeleteSnapshot` | `GET`, `DELETE .../snapshots/{name}` |
| `Capabilities.Snapshot` | true: `capabilities.snapshot` always holds `volumes` |
| `Capabilities.Stdin` | false |
| `Capabilities.Labels` | false: a Machine carries no label of its caller's. Its shape's `labels` are values a host must carry, not marks on the Machine. naru#453 asks for caller-set Machine metadata labels, after which the provider maps `Labels` onto them and reports true |

| Machine phase | Workspace phase |
|---|---|
| `pending`, `starting`, `moving` | `pending` |
| `running` | `running` |
| `stopping`, `deleting` | `stopping` |
| `stopped` | `stopped` |
| `failed` | `failed` |
| `lost`: its host was abandoned, and it does not come back by itself | `failed`, with naru's reason. The caller deletes it |
| `unknown`, and any phase the client reads as `unknown` | `unknown` |

| Machine API code | Provider error |
|---|---|
| `invalid`, `snapshot-mismatch` | `ErrInvalid` |
| `not-found`, `machine-not-found` | `ErrNotFound` |
| `snapshot-not-found` | `ErrSnapshotNotFound` |
| `conflict` | `ErrConflict` |
| `deleting` | `ErrDeleting` |
| `not-running` | `ErrNotRunning` |
| `file-not-found` | `ErrFileNotFound` |
| a capability's 409 | `ErrUnsupported` |
| `forbidden`, `internal` and any other | a failure that matches no sentinel. `cursor-expired` is the provider's own to handle |

What the Machine API offers that this version does not use: aliases and the shape (`region`, `labels`, `gpu`).

## Mapping onto the other implementations

Each mapping is its implementation issue's to build, and this section is what the issue holds to.

| Provider | Pod | container | mvmd |
|---|---|---|---|
| One workspace is | a Pod and a PersistentVolumeClaim of `DiskBytes` at `/workspace` | a container, a named volume at `/workspace` and a named volume for the file helper | a Machine of mvmd's with a data disk at `/workspace` |
| `Create`, `Delete` | create, delete both | create, remove both | Create Machine and Create disk, Delete both |
| `Start`, `Stop` | `Stop` deletes the Pod and keeps the claim, `Start` makes the Pod again | start, stop | Start, Stop |
| `Exec` | the `exec` subresource | the engine's exec | Exec, then Read exec output to its end |
| `ReadFile`, `WriteFile` | an `exec` of garam-bot's file helper, which an init container copies into the Pod and which reads and writes the path. `WriteFile` opens the directory by `openat2` with `RESOLVE_NO_SYMLINKS` and writes through a temporary file and a rename (FILE-3). On a node whose kernel offers no `openat2`, before Linux 5.6, it answers `ErrUnsupported` and writes nothing | an `exec` of the same file helper, which a one-shot container copies into a volume of the workspace's own, mounted read-only at its path | Read file, Write file. `WriteFile` answers `ErrUnsupported` while mvmd's write follows links and makes no directory (mvmd#854) |
| `Dial` | the `portforward` subresource | the file helper's `dial` in the container, which joins its stdin and stdout to the port on the container's loopback | a TCP connection to the Machine's address, under an ingress rule that admits the host side's gateway address to the spec's ports |
| `Egress` | a NetworkPolicy of `ipBlock` rules | a filter in the holder's network namespace that matches each rule's prefix, protocol and ports and permits a DNS query to the place's resolvers on port 53; `Capabilities.Egress` is true where the place turns on the public network, false where it has none (ADR 0055) | `networkPolicy.egress` |
| `Stdin` | true: the `exec` subresource carries stdin | the engine's exec | false: Exec takes no input |
| `Labels` | true: labels of the Pod, the claim and the NetworkPolicy, and the spec the claim records. The provider's own key, `garam-bot.garam.sh/workspace`, which its NetworkPolicy selects by, is refused with `ErrInvalid` | true: labels of the container and both volumes, and the spec the container records. Any key under `garam-bot.garam.sh/` is refused with `ErrInvalid` | true: the whole spec, labels with it, is recorded in the Machine's annotations, and one past mvmd's 16 KiB of them is refused with `ErrInvalid` |
| `Snapshot` | a VolumeSnapshot, where the cluster serves the API | false: `Snapshot` answers `ErrUnsupported` | Snapshot disk |

## Versioning and compatibility

- **A release of `v1alpha1` may add** a method on a new interface the caller asserts for, an optional field of `Spec`, a field of `Capabilities`, a phase or a sentinel. Each leaves every implementation that passed the suite passing it, and every caller that built against an earlier release building.
- **A new version is required** to add a method to `Provider`, remove or rename anything, make a field required, tighten a rule of `Spec.Check`, or change what an operation means, its idempotency or the state it leaves after a failure.
- **A new requirement of an implementation** that no conforming caller relies on, a tightening, is a release, as FILE-3's write that follows no link is (release 0.4.0). One a caller may rely on, as FILE-4's write that creates the directories of its path (release 0.5.0), is a release too. One a caller must act on is a new version.
- **The wire's `.proto` file follows the same rules.** A release may add a field whose absence means the earlier behaviour, a field of `Capabilities`, a `reason` (WIRE-7), or an RPC a caller calls only where a `Capabilities` field says the implementation serves it: one of an earlier release answers it `UNIMPLEMENTED` and reports the field false. No field number is reused or retyped, and `buf breaking` against the last release's file holds that. A new version is a new protobuf package, `garam.workspace.v1alpha2` and on, which a provider may serve beside this one on the same socket.
- **VER-1.** Each release has a number, `SpecRelease` in this package, from `0.1.0`, and the `api/` module's tag moves with every release.
- **VER-2.** A caller MUST read a phase it does not know as `unknown`, and a snapshot phase it does not know as `SnapshotUnknown`. This is what makes adding a phase a compatible release.
- **A deprecated element** is marked so here and in its Go doc comment, stays in its version, and is removed only by a new version.
- **The first stable version, `v1`,** needs two production implementations passing the suite.

## Open questions

- **A provider on another host.** The wire is a Unix socket alone (WIRE-1). A provider reached over TCP needs mutual TLS and an identity of its caller, which a release may add if a provider that cannot run beside its caller is wanted.

- **Events for the caller.** The Machine API, the Kubernetes API and the container engines each offer a stream of changes, and an implementation follows its backend's itself. A `Watcher` interface that hands those changes to the caller is an addition.
- **A caller-only proxy route.** naru-proxy has no caller authentication, so a Machine's port is reached by whoever reaches the proxy and the adapter's token is the only bar. A route naru serves to the Machine's caller alone is naru's to add.
- **Exec streams.** `Exec` returns its output whole, as the Machine API's does. A streaming exec is an addition, and interface 2 does not need one: the adapter is reached through `Dial`.
- **A file's mode.** `WriteFile` takes no mode, as the Machine API's file call takes none. Whether the token files of interface 2 need one that no other process in the workspace can read waits for the adapters.
- **What `Timeout` leaves.** Whether an `Exec` past its timeout is a result or an error is not decided for every implementation. The Machine API states it a result (naru ADR 0118 item 4), and the naru Machine provider answers it so.
- **A Mac's container engine.** Docker Desktop, Podman and Apple's container framework each run a Linux VM. Which ones the container implementation supports is its issue's.
