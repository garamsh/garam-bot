# ADR 0102: Remove the Agent kind, the control service and the manager's garam identity

> Status: accepted; supersedes in part the records the README index marks as superseded by ADR-0102
> Date: 2026-11-29

Append-only: once merged, the body below is not rewritten. A fact later found wrong is corrected in an appended note, not edited out; a revised decision is a new ADR that supersedes this one.

## Context

- **The Bot replaced the Agent.** garam-bot ADR 0031 makes the bot the execution unit, and the connector chart runs Bots of interface 1 (`bot.garam.sh`) through the Bot reconciler (ADR 0090, ADR 0098). The `Agent` kind (`agent.garam.sh`) served the in-house agent of type `sherlock`, which root ADR 0040 removed.
- **No Agent exists on a known deployment.** On 2026-11-29 Ian checked aurora and found none.
- **The control service served Agents alone.** Its definitions, revisions, profiles, console API, controller feed and execution routes existed to build and fence Agents (ADR 0032, ADR 0039, ADR 0040, ADR 0048). Its PostgreSQL database held only Agent definitions. On aurora it runs parked at zero replicas.
- **The manager's own garam identity served Agents alone.** The manager exchanged a token under its own key (ADR 0072) to mint each agent's token, to call the control service and to report refusals. The Bot reconciler calls garam for nothing: the connector holds the cluster's identity (ADR 0088) and mints Bots' tokens (ADR 0097).
- **ADR 0079 decision 4 asks for this record.** The seams it keeps for a bring-your-own operator are the control service's and the manager's garam path. Removing them is a change to that decision.
- **ADR 0068 keeps no compatibility path.** A removed flag is not kept as a no-op.

## Decision

1. **The `Agent` kind is removed.** The `agent.garam.sh` API group, its CRD, its RBAC, its samples, the `sherlock` type and the per-type descriptors go. So do the Agent reconciler, its StatefulSet builder, the adapter placement, the token issuer, the memory move, the writer fence, and the e2e suite's Agent tests and image.

2. **The control service is removed.** `cmd/control`, `build/control.Dockerfile`, its domains (`internal/definition`, `internal/console`, `internal/distribution`, `internal/execution`, `internal/garammachine`) and its suite go. The release workflow publishes four images: the manager, the connector, the model gateway and the tool proxy.

3. **The manager holds no garam identity.** `internal/garam`, `internal/desired` and `internal/agentname` go. The manager runs the Bot reconciler alone, and asks discovery whether the API server serves `Bot`. It calls no garam route and no control service.

4. **These manager flags are removed, with no shim.** A deployment that passes one fails to start, as ADR 0068 has every unknown flag do:
   - `--garam-address`, `--garam-private-key-file`, `--garam-client-id-file`, `--garam-token-url-file`, `--garam-trust-file`, `--garam-issuer`;
   - `--control-address`, `--control-trust-file`, `--control-grn`;
   - `--agent-image`, `--agent-copy-image`, `--agent-workspace-image`, `--agent-adapter-image`.

   The connector's own `--agent-image <harness>=<ref>` flag is a different flag, and stays.

5. **These metrics are removed:** `garam_operator_refusals_total`, `garam_operator_token_exchange_failures_total`, `garam_operator_control_refusals_total` and `garam_operator_control_feed_refused`. ADR 0030, ADR 0072 and ADR 0075 made them a stable surface for alerts. That surface ends here.

6. **Shared code stays where the connector, the model gateway or the tool proxy uses it.**
   - `internal/machinetoken` keeps the exchange and the transport the connector's cluster identity runs on. Its key files, audience, failure callback, readiness check and client-ID header go, because only the manager and the control service read them.
   - `internal/certificate` stays whole.
   - `internal/secretref` goes. No Go package imports it, and the root `api` module states the reference's form.

7. **The manager's ClusterRole narrows to what the Bot reconciler's markers name.** Nodes, PersistentVolumeClaims, Secrets, Jobs, Pod deletion and patching, and the `agent.garam.sh` resources leave it.

8. **The superseded records.** The index marks each one. The principle of ADR 0068, ADR 0079 decision 1 and ADR 0072 decision 2's exchange stay.
   - **Wholly superseded.** Every record whose decision concerns only the `Agent`, the control service or the manager's garam identity.
   - **Superseded in part.** ADR 0068, ADR 0072, ADR 0079, ADR 0090, ADR 0093 decision 5 and ADR 0098.

## Consequences

- **An upgrade has to delete Agents first.** Removing the CRD deletes every Agent it holds. No known deployment holds one.
- **An upgrade removes the control service where it runs.** Its PostgreSQL database held only Agent definitions, and none is migrated.
- **A deployment's manager arguments change with the image.** One that passes a removed flag has to drop it in the same change as the image bump. On aurora these are `--control-address`, `--garam-address`, `--garam-issuer`, `--agent-image`, `--agent-workspace-image` and `--agent-adapter-image`.
- **An alert written against a removed metric stops firing.** Nothing replaces it, because the manager exchanges nothing.
- **Bring-your-own operator has no seam left to keep.** Supporting one means designing it again, on the connector.
- **`make ci` stops building and testing the control service and its database.**

## Signs the decision was wrong

- An Agent is found on a deployment, or a person asks to run the in-house agent again.
- Someone wants a garam-held definition rendered into a workload, which only the control service did.
- The manager is found to need its own garam token for something the connector cannot do for it.
