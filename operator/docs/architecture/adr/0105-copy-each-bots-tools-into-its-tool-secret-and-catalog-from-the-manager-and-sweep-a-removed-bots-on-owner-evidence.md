# ADR 0105: Copy each Bot's tools into its tool Secret and catalog from the manager, and sweep a removed Bot's on owner evidence

> Status: accepted; supersedes in part ADR-0103 decision 5's check, for the manager's Role in the tool credentials' namespace, and extends ADR-0101 decision 4 to the catalog
> Date: 2026-11-29

Append-only: once merged, the body below is not rewritten. A fact later found wrong is corrected in an appended note, not edited out; a revised decision is a new ADR that supersedes this one.

## Context

- **What is decided already.**
  - ADR 0101 decision 2: a Bot's whole view at the tool proxy is one Secret, `garam-tools-<Bot UID>` in the tool credentials' namespace, which the manager writes.
  - ADR 0101 decision 3: with the proxy on, the manager gets `get` alone on Secrets in each watched namespace, and copies a `secretRef` tool's credential only where the Bot lists it and its Secret opts in under TOOL-2.
  - ADR 0101 decision 4: a removed Bot's Secret is deleted on owner evidence, after 10 minutes' grace.
  - ADR 0103 decision 2: the Bot's tool catalog is a ConfigMap of the same name beside it, which the manager writes with the Secret. A tool enters the catalog only after the Secret holds it, and leaves the catalog before it leaves the Secret.
- **What is left open.** ADR 0101 decision 6 leaves the manager's rights in the tool credentials' namespace to the pull request that uses them. ADR 0103 decision 5 has `test/chart` check that every Role there is the proxy's or the connector's. Neither record says how the manager learns the namespace, when it copies again, how the sweep finds a catalog, or in which order it deletes the two.
- **The split** on garam-bot#1213: the connector's tool issuer in #1329, this record with the manager's copy in the next, and the runtime's subjects after it.

## Decision

1. **The manager copies a Bot's tools where it is given `--tool-credentials-namespace`.**
   - **The flag.** The chart sets it to `toolProxy.credentialsNamespace` where `toolProxy.enabled` is set, and sets nothing otherwise. Without it, the manager writes no tool Secret and no catalog, reads no Secret of a watched namespace, and runs no sweep.
   - **Which Bots.** Every Bot it builds, in a namespace whose claim names its release. A Bot that declares no tool gets both, holding none, so the connector answers it at once rather than waiting for a catalog.
   - **A Bot whose namespace stops being claimed for its release** has its catalog, then its Secret, deleted at its next reconcile, which refreshes nothing for it after. So a Secret owner's revoked opt-in is not left copied where nothing would ever refresh it.
   - **Where it copies in the reconcile.** After the namespace's claim is checked, and before anything else is built. A failed copy fails the reconcile, which is retried.
2. **The copy is three writes: the catalog narrowed, the Secret, the catalog.**
   - **The narrowed catalog.** Where a catalog exists, it is first written down to the tools both it and the new one name alike. One not of the catalog's form is narrowed to none. Where none exists, none is written.
   - **The Secret**, then **the catalog** as it now is. So a tool the Secret drops leaves the catalog first, and one the Secret gains enters the catalog after it, as ADR 0103 decision 2 requires.
   - **Each write reads the object live,** past the manager's cache, and is skipped where it would change nothing. So a reconcile of an unchanged Bot writes nothing.
   - **No owner reference,** which cannot cross namespaces. Decision 4 deletes them.
3. **The copy is read again each minute.** No Secret of a watched namespace is watched, since the manager may not list them (ADR 0101 decision 3), so each reconcile of a claimed Bot asks to run again a minute later. A credential changed in its Secret reaches the proxy within a minute and the reconcile that follows it.
4. **The catalog carries its Secret's labels, but the tool Secret's mark.** It is labelled with its Bot's namespace, name and UID, as `internal/toolsecret` labels the Secret, so the sweep finds both by one label.
5. **The sweep deletes a removed Bot's catalog, then its Secret, on ADR 0101 decision 4's evidence.**
   - **What it lists.** The metadata alone of the Secrets and ConfigMaps of the tool credentials' namespace that carry the Bot UID label, each minute, past the cache. An object whose name is not the one its UID label gives is not taken as a Bot's.
   - **The evidence.** A live `GET` of the Bot, by its labels' namespace and name, answers NotFound or another UID, and 10 minutes have passed since the sweep first found it so. A read that answers otherwise forgets the finding, and a restart starts the grace again.
   - **What is left alone.** A Bot whose namespace is not watched, and one whose read fails.
   - **The order.** The catalog first, so no catalog names a tool its Secret no longer holds.
   - **A failed delete** is logged and the finding stands, so the next pass deletes it again, and the pass goes on to the other Bots.
