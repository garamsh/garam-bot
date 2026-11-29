# Tool proxy v1alpha1

The normative specification of garam-bot's interface 8, the tool proxy, at version `v1alpha1`. It is the protocol by which a workspace's harness calls a bot's MCP servers through its place's tool proxy, with a short-lived token for each tool. It is also the protocol by which the place's issuer obtains those tokens for a bot. The key words MUST, MUST NOT, SHOULD and MAY are used as RFC 2119 defines them. The schemas are `openapi.yaml` beside this file. The conformance tests are `conformance.md` beside this file.

## Contents
- Scope and implementations
- Transport
- The tools a place declares
- The issue surface
- Federated tools
- The tool surface
- Limits
- Secrets
- Versioning and compatibility
- Open questions

## Scope and implementations

- **Two callers, one proxy** (ADR 0045):
  - **the tool surface** is called by a workspace's harness, through interface 2's `tools[].url` and `tools[].tokenFile`;
  - **the issue surface** is called by the place's issuer of session tokens, interface 7's TOK-1, which hands each token on to the bot's process.
- **The proxy holds each tool's own credential.** It adds the credential to every call it forwards to that tool's server. No credential reaches a workspace, a harness, an answer of the proxy's own or a log (interface 1's TOOL-2, interface 2's CRED-1).
- **What the protocol carries:** a tool token for a bot and one of its tools, and that bot's calls to the tool's MCP server over MCP's Streamable HTTP transport, passed through. The proxy reads no MCP message.
- **The package is the schema:** its constants name `SpecRelease`, the paths, the headers, the error codes and the bounds (`doc.go`, `proxy.go`), and its types are the issue surface's bodies.

| Implementation | Place | State |
|---|---|---|
| `toolproxyfake` | none: its place is a map of bots it is given, and it checks credentials of a key it is given | the reference implementation, built, passing the suite in `make test` |
| `pkg/toolproxy` | a user's cluster, in the operator's `cmd/tool-proxy`, and later a PC's daemon | first production implementation, passing the suite over a place in memory in `make test`, and over the cluster's place in the operator's `make test` |

## Transport

- **T-1.** The proxy MUST serve HTTPS, TLS 1.2 at least. A caller MUST verify the proxy's certificate against the trust its place gives it, which interface 7's TRUST-1 answers to a workspace.
- **T-2.** Each surface is below an `https` base URL of its own, and the two MUST differ in host or port:
  - the tool surface below `<tool base>/tool-proxy/v1alpha1/`, `PathPrefix`, where interface 7's WS-1 answers each tool's URL;
  - the issue surface below `<issue base>/tool-proxy/v1alpha1/`, where `<issue base>` is the base URL the place gives its issuer.

  So a place admits the issuer alone to the issue surface at the network. Each surface answers a path that is no call of its own 404 `not_found`, the other surface's paths among them, and forwards it nowhere. A path is compared as the request carries it, byte for byte, neither decoded nor cleaned.
- **T-3.** Every refusal of the proxy's own, on either surface, is `ErrorBody`, `{"error": <code>, "error_description": <text>}`, with one of `Code`'s codes, of the media type `application/json`. A failure of the proxy's own is answered 503 `temporarily_unavailable`, an unparsable `server` among them. A tool server's own answer is no refusal of the proxy's, and passes as CALL-3 says.
  - **The issue surface's bodies are JSON,** and a request body is exactly one object. The proxy MUST answer 400 `invalid` to a request body that names a member it does not know, names a member twice, or carries anything after its object. Member names are compared case-sensitively. Both sides MUST ignore a member they do not know in an answer.
- **T-4.** A caller's token or credential is `Authorization: Bearer <value>`. The scheme is case-insensitive (RFC 6750).

## The tools a place declares

