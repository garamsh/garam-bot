# ADR 0101: Run the tool proxy in the chart for the Pod workspaces, and give it each Bot's tools in one Secret the manager writes

> Status: accepted; supersedes in part ADR-0091 decision 2, for the manager's Secret right in the watched namespaces; decision 1's disruption budget, and decisions 6 and 9's connector rights in the proxy's namespaces, superseded in part by ADR-0103; decision 4 extended to the catalog by ADR-0105
> Date: 2026-11-29

Append-only: once merged, the body below is not rewritten. A fact later found wrong is corrected in an appended note, not edited out; a revised decision is a new ADR that supersedes this one.

## Context

- **Interface 8.** garam-bot ADR 0045 makes it `api/tool-proxy/v1alpha1/`, a tool proxy at the place.
  - **The tool surface.** A workspace calls each tool's MCP server through it, with a tool token of the proxy's own. The proxy adds the tool's own credential: a `secretRef` token the place holds, or a `federated` token it exchanges at the tool's issuer (garam-bot#1213).
  - **The issue surface.** The place's issuer obtains each Bot's tool tokens there, apart on a base URL of its own (T-2).
  - **The credential's custody.** No tool credential reaches a workspace, a log or a report.
- **Interface 8's ISS-1, at a cluster.**
  - **The credential.** It is the issuer's projected ServiceAccount token, of the audience `garam-tool-proxy`, which is not the model gateway's.
  - **One issuer.** The proxy takes the one ServiceAccount it is given, by its exact `sub`.
  - **The Pod binding.** Interface 8 does not require it. `pkg/toolproxy` checks it unless its place switches it off.
- **The proxy exists.** `pkg/toolproxy` is the production implementation, and passes interface 8's suite over a place in memory (garam-bot#1322). Its place is three ports: `Place`, a Bot's tool and its credential from one reading; `Keys`, the keys issuer credentials are signed with; `Pods`, whether a credential's Pod is live.
- **The model gateway is the precedent** (ADR 0100). Its replicas share a signing key, a serving pair and the roots they publish, and it runs in a namespace of its own.
- **The PM's choices** on garam-bot#1213, on 2026-11-29:
  - **Decision 6 of the approved design, changed to the manager's copy.** The proxy holds no right on Bots or on their namespaces' Secrets. The manager, which reads each Bot's declaration, writes one Secret per Bot into a namespace the proxy reads, and the proxy reads that alone.
  - **The copies in a namespace apart,** chosen on #1325's review: the manager writes them where the proxy's keys and roots are not, so the right that writes them reaches neither.
  - **What the proxy still checks itself.** DECL-2 and SEC-4 at every call: it takes no URL on the copy's word.
  - **What this record holds.** The per-UID Secret is the proxy's whole view of a Bot, and a removed Bot's Secret is deleted on owner evidence, as ADR 0099's sweep deletes a workspace.
  - **The split.** The proxy, its chart and this record in one pull request. The manager's copy, the connector's tool issuer and the runtime in the next.
- **The manager's Secret rights.** The design the PM approved said the manager already held Secret rights in the watched namespaces. That was read from `config/rbac/role.yaml`, the kubebuilder ClusterRole. The chart's Roles narrow it, and give the manager no Secret right there (`connector.md`), so a copy needs a grant. The PM chose that grant on 2026-11-29, over the proxy reading each Bot's Secrets itself and over the tool Secrets living in the proxy's namespace from the start.

## Decision

1. **The chart runs the tool proxy for the Pod workspaces, where `toolProxy.enabled` is set.**
   - **Where it runs.** In a namespace of its own, `toolProxy.namespace`, which the chart renders as it renders the model gateway's: PodSecurity `restricted`, labelled with the release. It is a fifth program, `cmd/tool-proxy`, with its own ServiceAccount, Roles and NetworkPolicy. Its replicas, 2 by default, share its key and pair, so they run side by side.
   - **What it needs.** The bots' workspaces on, and the tool credentials' namespace (decision 2). It is then the Pod workspaces' tool proxy, at `https://garam-tool-proxy.<proxy namespace>.svc`, and `workspaces.pod.toolProxyURL` is refused.
   - **Its two surfaces.** The tool surface is on the Service's port 443, to the proxy's 8443. The issue surface is apart, on 8444, so the network keeps it to the connector (decision 8).
   - **Its availability.** A TCP probe of 8443 for readiness and liveness, and a PodDisruptionBudget of one replica available.
   - **naru Machines.** They run outside the cluster, and the chart opens no inbound path (ADR 0091 decision 4). So they still reach a proxy the installer names, `workspaces.naru.toolProxyURL`.
2. **A Bot's whole view at the proxy is one Secret, which the manager writes into the tool credentials' namespace.**
   - **The namespace** is `toolProxy.credentialsNamespace`, apart from the proxy's own, which holds its keys and roots. The chart renders it as it renders the proxy's, and it holds nothing but the tool Secrets. So the manager's right to write them there reaches none of the proxy's objects.
   - **Its name** is `garam-tools-<Bot UID>`, so a Bot recreated under its name is another Bot.
   - **What it holds.** The Bot's namespace, name and UID; each tool it declares, with its server, its mode, and a federated tool's token URL, audience and scope; and each `secretRef` tool's credential.
   - **How the proxy reads it.** By name, for each call and each issue, so a Bot's tools and credentials are never older than one read. A Secret naming another Bot, or not of this form, names no Bot.
   - **What the proxy does not take on the copy's word.** It checks DECL-2 and SEC-4 at every call: a server or token URL that is not https or is an IP literal is held unavailable, and a dialed address in a refused range is refused.
   - **Who writes it.** The manager, which reads the Bot's declaration in the watched namespaces, and each `secretRef` Secret there under decision 3.
3. **With the proxy on, the manager gains `get` on Secrets in each watched namespace, and nothing more there.** This supersedes in part ADR 0091 decision 2, and `connector.md`'s rule that neither program holds a right on Secrets in a watched namespace.
   - **The grant.** `get` alone, unnamed since a tool's Secret is not known ahead, with no `list` or `watch`. The chart renders it only where `toolProxy.enabled` is set. With the proxy off, the manager holds no Secret right there, as before, and `test/chart` checks both cases. The grant and its test come with the pull request that writes the copy, not with this record's.
   - **What the manager reads.** Only a Secret a Bot's tool names by `secretRef`, and only where the Bot lists it in `permissions.secrets`.
   - **What it copies.** A value only where both opt-in annotations of interface 1's TOOL-2 match: `bot.garam.sh/tool-server` is exactly the tool's `server`, and `bot.garam.sh/tool-bots` names the Bot. A tool whose Secret does not opt in gets no credential, and the proxy holds it unavailable.
   - **What it logs.** Never a Secret's value.
   - **Why the grant adds no real reach.** The manager already creates StatefulSets in the watched namespaces, so a Pod it builds could mount any Secret there.
4. **A removed Bot's Secret is deleted on owner evidence, as ADR 0099 decision 6 deletes a workspace.**
   - **A live check.** A `GET` of the Bot from the API server, by the Secret's namespace and name, answers NotFound or a UID other than the Secret's.
   - **A grace.** 10 minutes have passed since the manager first found it so. The first finding is held in memory, so a restart starts the grace again.
   - **No live Bot is presumed absent from a cache,** and a Secret whose Bot's namespace is no longer watched is left alone.
5. **The chart creates the proxy's three objects empty, in its namespace, with `helm.sh/resource-policy: keep`:** the signing key's Secret, the serving Secret and the trust ConfigMap. It keeps both namespaces too. The chart never writes their data.
6. **The proxy holds these rights, and no other:**
   - in its namespace, `get` and `update` on its signing key's and serving Secrets, by name;
   - in its namespace, `get` and `update` on its trust ConfigMap, by name;
   - in the tool credentials' namespace, `get` on Secrets, unnamed, since each tool Secret is named by a UID RBAC cannot name ahead;
   - in the release namespace, `get` on Pods, the one right it holds there.

   The proxy's namespace holds nothing but its own objects, so no other Role of the chart is rendered there. The manager's rights to write the tool Secrets in the tool credentials' namespace and to read the `secretRef` Secrets in the watched namespaces (decision 3), and the connector's read of the trust ConfigMap, come with the pull request that uses them.
7. **ISS-1's check is `pkg/toolproxy`'s, over the API server's keys and a live read of the Pod.**
   - **The keys** are the API server's ServiceAccount token keys, read as interface 6's server reads them.
   - **The Pod** is taken where it is live, of the UID the credential names, and runs as the issuer's ServiceAccount. It is read only for the served issuer's credentials, so the proxy reads Pods of the release namespace alone.
   - **Why not TokenReview:** as ADR 0100 decision 5 states.
8. **The proxy's network.** Its NetworkPolicy admits the connector on 8444 alone, the issue surface, and the Pod workspaces on 8443 alone, the tool surface. It reaches the tools' servers and issuers (`toolProxy.egress`), DNS and the API server.
   - **The workspaces' side.** A NetworkPolicy in the workspace namespace admits egress from every workspace Pod to the proxy's Pods on 8443, as ADR 0100 decision 6 renders the gateway's.
   - **SEC-4.** The proxy refuses every address of the cluster's own ranges, `toolProxy.ownRanges`, which the chart requires, beside the ranges interface 8 refuses. `toolProxy.allowedRanges` names a tool the installer serves there on purpose.
9. **No other workload can obtain the connector's credential, or reach the tools' credentials or the proxy's keys and roots.**
   - The chart refuses `toolProxy.namespace` where it is the release namespace, a watched one, the workspace namespace or the model gateway's.
   - The chart refuses `toolProxy.credentialsNamespace` where it is the proxy's namespace, or one `toolProxy.namespace` is refused as.
   - The chart refuses the proxy where the release namespace is watched, since the manager could then run a Pod there as the connector.
   - The chart refuses the proxy where `workspaces.pod.enforcesNetworkPolicy` is false.

   `test/chart` checks, in every render it makes with the proxy on, that no Role but the proxy's own is rendered in either of its namespaces, that every RoleBinding there binds a Role of the chart's to the proxy's ServiceAccount alone, and that no Role grants a workload's creation in the release namespace.

## Consequences

- **The limits are each replica's own,** as the gateway's are, and `values.yaml` says so.
- **The signing key has no rotation,** as the gateway's has none: every replica reads it once, at start.
- **A Bot's tools reach the proxy only once the manager writes its Secret.** Until the next pull request, nothing writes one, so every issue is answered `unknown_tool`.
- **`helm uninstall` keeps the three objects in the proxy's namespace, and the tool Secrets in theirs.** To start clean, delete both namespaces by hand.
- **The proxy's namespaces are two more** the installer names, and `watchNamespaces` must leave out the release namespace where the proxy runs.
- **With the proxy on, the manager can read any Secret of a watched namespace by name.** It reads only those decision 3 names, and a watched namespace holds the bots' objects and the Secrets they reference (ADR 0091 decision 2).
- **The tools' egress defaults to any IPv4 or IPv6 address on 443.** The proxy's own dial check keeps it from the cluster's ranges, whatever the network plugin does with `ipBlock`.

## Signs the decision was wrong

- **A tool credential changed in its Secret** reaches the proxy late enough to be seen, because the manager's copy lags.
- **The manager's copy and the proxy's read disagree** on a Bot often enough to show in its issue answers.
- **Installers ask to run a naru place's proxy in the cluster,** which would need an inbound path the chart refuses.

## Rejected alternatives

- **The proxy reading each Bot and its `secretRef` Secrets in the Bot's namespace:** the right to read every Secret of each watched namespace would go to the proxy, the one program that reaches the internet's addresses, and no reach it already holds makes it equivalent, as the manager's StatefulSets make it for the manager (decision 3). It would need a right on Bots too (the PM's decision 6).
- **The tool Secrets in the proxy's namespace:** the manager's right to write them would be `update` and `delete` on that namespace's Secrets unnamed, since a tool Secret's name is not known ahead, and so a right on the proxy's signing key and serving Secret.
- **The tool Secrets created by the installer in the proxy's namespace from the start:** it needs no new right, but it changes what interface 1's `secretRef` names, a Secret of the Bot's own namespace.
- **The proxy in the model gateway's namespace or program:** a tool's credential and the provider key would be in one place, and the gateway's rights would reach the other's objects.
- **The proxy in the release namespace:** the manager's rights in a watched release namespace would reach its keys, its roots and the connector's credential, as ADR 0100 rejects for the gateway.
- **One port for both surfaces:** NetworkPolicy cannot split a port by path.
