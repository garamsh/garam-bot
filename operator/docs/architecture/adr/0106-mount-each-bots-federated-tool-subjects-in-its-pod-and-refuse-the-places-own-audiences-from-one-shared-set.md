# ADR 0106: Mount each Bot's federated tool subjects in its Pod, and refuse the place's own audiences from one shared set

> Status: accepted
> Date: 2026-11-29

Append-only: once merged, the body below is not rewritten. A fact later found wrong is corrected in an appended note, not edited out; a revised decision is a new ADR that supersedes this one.

## Context

- **What is decided already.**
  - Interface 7's TOK-1: the session tokens call takes a subject for each tool the Workspace answer names `federated`, the bot's own token for that tool's audience. A federated tool with no subject is answered 503 `waiting_for_gateway`. The place must not issue a subject for an audience a service of its own accepts.
  - ADR 0103 decision 3: the connector holds a federated tool of such an audience unavailable. The audiences are interface 7's, the bot token server's, the model gateway's, the tool proxy's, the API server's ServiceAccount issuer, and each `--api-audience`.
  - ADR 0103 decision 4: the connector checks each subject as it checks the call's credential.
  - ADR 0105: the manager copies each Bot's tools where it is given `--tool-credentials-namespace`.
- **What is left open.** Nothing yet gives a Bot's process its subjects, so a Bot with a federated tool waits forever. The connector's set of own audiences lives in the connector alone, so a manager that issued subjects would keep a second list.
- **The split** on garam-bot#1213: the connector's tool issuer in #1329, the manager's copy in #1348 (ADR 0105), and this record with the runtime's subjects and mounts last. The PM settled Q1–Q3 below before the work began.

## Decision

1. **One package names the place's own audiences, and both the connector and the manager read it.**
   - **The package.** `internal/ownaudience`. `Of(workspace, botToken, api)` lists interface 7's audience, interface 6's, the model gateway's, the tool proxy's, and the API server's other audiences. `Holds(own, issuer, audience)` adds the API server's ServiceAccount issuer, which is read live.
   - **The connector** builds `PlaceAudiences` from `Of`, and holds a federated tool of an audience `Holds` names unavailable, as ADR 0103 decision 3 does.
   - **The manager** builds its set from `Of` with its own `--workspace-audience`, `--bot-token-audience` and a new repeatable `--api-audience`. The chart renders the manager's `--api-audience` from `toolProxy.apiAudiences`, the same list it renders the connector's from.
   - **The tests** check that each reads `Of`: the connector's `placeAudiences` and the manager's `toolAudiences` are each asserted equal to it.
2. **The manager mounts a subject only where it is given `--tool-credentials-namespace` (the PM's Q2).** That is where the chart runs the tool proxy, the only place a federated tool is ever issued. A Bot's Pod also gets no subject where the manager has no `--connector-url`, since its process reaches no connector to send one to.
3. **One projected volume holds every subject (the PM's Q3).**
   - **The volume.** `tool-subjects`, mounted read-only at `/var/run/secrets/garam-tools`. It holds one ServiceAccount token per federated tool of the Bot that decision 4 does not refuse: the tool's audience alone, 600 seconds, the file named by the tool. Its mode is `0440`, as the connector credentials' is. A tool's name is a DNS label, so it is a safe file name.
   - **The flag.** The runtime gets `--tool-subject-dir /var/run/secrets/garam-tools`. A Bot with no such tool gets neither the volume nor the flag.
   - **The runtime** reads each tool the Workspace answer names `federated` from that directory, under the tool's name, again for each session tokens call. It sends what it reads, trimmed, as `TokensRequest.subjects`. A missing or empty file means no subject, and the connector answers the call `waiting_for_gateway`. A file over TOK-1's 16 KiB is refused. With no subjects the call carries no body, as before. No subject reaches a log line, an error or the status.
4. **The manager gives no subject for an audience a service of the place's own accepts (the PM's Q1).**
   - **The check.** It reads the API server's ServiceAccount issuer from its discovery document, which the default `system:service-account-issuer-discovery` binding allows every ServiceAccount to read. It reads the issuer only for a Bot that declares a federated tool, and holds it once read, as the connector does. A failed read fails the reconcile, which is retried, and builds no Pod.
   - **The refused tool** gets no subject, so the connector holds it unavailable and the Bot sees it absent. The manager logs it once per Bot and tool, naming the tool and its audience, which is no secret.

## Consequences

- **A Bot's federated tool works end to end** where the tool proxy is on: the kubelet keeps its subject fresh, the runtime sends it, and the connector exchanges it at the proxy.
- **The manager and the connector cannot disagree on the own audiences** but through their flags, which the chart renders from one value.
- **The manager reads one more endpoint,** the API server's discovery document, once per process.
- **The warning on the Bot is a log line.** The manager records no events, and a Bot condition for a tool it does not run would mix two concerns.

## Signs the decision was wrong

- **A Bot's federated tool waits** although its Pod holds a subject file, or a Pod holds one of an audience of the place's own.
- **The kubelet refuses a Pod** because one projected volume holds many tokens, or a Bot of many federated tools strains token issuance.
- **The issuer the manager holds goes stale,** as during an issuer's rotation, and a subject of the old issuer is mounted.

## Rejected alternatives

- **A second list in the manager:** the two would drift. The PM asked for one shared function.
- **A volume per tool:** it multiplies the Pod's volumes by the tools for no gain, since all subjects share one lifetime and one mode.
- **Mounting subjects with the proxy off:** no federated tool is ever issued there, so each subject would be a bot's token sent nowhere.
- **The runtime refusing to start on a missing file:** the kubelet writes projected tokens as the Pod starts, and TOK-1's `waiting_for_gateway` already says what a missing subject means.
- **A TokenReview or a Bot condition for the refused tool:** the first needs `system:auth-delegator` (ADR 0103's Q1), and the second puts a tool's state in the Pod's condition.