- **DECL-1.** The proxy serves the tools its place declares for each bot, which at a cluster are interface 1's `tools` entries of the Bot. Each tool has:
  - a name, unique within its bot;
  - `server`, the https URL of its MCP server;
  - its mode:
    - `secretRef`: a bearer token the place holds, which is the tool's credential;
    - `federated`: `{tokenURL, audience, scope}`, an exchange at the tool's issuer (FED-1);
    - `garam`: neither. A later release serves it (interface 1's TOOL-1).
- **DECL-2.** The proxy MUST hold a tool unavailable where its `server` or its `tokenURL` is not an `https` URL, or carries userinfo, `user:password@`, or names as its host an IP literal or a name whose last label does not begin with a letter, as `2130706433`, `127.1` and `0x7f000001` do, which some resolvers read as addresses. `CheckToolURL` is the check. Interface 1 admits none of them, so a place's declaration never names one, and a proxy that meets one is fed by a place that broke its rules. A URL with userinfo is held unavailable and never cleaned of it, since a proxy that stripped the userinfo would send where the place's declaration did not name, and one that sent it would authenticate with a credential FED-1 does not allow.
- **A tool the place holds unavailable** is absent from interface 7's WS-1 answer, so its issuer never asks for it. Among them are a `garam` tool until B6, a `secretRef` tool whose Secret does not opt in for its server and its bot (interface 1's TOOL-2), and a `federated` tool of an audience a service of the place's own accepts.
- **How a place holds them** is the place's own. At a cluster, g4's operator ADR (garam-bot#1213) decides it. The proxy reads a `secretRef` tool's credential at the place for each call, so a credential the place changes is the one sent next.

## The issue surface

| Call | Meaning |
|---|---|
| `POST <issue base>/tool-proxy/v1alpha1/tool-tokens` | A tool token for a bot's tool (ISS-2) |

| Status | Code | Meaning |
|---|---|---|
| 200 | — | `ToolToken` (ISS-2) |
| 400 | `invalid` | A body or member the specification refuses (T-3, ISS-2) |
| 401 | `invalid_credential` | The issuer's credential is missing, does not verify, has expired, names another audience or more than one, carries no `iat` or `exp`, or lives longer than an hour (ISS-1) |
| 403 | `forbidden` | The credential verifies and names no issuer the proxy serves (ISS-1) |
| 404 | `not_found` | A path that is no call of this table (ISS-3, T-2) |
| 405 | `invalid` | A method other than `POST` to `tool-tokens` (ISS-3) |
| 422 | `unknown_tool` | The place holds no such bot, or the bot declares no such tool (ISS-2) |
| 422 | `unsupported` | The tool's mode is one this release does not serve, `garam`, or the tool is held unavailable (ISS-2, DECL-2) |
| 429 | `temporarily_unavailable` | The issuer's limit is reached: try again after `Retry-After` (LIMIT-2) |
| 502 | `exchange_failed` | A federated tool's issuer refused or failed the exchange (FED-1) |
| 503 | `temporarily_unavailable` | The proxy cannot answer now: try again after `Retry-After` where it is given |

- **ISS-1.** Every call MUST carry a credential of the place naming its issuer, of the proxy's own audience alone (T-4): its `aud` is exactly that one audience.
  - **What the proxy refuses.** It MUST answer 401 `invalid_credential` to a credential that:
    - is missing;
    - is not signed by a key the proxy trusts for its place, or has been altered since it was signed;
    - has expired;
    - names another audience, or names its own with any other;
    - carries no `iat` or no `exp`;
    - lives longer than an hour.

    It MUST answer 403 `forbidden` to one that verifies and names no issuer it is configured to serve.
  - **Time.** The proxy reads a credential's `iat` and `nbf` with a leeway of at most 60 seconds, and its `exp` with none.
  - **At a cluster** the credential is the connector's projected ServiceAccount token, of the audience `garam-tool-proxy`, checked against the API server's keys.
    - It is never the model gateway's audience, so a credential one of them takes is refused by the other.
    - The proxy MUST serve exactly one issuer, `system:serviceaccount:<namespace>:<name>` of the connector, compared exactly with the token's `sub`.
- **ISS-2.** `POST .../tool-tokens` takes `TokenRequest`, `{"namespace": <ns>, "name": <name>, "uid": <uid>, "tool": <tool>, "subject": <token>}`. The members before `subject` are the bot's identity as the issuer resolved it, and the tool. It answers `ToolToken`, `{"token": <token>, "expiresIn": <seconds>}`.
  - **The identity and the tool are required,** and each is at most 253 bytes. A body missing one is answered 400 `invalid`.
  - **The bot is the place's.** The proxy MUST answer 422 `unknown_tool` where its place holds no bot of that namespace, name and uid, or the bot declares no tool of that name. A bot made again under its name has a new uid, so the earlier bot's tools are not the new one's.
  - **The mode.** A `garam` tool, and a tool DECL-2 holds unavailable, is answered 422 `unsupported`.
  - **The subject.** `subject` MUST be given for a `federated` tool and for no other, and is at most `MaxSubjectBytes`, 16 KiB. A body that breaks this is answered 400 `invalid`. A federated tool's token is issued as FED-1 says.
- **ISS-3.** A call is refused in this order, the first that applies answering:
  1. a path that is no call of the table, 404 `not_found`, and a method other than `POST` to `tool-tokens`, 405 `invalid`;
  2. the credential, 401 (ISS-1);
  3. the issuer, 403 (ISS-1);
  4. the issuer's limit, 429 (LIMIT-2);
  5. the body, 400 (T-3, ISS-2);
  6. the bot and the tool, then the mode and DECL-2, 422 (ISS-2);
  7. the subject, 400 (ISS-2);
  8. the exchange, 502 (FED-1).
- **TOKEN-1.** A tool token:
  - lives at most an hour, and `expiresIn` is at most 3600;
  - is of the proxy's own audience, and is checked by that proxy alone;
  - names its bot, by uid, and its tool, and grants nothing but that bot's calls of that tool on the tool surface;
  - is opaque to every other party. Its form is the proxy's.
- **TOKEN-2.** The proxy MUST go on accepting a token it issued for a `secretRef` tool, until the token expires, across its own restart. The bot's process renews its tokens after 40 minutes at most (interface 7's TOK-2), and a restart that voided them would leave the bot without its tools until then.
  - A proxy that rotates the key it signs tokens with MUST go on accepting the tokens the earlier key signed for at least `MaxTokenLife` after it stops signing with it.
  - A `federated` tool's token is held to FED-2 instead.

