# ADR 0103: Obtain each Bot's tool tokens at the connector from the chart's tool proxy, over a catalog of its tools that holds no credential

> Status: accepted; supersedes in part ADR-0100 decision 7, for the Pod place's tool issuer, and ADR-0101 decisions 1, 6 and 9, for the proxy's disruption budget and the connector's rights in the proxy's two namespaces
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

## Decision

1. **The Pod place has a tool issuer where the chart's tool proxy is on, and the naru place has none.**
   - **The issuer.** `internal/workspaceaccess/proxyissuer` posts each tool's interface 8 `TokenRequest` to `https://garam-tool-proxy.<proxy namespace>.svc:8444`, the issue surface, with the connector's projected ServiceAccount token of the audience `garam-tool-proxy`, which the chart mounts for 600 seconds. It sends a federated tool's subject with that tool's request alone.
   - **The proxy's trust.** The issuer verifies the proxy against the roots of its trust ConfigMap alone, and follows no redirect, so neither the credential nor a subject reaches anything but the proxy. Acquire answers those roots as each tool's `trust` (TRUST-1). The roots are read and held as the model issuer's are (ADR 0100 decision 7), by one package both issuers use, `internal/workspaceaccess/issuertrust`.
   - **The naru place** has no tool issuer in v1, for the reason ADR 0100 decision 7 gives for its model issuer: a credential of the chart's proxy's audience sent to a proxy outside the chart could be replayed against the chart's own. So a naru Bot that declares a tool is answered `waiting_for_gateway`, as before.
   - **Without the chart's proxy,** the chart mounts no credential and no place has a tool issuer, as before.
2. **A Bot's tool catalog is a ConfigMap `garam-tools-<Bot UID>` in the tool credentials' namespace, and the connector reads it alone.**
   - **What it holds.** The Bot's namespace, name and UID, and each tool the place holds available for it, with its mode, `secretRef` or `federated`, and a federated tool's audience. Never a credential, a server or a token URL. `internal/toolcatalog` is its form, which the manager writes and the connector reads.
   - **Who writes it.** The manager, beside the Bot's Secret, with the pull request that writes the Secret. Until then no catalog exists.
   - **How the connector reads it.** By name, at each acquire, read and session tokens call. A catalog absent, of another form, or naming another Bot than the call's names no tool.
3. **WS-1's tools are those the Bot declares and its catalog names, less a federated tool of the place's own audiences.**
   - **The place's own audiences** are `garam-workspace`, `garam-connector`, `garam-model-gateway` and `garam-tool-proxy`, the API server's ServiceAccount issuer as its discovery answers it, and each `toolProxy.apiAudiences`, which the chart passes as `--api-audience`.
   - **A tool's URL** is the place's tool proxy URL and interface 8's `ToolsPath`, `/tool-proxy/v1alpha1/tools/<name>`, at every place. That is the path the proxy serves a tool at.
   - **Where the place has no tool issuer,** WS-1 answers each tool the Bot declares, with no audience, as before.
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

- **Until the manager writes catalogs, the Pod place holds every tool unavailable.** With the proxy on, a Bot that declares tools is answered none of them, and gets its model token, where it was answered `waiting_for_gateway`.
- **With the proxy on, the connector can read any ConfigMap of the tool credentials' namespace.** The namespace holds the tool Secrets and the catalogs alone, and a catalog holds no value.
- **A federated tool's token waits on the runtime.** A client of an earlier release sends no subject, so a Bot with a federated tool is answered `waiting_for_gateway` until its runtime sends one.
- **Each session tokens call asks the proxy once per tool.** A Bot declares at most 64 tools, and the call is bounded by interface 7's limits.
- **A tool's URL changes at every place,** naru included: it gains interface 8's path, which it lacked.

## Signs the decision was wrong

- **A catalog and its Secret disagree** often enough to show: a tool answered that the proxy answers `unknown_tool`, or one held unavailable that the proxy would issue.
- **The API server's audiences change** without the chart's `apiAudiences` following, so a federated tool of one of them is answered.
- **The per-tool calls to the proxy** show in a renewal's latency.

## Rejected alternatives

- **A TokenReview of each subject:** it needs a ClusterRoleBinding to `system:auth-delegator`, against ADR 0091 decision 1 (the PM's Q1).
- **The connector reading the tool Secrets:** it would hold each `secretRef` tool's credential, which it has no use for (the PM's Q2).
- **The connector asking the proxy which tools a Bot has:** interface 8 has no such call, and adding one widens the issue surface for a list the manager already knows.
- **The place's own audiences taken from the chart alone:** the API server's issuer is the default of its `--api-audiences`, and the connector reads it already, so a chart value that misses it would leave a Bot able to have its API token sent out (the PM's Q3).
- **A tool issuer for the naru place:** as ADR 0100 rejects a model issuer there.
