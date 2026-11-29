# ADR 0103: Obtain each Bot's tool tokens at the connector from the chart's tool proxy, over a catalog of its tools that holds no credential

> Status: accepted; supersedes in part ADR-0100 decision 7, for the Pod place's tool issuer, and ADR-0101 decisions 1, 6 and 9, for the proxy's disruption budget and the connector's rights in the proxy's two namespaces; decision 5's check, for the manager's Role in the tool credentials' namespace, superseded in part by ADR-0105
> Date: 2026-11-29

Append-only: once merged, the body below is not rewritten. A fact later found wrong is corrected in an appended note, not edited out; a revised decision is a new ADR that supersedes this one.

## Context

- **The tool proxy runs in the chart** (ADR 0101), but no place has a tool issuer (ADR 0100 decision 7). So a Bot that declares tools is answered 503 `waiting_for_gateway` by interface 7's session tokens call.
- **Interface 7's TOK-1 and WS-1, for tools.**
  - **WS-1** answers the tools the place holds available, a federated one with the audience of its subject. A tool the place holds unavailable is absent.
  - **TOK-1** takes a subject for each federated tool, the caller's own token for the tool's audience, and answers 503 `waiting_for_gateway` for a federated tool with none.
  - **The place's own audiences.** A federated tool of an audience any service of the place accepts is held unavailable, so no Bot has its own credential for one sent to a tool's issuer.
- **The connector holds no right on Secrets in the tool credentials' namespace,** and the tool Secrets hold each `secretRef` tool's credential (ADR 0101 decision 2). So the connector cannot learn a Bot's tools by reading them.
- **ADR 0101 decision 6 left the connector's read of the proxy's trust ConfigMap** to the pull request that uses it.
- **The PM's choices** on garam-bot#1213, on 2026-11-29:
  - **Q1, the subject's check.** As interface 6's server checks the call's credential for CRED-2: the API server's keys and a live read of the Pod, with no ClusterRole. Interface 7 names that as one allowed way, and a TokenReview as another.
  - **Q2, the tools the connector answers.** The manager writes a ConfigMap `garam-tools-<Bot UID>` in `toolProxy.credentialsNamespace`, beside the Bot's Secret. It lists only the available tools, with their mode and audience, never a value. The connector gets `get` on ConfigMaps there and nothing more.
  - **Q3, the place's own audiences.** The four fixed ones, the API server's issuer, read from its discovery, and `toolProxy.apiAudiences`.
  - **The split.** The connector's tool issuer, its rights and this record first. The manager's Secret and catalog, its grant and the owner-evidence sweep next. The runtime's subjects and federated mounts last.
  - **#1325's review, nit N2.** The proxy's PodDisruptionBudget takes at most one replica unavailable, so a single-replica install does not block a drain.
  - **#1329's review, F1 and F2.** For a Bot that declares tools, an absent catalog means its tools are not known yet, and WS-1, WS-2 and TOK-1 wait for it: 503 `waiting_for_gateway` with `Retry-After`, which interface 7 lists as a wait. A tool absent from a catalog that exists stays unavailable. The manager writes a tool into the Secret before the catalog and drops it from the catalog first, and the proxy's `unknown_tool` is answered as a wait.

## Decision

1. **The Pod place has a tool issuer where the chart's tool proxy is on, and the naru place has none.**
   - **The issuer.** `internal/workspaceaccess/proxyissuer` posts each tool's interface 8 `TokenRequest` to `https://garam-tool-proxy.<proxy namespace>.svc:8444`, the issue surface, with the connector's projected ServiceAccount token of the audience `garam-tool-proxy`, which the chart mounts for 600 seconds. It sends a federated tool's subject with that tool's request alone.
   - **The proxy's trust.** The issuer verifies the proxy against the roots of its trust ConfigMap alone, and follows no redirect, so neither the credential nor a subject reaches anything but the proxy. Acquire answers those roots as each tool's `trust` (TRUST-1). The roots are read and held as the model issuer's are (ADR 0100 decision 7), by one package both issuers use, `internal/workspaceaccess/issuertrust`.
   - **The naru place** has no tool issuer in v1, for the reason ADR 0100 decision 7 gives for its model issuer: a credential of the chart's proxy's audience sent to a proxy outside the chart could be replayed against the chart's own. So a naru Bot that declares a tool is answered `waiting_for_gateway`, as before.
   - **Without the chart's proxy,** the chart mounts no credential and no place has a tool issuer, as before.
2. **A Bot's tool catalog is a ConfigMap `garam-tools-<Bot UID>` in the tool credentials' namespace, and the connector reads it alone.**
   - **What it holds.** The Bot's namespace, name and UID, and each tool the place holds available for it, with its mode, `secretRef` or `federated`, and a federated tool's audience. Never a credential, a server or a token URL. `internal/toolcatalog` is its form, which the manager writes and the connector reads.
   - **Who writes it.** The manager, beside the Bot's Secret, with the pull request that writes the Secret. Until then no catalog exists.
   - **The order of the writes.** A tool enters the catalog only after the Bot's Secret holds it, and leaves the catalog before it leaves the Secret. So a tool the catalog names is one the proxy holds, but for a write that falls between the connector's read of the catalog and the proxy's of the Secret.
   - **How the connector reads it.** By name, at each acquire, read and session tokens call, for a Bot that declares tools alone.
     - **An absent catalog** means the place holds no view of the Bot's tools yet. TOK-1 answers 503 `waiting_for_gateway` with `Retry-After`, and issues nothing, the model's token among them. WS-1 and WS-2 answer the same in place of the workspace, as the PM's follow-up to F1 decided: an answer of no tools would have a runtime that reads WS-1 once run without them, the race F1 closes. Interface 7 lists this as a wait in release 0.5.0, a tightening its clients already handle as a 503.
     - **A catalog of another form** is taken as absent, and the connector logs a warning naming the ConfigMap, with none of its data.
     - **A catalog naming another Bot** than the call's names no tool of it.
     - **A tool absent from a catalog that exists** is unavailable, and is not waited for.
   - **The proxy's `unknown_tool`** for a tool the catalog names is the disagreement above, and is answered 503 `temporarily_unavailable` with `Retry-After`, a second, where the proxy gives none.