## Federated tools

- **FED-1.** For a `federated` tool, the proxy MUST exchange the request's `subject` at the tool's `tokenURL` before it answers, as RFC 8693 states. The exchange is a `POST` of `application/x-www-form-urlencoded` with:
  - `grant_type` `urn:ietf:params:oauth:grant-type:token-exchange`;
  - `subject_token`, the subject, and `subject_token_type` `urn:ietf:params:oauth:token-type:jwt`. The subject is the bot's own token, which interface 7's TOK-1 took only as a JWT of exactly the tool's audience, of the calling bot's workload, living at most an hour;
  - `audience`, the tool's audience;
  - `scope`, the tool's scope, where it has one;
  - `requested_token_type` `urn:ietf:params:oauth:token-type:access_token`.

  It carries no other member and no client authentication, and no header but `Content-Type` and those its HTTP transport sets. No header carries the subject.
  - **What is taken.** The answer is taken where it is 200 with a JSON body whose `access_token` is not empty and whose `token_type` is `Bearer` in any case. Any other 200, an empty `access_token`, another `token_type` such as `N_A`, or a body that is not JSON among them, is refused as below.
  - **What is refused.** Any other answer, a redirect among them, which the proxy MUST NOT follow, or an issuer that cannot be reached or does not begin its answer within `UpstreamHeaderTimeout` of the connection's start, as CALL-4 reads it, is answered 502 `exchange_failed`. The proxy issues no token then.
  - **The token's life.** The tool token MUST expire no later than the exchanged token. It lives at most the answer's `expires_in` where it is given, and at most an hour. An `expires_in` of 0 is taken as absent.
  - **The subject** MUST NOT be kept past the exchange, nor sent anywhere but the tool's `tokenURL`.