6. **The manager gains one Role in the tool credentials' namespace, and nothing more there.**
   - **The Role,** `<release>-manager-tool-credentials`, rendered only where `toolProxy.enabled` is set: `get`, `list`, `create`, `update` and `delete` on Secrets and on ConfigMaps, unnamed, since each object is named by a UID RBAC cannot name ahead. `list` is the sweep's.
   - **The watched namespaces' `get` on Secrets** of ADR 0101 decision 3 is rendered with it, on the manager's Role there.
   - **No kubebuilder marker carries the Secret rights.** `config/` binds the generated ClusterRole cluster-wide and runs the manager with the proxy off, where ADR 0101 decision 3 gives it no Secret right. They are in `config/rbac/tool_role.yaml`, which nothing in `config/` lists or binds, and `test/chart` reads it with the generated roles as what the chart may narrow from. `test/chart` also fails a generated ClusterRole that grants a right on Secrets.
   - **This supersedes in part ADR 0103 decision 5's check.** `test/chart` now checks, in every render it makes with the proxy on, that every Role in either of the proxy's namespaces is the proxy's own, one of the connector's two, or this one, and that each binds its own program's ServiceAccount alone.

## Consequences

- **With the proxy on, the manager can write and delete any Secret or ConfigMap of the tool credentials' namespace.** The namespace holds the tool Secrets and the catalogs alone (ADR 0101 decision 2), so the right reaches none of the proxy's keys or roots.
- **Every claimed Bot is reconciled each minute** where the proxy is on, and each pass reads its Secret and catalog, and each `secretRef` Secret, live.
- **A Bot that declares tools no longer waits on its catalog** past its first reconcile, so its workspace answer and its model token follow at once.
- **The catalog's labels name its Bot,** as the Secret's do, and hold no value.
- **A Bot of a namespace taken out of `--watch-namespaces` keeps its copy** until the namespace is watched again or the Bot is removed while watched: the manager no longer reconciles it, and the sweep leaves an unwatched namespace's Bot alone, since it may not read it there. The connector serves no Bot of an unwatched namespace, so nothing reaches the copy meanwhile.
- **The tool copy's Secret rights are a file no generator checks** against the code that uses them, so a new Secret call needs that file changed by hand.

## Signs the decision was wrong

- **The minute's refresh** shows in the API server's load on a cluster of many Bots, or a changed credential is still seen late.
- **The sweep deletes the objects of a Bot that is live,** or leaves a removed Bot's past its grace often enough to show.
- **A catalog names a tool its Secret does not hold** outside the moment between the connector's read and the proxy's.

## Rejected alternatives

- **Watching the `secretRef` Secrets:** a watch needs `list` and `watch` on every Secret of each watched namespace, against ADR 0101 decision 3.
- **The catalog written before the Secret, or in one write with it:** a tool the catalog named could be one the proxy does not hold yet, past the moment ADR 0103 decision 2 allows. Two objects have no write in common.
- **Finding the catalog by its name alone:** the sweep would need the Bot's namespace and name from the Secret's data, a read of every credential where its metadata answers.
- **No copy for a Bot of no tool:** the connector would answer it `waiting_for_gateway` for want of a catalog, where it holds none to wait for.
- **The Secret rights on a kubebuilder marker:** `config/` would bind `get`, `list`, `create`, `update` and `delete` on every Secret of the cluster to a manager that runs with the proxy off.
- **The tool credentials' namespace taken from the release:** the namespace is the installer's (`toolProxy.credentialsNamespace`), and the manager takes every name it acts in from a flag (`configuration.md`).