3. **WS-1's tools are those the Bot declares and its catalog names, less a federated tool of the place's own audiences.**
   - **The place's own audiences** are `garam-workspace`, `garam-connector`, `garam-model-gateway` and `garam-tool-proxy`, the API server's ServiceAccount issuer as its discovery answers it, and each `toolProxy.apiAudiences`, which the chart passes as `--api-audience`. `toolProxy.apiAudiences` holds every other audience the API server accepts: each other `--api-audiences`, and each extra `--service-account-issuer`, as during an issuer's rotation, since discovery answers one issuer.
   - **A tool's URL** is the place's tool proxy URL and interface 8's `ToolsPath`, `/tool-proxy/v1alpha1/tools/<name>`, at every place. That is the path the proxy serves a tool at.
   - **Where the place has no tool issuer,** WS-1 answers each tool the Bot declares, with no audience, as before.
   - **A Bot that declares no tool** has its place asked for none, and the proxy's trust is read only where a tool is answered.
4. **The connector checks each subject as it checks the call's credential, with no TokenReview.**
   - **What it takes.** A JWT signed by the API server's ServiceAccount keys, of exactly one audience, the tool's, carrying `exp` and `iat`, living at most an hour, and of at most 16 KiB.
   - **Whose it is.** Its claims name the calling Bot's ServiceAccount, and the Pod it is bound to, by name and UID, is the calling instance's, read live as CRED-2 reads it.
   - **Why not TokenReview:** as ADR 0100 decision 5 states.
   - **What is refused.** A subject for a tool the answer names no federated tool, or one the check refuses, is answered 400 `invalid`, and no token is issued. No refusal and no log carries a subject.
5. **The connector gains two rights, and its egress one peer.**
   - in the proxy's namespace, `get` on the trust ConfigMap, by name, its one right there;
   - in the tool credentials' namespace, `get` on ConfigMaps, unnamed, since a catalog is named by a UID RBAC cannot name ahead, its one right there. It reaches no Secret.
   - its egress gains the proxy's Pods on 8444, the issue surface alone.

   This supersedes in part ADR 0101 decision 6, that no other Role of the chart is rendered in the proxy's namespace, and decision 9's check. `test/chart` now checks, in every render it makes with the proxy on, that every Role in either namespace is the proxy's own or one of these two, and that each binds its own ServiceAccount alone.
6. **The proxy's PodDisruptionBudget takes at most one replica unavailable.** This supersedes in part ADR 0101 decision 1, which kept one replica available, and so blocked every drain of a single-replica install.

## Consequences

- **Until the manager writes catalogs, a Bot that declares tools waits.** With the proxy on, its workspace and session tokens calls are answered `waiting_for_gateway` with `Retry-After`. Its session tokens waited so with no tool issuer, and its workspace answer now waits too.
- **With the proxy on, the connector can read any ConfigMap of the tool credentials' namespace.** The namespace holds the tool Secrets and the catalogs alone, and a catalog holds no value.
- **A federated tool's token waits on the runtime.** A client of an earlier release sends no subject, so a Bot with a federated tool is answered `waiting_for_gateway` until its runtime sends one.
- **Each session tokens call asks the proxy once per tool.** A Bot declares at most 64 tools, and the call is bounded by interface 7's limits.
- **A tool's URL changes at every place,** naru included: it gains interface 8's path, which it lacked.

## Signs the decision was wrong

- **A catalog and its Secret disagree** often enough to show: a tool answered that the proxy answers `unknown_tool` past a moment, or one held unavailable that the proxy would issue.
- **A Bot waits on a catalog** the manager does not write, so its workspace answer and its model token are withheld for want of a view of its tools.
- **The API server's audiences change** without the chart's `apiAudiences` following, so a federated tool of one of them is answered.
- **The per-tool calls to the proxy** show in a renewal's latency.

## Rejected alternatives

- **A TokenReview of each subject:** it needs a ClusterRoleBinding to `system:auth-delegator`, against ADR 0091 decision 1 (the PM's Q1).
- **The connector reading the tool Secrets:** it would hold each `secretRef` tool's credential, which it has no use for (the PM's Q2).
- **The connector asking the proxy which tools a Bot has:** interface 8 has no such call, and adding one widens the issue surface for a list the manager already knows.
- **The place's own audiences taken from the chart alone:** the API server's issuer is the default of its `--api-audiences`, and the connector reads it already, so a chart value that misses it would leave a Bot able to have its API token sent out (the PM's Q3).
- **A tool issuer for the naru place:** as ADR 0100 rejects a model issuer there.
- **An absent catalog answered as a Bot of no available tool:** the Bot would run with its model token and none of its tools until the manager wrote the catalog, and its client would not know to ask again for them. A wait is what every client already handles (the PM's F1 on #1329).
- **WS-1 answering no tool while TOK-1 waits:** a runtime that reads WS-1 once would run without the Bot's tools, which is the race the wait closes (the PM's follow-up to F1 on #1329).
- **The proxy's `unknown_tool` answered as a refusal:** the write order leaves a moment where the catalog names a tool the proxy does not hold, and a refusal there would fail a renewal the next call answers (the PM's F2 on #1329).