- **FED-2.** The proxy holds the exchanged token for the life of the tool token it issued with it, and sends it as the tool's credential (CALL-3). A new issue for the same bot and tool replaces it.
  - **No token outlives the exchange's hold.** A proxy that no longer holds the exchanged token, after its restart among other causes, MUST answer the tool's calls 503 `temporarily_unavailable`, and MUST NOT send them on. The bot's next renewal issues a token again.

## The tool surface

| Call | Meaning |
|---|---|
| `POST`, `GET`, `DELETE <tool base>/tool-proxy/v1alpha1/tools/<tool>` | MCP's Streamable HTTP transport, passed to the tool's server (CALL-3) |

| Status | Code | Meaning |
|---|---|---|
| any | — | The tool server's own answer (CALL-3) |
| 401 | `invalid_token` | The tool token is missing, was not issued by this proxy, has been altered, or has expired (CALL-2) |
| 403 | `forbidden` | The token is for another tool, or its bot no longer declares the tool (CALL-2) |
| 404 | `not_found` | A path that is no call of this table (CALL-1, T-2) |
| 405 | `invalid` | A method other than `POST`, `GET` and `DELETE` (CALL-1) |
| 413 | `too_large` | A body above `MaxRequestBody` (CALL-5) |
| 429 | `temporarily_unavailable` | The bot's limit is reached: try again after `Retry-After` (LIMIT-1) |
| 502 | `bad_gateway` | The tool's server answered a redirect, could not be reached, or did not begin its answer in time (CALL-4) |
| 503 | `temporarily_unavailable` | The proxy holds no credential for the tool now, or DECL-2 holds it unavailable (CALL-3, FED-2, DECL-2) |

- **CALL-1.** A tool's URL is `<tool base>/tool-proxy/v1alpha1/tools/<tool>`, and nothing follows it. The segment is the tool's name as interface 1 admits it, `IsToolName`: 1 to 63 of `a-z`, `0-9` and `-`, beginning and ending with a letter or a digit. Any other path is answered 404 `not_found`, a segment that is percent-encoded among them. A method other than `POST`, `GET` and `DELETE`, `CallMethods`, is answered 405 `invalid`.
- **CALL-2.** Every call MUST carry a tool token (T-4).
  - The proxy MUST answer 401 `invalid_token`, with `WWW-Authenticate: Bearer`, to a call with no token, a token it did not issue, a token signed by another key, one altered since it was signed, or one that has expired.
  - It MUST answer 403 `forbidden` to a token for another tool than the path's, and to a token whose bot the place no longer holds or no longer declares the tool for.
- **CALL-3.** For a call it takes, the proxy MUST:
  - forward it to the tool's `server`, with the call's method and body. The call's query is not forwarded;
  - send the server no header but these:
    - the call's `ForwardedHeaders`: `Content-Type`, `Accept`, `Mcp-Session-Id`, `Mcp-Protocol-Version` and `Last-Event-Id`;
    - `Authorization: Bearer <credential>`, the tool's own credential, the `secretRef` token the place holds now or FED-2's exchanged token;
    - those its HTTP transport sets, `Host`, `Content-Length`, `Transfer-Encoding`, `Accept-Encoding` and `User-Agent`.

    So the tool token, cookies, proxy and forwarding headers reach no server, and the proxy adds no header of its own, a caller's address among them. Its `Host` is the `server`'s own, never the call's. The call's trailers, which follow its body, are no header of the list and reach no server either;
  - send its own `User-Agent` and `Accept-Encoding`, or none, never the call's, so a harness's own header reaches no server;
  - answer with the server's status, body and headers, its 202 and its 404 among them, except `Set-Cookie`, `WWW-Authenticate` and the hop-by-hop headers, so `Mcp-Session-Id` reaches the harness. No informational (1xx) answer of the server, and no trailer of its answer, is passed on, so none of what is dropped reaches the harness before the answer or after its body. A server's `WWW-Authenticate` is dropped so that no harness starts an OAuth discovery at the tool's server, which the proxy, not the workspace, authenticates to;
  - pass a streamed answer (`text/event-stream`) on as each part arrives, unbuffered.

  A tool whose credential the place no longer holds, a `secretRef` Secret gone among other causes, or that DECL-2 holds unavailable, is answered 503 `temporarily_unavailable`, and the call is sent nowhere.
