# ADR 0045: Interface 8 is a tool proxy at the place that issues its own token per tool and adds each tool's own credential

> Status: accepted
> Date: 2026-11-29

A record states one current decision and is kept current: update the body when the decision evolves; delete the record when the decision stops carrying meaning. History lives in git, not in the log.

## Context

- **What the workspace already does.**
  - Every tool is an MCP server outside the workspace (ADR 0035 decision 3).
  - A session's harness calls each tool at interface 2's `tools[].url`, with the token of `tools[].tokenFile` (TOOL-1). That token lives at most an hour, and the bot's process rewrites it (CRED-1).
  - Interface 7's TOK-1 answers a token per tool, which the connector obtains from an issuer at the place. No issuer exists, so a Bot that declares tools waits (ADR 0044 §Consequences).
- **What a Bot declares.** Interface 1's release 0.2.0 gives a `tools` entry its `server` and one of two credentials:
  - `secretRef`, a bearer token the place holds;
  - `federated`, an RFC 8693 exchange at the tool's own issuer.

  An entry with neither is the `garam` mode, which the broker's B6 serves later (garam-bot#1213).
- **Why the place cannot hand the credential over.** A tool's credential in a workspace breaks the design bar, as a provider's key there would: any code the harness runs can read it, and it outlives the session. So the place keeps it, and the workspace holds a token of the place's own.
- The PM approved this design on 2026-11-29, decisions 1 to 7, with decision 6 changed to the manager's copy. The approval is quoted on garam-bot#1213 (issuecomment-7248739454), and g4's operator ADR (garam-bot#1213) records decision 6.

## Decision

1. **Interface 8 is `api/tool-proxy/v1alpha1/`, with two surfaces, each below a base URL of its own.**
   - **The tool surface** is `<tool base>/tool-proxy/v1alpha1/tools/<tool>`. It passes MCP's Streamable HTTP transport through to the tool's server, with a tool token as a bearer.
   - **The issue surface** is `POST <issue base>/tool-proxy/v1alpha1/tool-tokens`. The place's issuer calls it with a credential of the place naming the issuer, and it answers a tool token for one bot's tool.
   - The two base URLs always differ, so a place admits the issuer alone to the issue surface at the network (T-2).
2. **It is an interface of its own, not more paths of interface 5.**
   - Its upstreams are many tools' servers, not one provider.
   - Its credentials are each tool's, not the organization's key.
   - A place may run one without the other.
   - **The issuer's credential has its own audience,** `garam-tool-proxy`, never the gateway's. So a credential one of them takes is refused by the other (ISS-1).
3. **A tool token names its bot, by uid, and its tool** (TOKEN-1). It lives at most an hour, and is checked by its proxy alone.
   - A call with another tool's token, or for a bot or tool the place no longer holds, is forbidden (CALL-2). So a Bot made again under its name, which has a new uid, reaches none of the earlier one's tools.
   - A `secretRef` tool's token outlives the proxy's restart (TOKEN-2), as the model token does.
4. **The proxy is a deputy that workspaces call, so it acts only where the place's declaration lets it** (SEC-3).
   - It refuses a tool whose `server` or `tokenURL` is not https or names its host by number.
   - It connects to no loopback, link-local, private or place-own address, checked on the address it dials after each lookup, so a name rebound to such an address reaches nothing (SEC-4). A place may allow addresses it serves tools on by intent. The proxy's own check and the place's egress policy are two layers. The check does not depend on how the place is deployed, and the policy holds even where an implementation's check fails.
   - A `secretRef` reaches it only from a Secret that opts in for the tool's server and its bot (interface 1's TOOL-2).
   - Its egress, a NetworkPolicy that keeps it from loopback, link-local addresses and the API server, is the place's: g4's operator ADR.
5. **The proxy adds the tool's own credential and forwards nothing of the workspace's** (CALL-3). The only headers forwarded are MCP's transport headers, beside the credential. A redirect is neither followed nor passed on (CALL-4), so the credential reaches the tool's `server` alone (SEC-2).
   - **`secretRef`.** The proxy reads the credential the place holds at each call, so a credential the place changes is sent next, and one it removes is answered 503.
6. **A federated tool's subject is the bot's own token, issued for the tool's audience**, as the design's decision 4 (F-b, garam-bot#1213) has it.
   - The bot's process sends it in interface 7's session tokens call, and the connector passes it in the issue call.
   - Interface 7's server takes it only as a JWT of exactly the tool's audience, of the calling bot's workload, living at most an hour (its TOK-1), and passes it on.
   - The proxy exchanges it at the tool's `tokenURL` before it answers (FED-1). It holds the exchanged token for the life of the tool token it issued with it (FED-2), and keeps the subject no longer than the exchange.
   - The tool's issuer sees the bot, `system:serviceaccount:<namespace>:<bot>` at a cluster, which is standard workload identity federation. No program at the place gains a right to mint a bot's token.
7. **The `garam` mode is answered `unsupported`** in this release. B6 adds it as a mode, a release of `v1alpha1`. The proxy holds no garam key.
8. **The reference implementation is `toolproxyfake`.** Its suite is a Go package, `conformance.Run`, which the reference's test runs in `make test`. The production implementation, `pkg/toolproxy`, will run the same suite from its own tests, so a PC's daemon can link it later.
9. **At a cluster**, the proxy is a program of its own in a namespace of its own, `toolProxy.namespace`. Where it reads a `secretRef` credential, which rights each program holds, and the proxy's egress, g4's operator ADR (garam-bot#1213) decides.

## Consequences

- The connector's issuer obtains a tool token for each tool a Bot declares. A Bot with only `secretRef` and `federated` tools no longer waits once the cluster runs the proxy (garam-bot#1213's last pull request).
- A tool token is a bearer within its hour: one read from a workspace can be presented from elsewhere until it expires, as a model token can.
- A federated tool's exchanged token is held in the proxy's memory. A restart loses it, and that tool's calls are answered 503 until the bot's next renewal, at most 40 minutes. That is an open question of interface 8.
- `v1` needs two production implementations passing the suite: the cluster's and the daemon's.

## Signs the decision was wrong

- **Tools' servers need headers CALL-3 drops** often enough that the allow list is read around. That would show the tool surface should have passed MCP's messages through by their own rules, not by an allow list.
- **A federated tool's 503 after a restart is met often enough** that bots lose their tools in practice. That would show the exchanged token belonged where a restart finds it, or the subject with the proxy.
- **Tools' issuers refuse an exchange with no client authentication** often enough that FED-1 serves few of them. That would show the place needed a client of its own at each issuer.
- **The two audiences are confused in practice,** an issuer configured with one audience for both programs. That would show the place needed one credential per program to be named apart in its configuration, and not only in its tokens.

## Rejected alternatives

- **The tool's credential in the workspace.** It breaks the design bar: a long-lived secret readable by every harness that runs there.
- **More paths of interface 5.** One program would hold the provider's key and every tool's credential, and one audience would admit an issuer to both. A place that runs one would have to run both.
- **The proxy mints the bot's token for the exchange** (F-a). That needs `create` on `serviceaccounts/token` in every watched namespace, which RBAC cannot narrow to the Bots' accounts, so the proxy could impersonate any workload there.
- **The proxy's own identity as the subject** (F-c). The tool's issuer would see the place, not the bot, and could not tell one bot's grants from another's.
- **The workspace token forwarded to the tool's server**, with the credential beside it. A server would hold a token the proxy takes, and could replay it to the proxy within its hour.
- **The exchanged token sealed into the tool token**, so it survives a restart. The workspace would hold the tool's credential, encrypted, and a leak of the proxy's key would open every workspace's.
