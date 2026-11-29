# ADR 0100: Run the model gateway in the chart for the Pod workspaces, and obtain each Bot's model token from its place's gateway

> Status: accepted; decision 7's Pod place with no tool issuer superseded in part by ADR-0103
> Date: 2026-11-29

Append-only: once merged, the body below is not rewritten. A fact later found wrong is corrected in an appended note, not edited out; a revised decision is a new ADR that supersedes this one.

## Context

- **Interface 5.** garam-bot ADR 0044 makes it `api/model-gateway/v1alpha1/`, a model gateway at the place.
  - **The organization's own key.** The gateway forwards each workspace's model call with that key, and the key reaches no workspace.
  - **The token.** It issues each Bot's model token to its place's issuer.
  - **A program of its own at a cluster** (decision 8). So the key stays out of the program holding the cluster's identity.
  - **Its roots are the place's to give** (decision 9).
- **Interface 5's ISS-1, at a cluster.**
  - **The credential.** It is the issuer's projected ServiceAccount token, of the audience `garam-model-gateway`.
  - **One issuer.** The gateway takes the one ServiceAccount it is given, by its exact `sub`.
  - **The Pod check.** It SHOULD also check that the token's `kubernetes.io` claim names a live Pod of that ServiceAccount.
- **The gateway exists.** `cmd/model-gateway` and `internal/modelgateway` are built, and released as `garam-bot/operator-model-gateway` (garam-bot#1306, #1310). Its replicas share three objects:
  - a signing key in one Secret;
  - a serving pair in another;
  - the roots they publish to a ConfigMap.
- **What ADR 0099 left for this record:**
  - **Decision 7.** A Pod workspace's egress names addresses alone, and no address of the gateway's Pods stays.
  - **Decision 9.** The released connector has no issuer, so every session tokens call is answered `waiting_for_gateway`.
- **The PM's choices** on garam-bot#1211, on 2026-11-29:
  - a Pod read for ISS-1's check, not TokenReview;
  - one serving pair every replica shares, published with the roots before it is served;
  - the work split into garam-bot#1310 and this record's pull request.
- **The review of this record's pull request** (gb-1311), and the PM's choices on it, on 2026-11-29:
  - **The naru place.** Its issuer sent the connector's credential, of the chart's gateway's audience, to a gateway outside the chart, which could replay it against the chart's own. The naru place has no issuer in v1.
  - **The release namespace.** With the default `watchNamespaces`, the manager's rights there reached the gateway's keys and roots, and let it run a Pod as the connector. The gateway gets a namespace of its own.
  - **The issue surface.** It shared the model surface's port, so the workspace Pods reached it. Interface 5's release 0.2.0 lets a place serve it apart (T-2, garam-bot#1312), and the chart does.

## Decision

1. **The chart runs the model gateway for the Pod workspaces, where `modelGateway.enabled` is set.**
   - **Where it runs.** In a namespace of its own, `modelGateway.namespace`, which the chart renders as it renders the workspace namespace: PodSecurity `restricted`, labelled with the release. It is a third program, with its own ServiceAccount, Roles and NetworkPolicy. Its replicas, 2 by default, share its key and pair, so they run side by side. Each is ready once its listeners open, which is once it serves a pair, so a rollout retires no replica before the next can answer.
   - **What it needs.** The bots' workspaces on. It is then the Pod workspaces' gateway, at `https://garam-model-gateway.<gateway namespace>.svc`, and `workspaces.pod.modelGatewayURL` is refused. Decision 8 states what else the chart refuses.
   - **Its two surfaces.** The model surface is on the Service's port 443, to the gateway's 8443. The issue surface is apart, on 8444 (interface 5's T-2, release 0.2.0), so the network keeps it to the connector (decision 6).
   - **naru Machines.** They run outside the cluster, and the chart opens no inbound path (ADR 0091 decision 4). So they still reach a gateway the installer names, `workspaces.naru.modelGatewayURL`, and the connector obtains no model token for them (decision 7).
2. **The installer creates the provider key's Secret, and the chart names it.** It is `modelGateway.providerKey`. Its volume is not optional, so a gateway with no key does not start (KEY-2). No value carries the key.
3. **The chart creates the gateway's three objects empty, in its namespace, with `helm.sh/resource-policy: keep`:** the signing key's Secret, the serving Secret and the trust ConfigMap. It keeps the namespace too, which would otherwise take them with it.
   - The chart never writes their data, so an upgrade keeps every workspace's token and trust.
   - The gateway gets and updates them by name, and creates none.
4. **The gateway holds these rights, and no other:**
   - in its namespace, `get` and `update` on its two Secrets, by name;
   - in its namespace, `get` and `update` on its trust ConfigMap, by name;
   - in the release namespace, `get` on Pods, the one right it holds there.

   The connector gains `get` on that ConfigMap by name, its one right in the gateway's namespace, to verify the gateway and answer its roots. The gateway takes an issuer of another namespace than its own, so the refusal garam-bot#1310 made of one (its review's F8) is dropped: the issuer is the connector, of the release namespace.
5. **ISS-1's check is a live read of the Pod.**
   - **Why not TokenReview.** It would need a ClusterRoleBinding to `system:auth-delegator`, and ADR 0091 decision 1 holds the release to namespaced rights. A Pod read needs `get` on Pods of the issuer's namespace, the release namespace, granted there alone. Interface 6's server checks its credentials the same way.
   - **What it takes.** A credential is taken only where its Pod, by name and UID, is a live Pod of the issuer's ServiceAccount. An ended or deleting Pod is none.
   - **Its order.** The check falls after the issuer is compared, since the gateway reads Pods of the issuer's namespace alone. So a credential of another ServiceAccount whose Pod is gone is answered 403, not 401. Both refuse it.
6. **The Pod workspaces reach the gateway's model surface by a peer rule the chart renders.** This amends ADR 0099 decision 7.
   - **The rule.** A NetworkPolicy in the workspace namespace selects every Pod labelled `garam-bot.garam.sh/workspace`, and admits egress to the gateway's Pods on 8443.
   - **What stays.** NetworkPolicies add up, so the rule narrows no workspace's own. The Pod provider is unchanged, and still derives no range from a URL.
   - **The gateway's side.** It admits the connector on 8444 alone, the issue surface, and those Pods on 8443 alone, the model surface. It reaches the provider (`modelGateway.upstream.egress`), DNS and the API server.
7. **Each place has its own model issuer, and no place has a tool issuer.** This amends ADR 0099 decision 9.
   - **The split.** The session's issuer becomes two ports, a place's `ModelIssuer` and `ToolIssuer`.
   - **How a model issuer obtains a token.** It posts each Bot's TokenRequest below the issue base URL its place gives it, with the connector's projected token of the audience `garam-model-gateway`, which the chart mounts for 600 seconds.
   - **The Pod place.** Its issue base URL is `https://garam-model-gateway.<gateway namespace>.svc:8444`. Its issuer verifies the gateway against the trust ConfigMap's roots alone, and acquire answers those roots as `model.trust` (TRUST-1). Where they cannot be read, the roots it read less than five minutes ago are answered, within the hour and ten minutes the gateway publishes a root before it serves it.
   - **The naru place has no issuer in v1.** Its gateway is outside the chart, and a credential of the chart's gateway's audience sent there could be replayed against the chart's own. So a naru Bot is answered `waiting_for_gateway`. A credential of an audience the installer gives, which the chart's gateway refuses, is left to a follow-up.
   - **Without the chart's gateway,** the chart mounts no credential. So no place has an issuer, and every session tokens call is answered `waiting_for_gateway`, as before.
   - **Tools.** Before the tool proxy (garam-bot#1211's G6), a Bot that declares tools is answered 503 `waiting_for_gateway`. A Bot with no tools gets its model token, with no tool token.
   - **The stub issuer** stays under the build tag `e2e`.
8. **No other workload can obtain the connector's credential, or reach the gateway's keys and roots.** Whoever holds a token of the connector's ServiceAccount, of the gateway's audience, obtains any Bot's model token, and whoever can write the trust ConfigMap can stand between the workspaces and the gateway.
   - No Role of the chart grants `serviceaccounts/token`.
   - No other workload of the chart runs under the connector's ServiceAccount.
   - The chart refuses `modelGateway.namespace` where it is the release namespace, a watched one or the workspace namespace, so neither the manager's rights nor the connector's Pod creation reaches it.
   - The chart refuses the gateway where the release namespace is watched, as it is by default, since the manager could then run a Pod there as the connector.
   - The chart refuses the gateway where `workspaces.pod.enforcesNetworkPolicy` is false, since its NetworkPolicy would hold nothing.

   `test/chart` checks, in every render it makes with the gateway on, that no Role grants a workload's creation in the release namespace, that no Role names the provider key's Secret or grants Secrets there or in the gateway's namespace without names, and that no Role but the gateway's own grants more in its namespace than the connector's read. It checks the first two points in every render.

## Consequences

- **The limits are each replica's own.** Its bot and issuer limits are held in memory, so the gateway admits N times each burst, for N replicas, and `values.yaml` says so.
- **The signing key has no rotation.** Every replica reads it once, at start.
  - **To replace it,** empty the Secret's data and restart every replica at once.
  - **What breaks meanwhile.** A replica still holding the old key issues tokens the others refuse. Every workspace's model token is refused until its renewal, which takes 40 minutes at most.
- **A lost or edited serving Secret** has the gateway answer 503 for about 70 minutes: until a new root has been published for interface 7's `TrustOverlap` and 10 minutes more (garam-bot#1310).
- **`helm uninstall` keeps the three objects.**
  - A reinstall of the same release reuses them.
  - To start clean, delete them by hand.
- **A naru Bot gets no model token in v1.** It is answered `waiting_for_gateway` until a follow-up gives the naru place a credential of its own audience.
- **The gateway's namespace is one more** the installer names, and `watchNamespaces` must leave out the release namespace where the gateway runs.
- **The gateway's memory.** It holds at most 32 calls at once, each with up to 32 MiB of its body, so its default memory limit is 1536 MiB.
- **The connector's egress** gains the gateway's Pods on 8444, the issue surface alone, where the gateway is on.
- **The provider's egress defaults to any address on 443.** Where the network plugin applies `ipBlock` to Pod addresses, that reaches the cluster's own endpoints too, so `values.yaml` and the chart's README ask for the provider's published ranges.

## Signs the decision was wrong

- **Workspaces are answered 503 for an hour at a time** often enough to be seen, because the serving Secret is edited or lost.
- **Replicas contend for the serving Secret** enough that a pass's write is refused most minutes.
- **Installers ask to run a naru place's gateway in the cluster,** which would need an inbound path the chart refuses.
- **A per-replica limit is too loose or too tight** for a deployment's replica count, so the limit needs to be shared.
- **The signing key needs replacing on a schedule** that a manual restart of every replica cannot keep.

## Rejected alternatives

- **The gateway in the release namespace:** the manager's rights in a watched release namespace reach its keys and roots, and the connector's credential (gb-1311 F2).
- **One port for both surfaces:** NetworkPolicy cannot split a port by path, so the workspace Pods reached the issue surface, and ISS-1 alone kept them from it (gb-1311 F5).
- **The naru place's issuer with the connector's credential:** a gateway outside the chart could replay it against the chart's own (gb-1311 F1).

- **TokenReview for ISS-1's check:** it needs a ClusterRoleBinding, against ADR 0091 decision 1.
- **Each replica making its own certificate, as the connector does:**
  - the trust ConfigMap holds one bundle, so replicas would publish over each other;
  - a workspace would trust the last replica's certificate alone.
- **A CA in the Secret, signing a leaf per replica:**
  - it needs the same overlap for the CA's rotation;
  - it adds a second certificate to each handshake, and a second validity to track.
- **The gateway inside the connector:** the provider's key would sit in the program holding the cluster's identity, against garam-bot ADR 0044 decision 8.
- **The installer's TLS Secret for the gateway:** garam-bot ADR 0044 decision 9 has the gateway make its own certificate, so the agent image runs unchanged.
- **A CIDR the chart derives from the gateway's Service:**
  - a Service's address is rewritten before NetworkPolicy sees it (ADR 0099 decision 7);
  - Pod addresses do not stay.