- **CALL-4.** The proxy MUST NOT follow a redirect a tool's server answers, nor pass it on. No call reaches a redirect's `Location`, so neither the call nor the tool's credential does. The answer is 502 `bad_gateway`. A server that cannot be reached, or does not begin its answer within `UpstreamHeaderTimeout`, 2 minutes, is answered the same. The time runs from the connection's start, so a server that never completes its TLS handshake, or never reads the call's body, is answered the same within it.
- **CALL-5.** A request body above `MaxRequestBody`, 4 MiB, is answered 413 `too_large`, and is sent nowhere, whether or not the call states its `Content-Length`. A body of 4 MiB or less MUST NOT be refused for its size.
- **CALL-6.** An answer broken after the proxy has begun it, a server's hang-up in the middle of a stream among them, MUST end abnormally: the proxy ends the connection, or the HTTP/2 stream, so the harness reads a broken answer.
- **CALL-7.** A call is refused in this order, the first that applies answering:
  1. the path, 404, and the method, 405 (CALL-1);
  2. the token, 401 (CALL-2);
  3. the tool and its bot, 403 (CALL-2);
  4. the bot's limit, 429 (LIMIT-1);
  5. the body's size, 413 (CALL-5);
  6. the credential, or a tool DECL-2 holds unavailable, 503 (CALL-3, FED-2, DECL-2).

## Limits

- **LIMIT-1.** The proxy MUST limit each bot's calls of the tool surface. A call past the limit is answered 429 `temporarily_unavailable` with `Retry-After`, a whole number of seconds of at least 1, and is sent nowhere. No bot's calls take from another bot's.
- **LIMIT-2.** The proxy MUST limit the issue surface's calls of each issuer. A call past the limit is answered 429 `temporarily_unavailable` with `Retry-After`, a whole number of seconds of at least 1.
- **Their size** is the proxy's to choose, and MUST leave room for a harness's course of calls and an issuer's renewals, one call per tool of every bot it serves.

## Secrets

- **SEC-1.** Neither side may write a tool's credential, a tool token, a subject, an exchanged token, an issuer's credential or a call's content to a log, a metric, an event, a status or a refusal: each MUST NOT. A refusal names its reason, never the token or the credential.
- **SEC-2.** The proxy MUST send a tool's credential to that tool's `server` alone, and a subject to that tool's `tokenURL` alone.
- **SEC-3, the confused deputy.** Workspaces, which run code the place does not trust, call the proxy, and the proxy holds credentials they must not. So it acts only where the place's declaration lets it:
  - it holds a tool unavailable whose `server` or `tokenURL` is not https or names its host by number (DECL-2), so a declaration cannot aim it at an address of the place's own network by number;
  - it connects to no address of the place's own network by name either (SEC-4);
  - a `secretRef`'s credential reaches it only from a Secret that opts in for that tool's server and that bot (interface 1's TOOL-2), so a Bot cannot have another Secret of its namespace sent to a server of its choosing, nor use one meant for another Bot;
  - its egress is limited by its place to the tools' servers and issuers, with no loopback, no link-local address and not the API server. At a cluster that is a NetworkPolicy, which g4's operator ADR (garam-bot#1213) decides.
- **SEC-4, the address it dials.** The proxy MUST NOT connect to a tool's `server` or `tokenURL` at an address that is not global unicast, that is private, or that is of a special-purpose range no public server is at. Among them:
  - loopback, `127.0.0.0/8` and `::1`, and unspecified, `0.0.0.0/8` and `::`;
  - link-local, `169.254.0.0/16` and `fe80::/10`, the cloud metadata services among them;
  - private, `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16` and `fc00::/7`;
  - multicast and broadcast;
  - special-purpose: shared address space `100.64.0.0/10`, `192.0.0.0/24`, benchmarking `198.18.0.0/15` and `2001:2::/48`, the documentation ranges, reserved `240.0.0.0/4`, discard-only `100::/64`, ORCHID, and the deprecated site-local `fec0::/10`;
  - the 6to4 and Teredo ranges, `2002::/16` and `2001::/32`, refused outright, since the IPv4 end they relay to is not the proxy's to check;
  - one of the ranges the place gives it as its own, at a cluster its Service range and its Pod range.

  An IPv4 address mapped into IPv6 is read as the IPv4 address it maps. One embedded in NAT64's well-known prefix `64:ff9b::/96`, in a `/96` of its local-use range `64:ff9b:1::/48`, or in an IPv4-compatible address of `::/96`, is checked as that IPv4 address too, so a NAT64 route to a public server is taken and one to the place's own network is not. `RefusedPrefixes` lists the special-purpose ranges and `CheckDialAddress` is the check.
  - **It checks the address it dials.** The check is made on each connection, on the address the proxy is about to connect to after the name has been resolved, never on the name or on an earlier lookup. So a name that resolves to such an address, at the first lookup or after a DNS rebinding, reaches nothing.
  - **No HTTP proxy.** The proxy connects to the tools' servers and issuers directly, through no HTTP proxy, so the address it checks is the one it reaches.
  - **The answer.** A call refused this way is answered as CALL-4 answers a server that cannot be reached, 502 `bad_gateway`, and an exchange as FED-1 answers an issuer that cannot be reached, 502 `exchange_failed`. Nothing is sent.
  - **An allow-list.** A place MAY configure addresses the proxy connects to despite this, for a tool it serves on its own network on purpose. The suite configures the reference to allow its own loopback servers (`conformance.md`).

## Versioning and compatibility

- **A release of `v1alpha1` may add:**
  - a mode, `garam` first, with what its issue takes;
  - a member of an answer;
  - an error code.

  A caller ignores an answer member it does not know (T-3).
- **A new version is required** to:
  - remove or rename anything, or change a path;
  - make a request member or header required;
  - change what a status means;
  - widen TOKEN-1's life or reach.

  A new version is served at a new path, beside the earlier one while callers move.
- **A new requirement of the proxy** that no conforming caller relies on, a tightening, is a release. One a caller must act on is a new version. Release 0.2.0 is one, of the three below (cdp#605):
  - CALL-3's call trailers, its `Host`, and the server's 1xx answers and trailers. No conforming caller relies on a trailer or an informational answer passing through, which MCP's Streamable HTTP does not use, and a server was never to see a `Host` that is not its own;
  - CALL-4's time running from the connection's start, which the earlier wording left open. A caller meets a 502 where a proxy waited longer on a server that stalled, which it met no answer from before;
  - DECL-2's userinfo. Interface 1 admits none, so no declaration a conforming place makes names one.
- **VER-1.** Each release has a number, `SpecRelease` in this package, from `0.1.0`, and the `api/` module's tag moves with every release.
- **A deprecated element** is marked so here and in its Go doc comment, stays in its version, and is removed only by a new version.
- **The first stable version, `v1`,** needs two production implementations passing the suite: the cluster's and the daemon's.

## Open questions

- **The `garam` mode.** Who presents garam's tool tokens, bound to the bot's process key (garam ADR-0191), is the broker's B6 (`bot-system.md` §External apps).
- **A federated token across a restart.** FED-2 answers a federated tool's calls 503 until the next renewal, up to 40 minutes, where a restart lost the exchanged token. Whether the issuer asks again sooner on a 503, or the proxy keeps exchanged tokens where a restart finds them, is not decided.
- **Client authentication at a tool's issuer.** FED-1 sends none, so an issuer that requires it is not served in this release.
- **A token bound to its workspace.** A tool token is a bearer within its hour, as interface 5's model token is.
- **Revoking a token.** A deleted Bot's tokens are refused at the next call (CALL-2), since the place no longer holds the bot. A `federated` tool's exchanged token stays valid at its issuer until it expires.
