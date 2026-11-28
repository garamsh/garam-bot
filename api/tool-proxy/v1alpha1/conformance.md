# Tool proxy v1alpha1 conformance

The tests a proxy implementing `README.md` must pass, each named and mapped to the requirements it holds.

- **What no suite holds.** T-1's verification and VER-1 are the callers' and the package's.
- **What the suite holds of the secrets.** SEC-1 and SEC-2 are held as far as an answer and a forwarded call show them. No refusal carries a credential, a token or a subject, and no tool's server or issuer is sent another tool's. What a proxy writes to its logs is held by each implementation's own tests.

## The suite

The suite is the package `conformance/` beside this file. `conformance.Run(t, subject)` runs it from a Go test of the implementation. It reaches a proxy only through its two surfaces and the `Subject` below, never through its internals.

- **One proxy per case.** `Subject.Start` starts a proxy for each case, given `Place`, the roots of the suite's tool servers and issuer, which the proxy trusts for its upstreams. It answers `Proxy`:
  - **the surfaces:** each surface's base URL, which must differ (T-2), and a client trusting the proxy's certificate;
  - **the place:** `Credential`, a credential of the place naming an issuer, as `CredentialOptions` shapes it; `SetBot` and `RemoveBot`, the bots the place holds and the tools they declare (DECL-1); and `SetSecret`, a `secretRef` tool's credential, changed or removed;
  - **the proxy's own:**
    - `Restart`, which restarts the proxy as its place does. A nil `Restart` skips TOKEN-2's and FED-2's cases;
    - `Advance`, which moves its clock for tokens, credentials and limits;
    - `Limits`, each bot's and each issuer's burst, read and never assumed.
- **The suite's upstreams.** The suite runs each case's tool servers and federated issuer itself, so it reads what reached them and scripts their answers:
  - **the tool servers** are at `/mcp/<tool>` of one TLS server, and record each call's method, path, query, headers and body. Unscripted, a server answers as an MCP server answers `initialize`, with `Mcp-Session-Id`, a cookie and a header of its own. Its next answer can be scripted as a redirect, a stream held after its first event, a stream hung up after it, or a hang-up with no answer;
  - **the issuer** is at `/token` of another, and records each exchange's path, form and headers. It answers an RFC 8693 token, `exchanged-tool-credential-<n>` for its n-th, with the `expires_in` the case sets, or a 400, or a redirect.
- **The bots of a case.** Each case places bots of its own. Each bot declares four tools: two `secretRef` tools, `github` and `search`; a `federated` tool, `deploy`; and a `garam` tool, `calendar`.
- **Running it.** `toolproxyfake`'s `TestReference` runs it against the reference in `make test`. Each surface is served on a TLS listener of its own, and `Restart` makes the proxy again from the same signing key and place.

## Requirements and their tests

Each test is a subtest of the implementation's test, named `<requirement>/<case>`.

| Requirement | Tests |
|---|---|
| T-1 | Every case: the suite reaches the proxy over TLS through the client its subject gives |
| T-2 | `T-2/each surface answers the other's paths and any other 404, and sends nothing on`. `Run` refuses a subject whose surfaces share a base URL |
| T-3 | `T-3/a body naming a member it does not know, one twice, or more than one object is refused`. Every refusal must be `ErrorBody` with a code of `Codes` |
| T-4 | `T-4/the Bearer scheme is taken in any case` |
| DECL-1 | Every case: the bots and tools the subject's place holds. The `secretRef` credential read for each call is `CALL-3/a secretRef credential the place changes is the one sent next, …` |
| ISS-1 | `ISS-1/an issuer's credential that is missing, foreign, altered, expired, of another audience or past an hour is refused`, with the model gateway's audience as the other one; `ISS-1/a credential naming no issuer the proxy serves is forbidden` |
| ISS-2 | `ISS-2/a request missing a member or above its bounds is refused`, `ISS-2/a bot the place does not hold, one made again, or a tool it does not declare is unknown`, `ISS-2/a garam tool is unsupported`, `ISS-2/a subject for a tool that is not federated, or none for one that is, is refused` |
| ISS-3 | `ISS-3/the issue surface refuses its path and method, then the credential, then the issuer, then the body` |
| TOKEN-1 | `TOKEN-1/a token lives at most an hour and is refused once it expires`. A token's bot and tool are `CALL-2/a token of another tool, …` |
| TOKEN-2 | `TOKEN-2/a secretRef tool's token issued before a restart is taken after it`. Its rotation rule has no case: a proxy rotates on its own schedule, which the subject does not reach |
| FED-1 | `FED-1/a federated tool's subject is exchanged as RFC 8693 states, and the exchanged token is the tool's credential`, `FED-1/an exchange refused, redirected or unreachable is answered exchange_failed and issues nothing`, `FED-1/a federated tool's token expires no later than its exchanged token`. That the subject is not kept is the implementation's tests' |
| FED-2 | `FED-1/a federated tool's subject is exchanged …`: two calls, one exchange. `FED-2/a federated tool whose exchanged token is lost is answered 503 and sent nowhere until it is issued again` |
| CALL-1 | `CALL-1/a path below a tool, a path of no tool and another method are refused and sent nowhere` |
| CALL-2 | `CALL-2/a call with no token, one not issued, one altered or one expired is refused with a Bearer challenge`, `CALL-2/a token of another tool, or of a bot or tool the place no longer holds, is forbidden` |
| CALL-3 | `CALL-3/a call is forwarded with its method and body, no header but MCP's own, the tool's credential and the transport's`, `CALL-3/the server's answer is passed on with its status and headers, its cookies dropped`, `CALL-3/a streamed answer is passed on as each part arrives`, `CALL-3/a secretRef credential the place changes is the one sent next, and one it removes is answered 503` |
| CALL-4 | `CALL-4/a server's redirect is answered 502 and no call reaches its Location, nor does a hang-up` |
| CALL-5 | `CALL-5/a body above 4 MiB is refused and sent nowhere, and one of 4 MiB is forwarded` |
| CALL-6 | `CALL-6/a server that hangs up in the middle of a stream breaks the answer off` |
| CALL-7 | `CALL-7/the tool surface refuses the path and method, then the token, then the tool` |
| LIMIT-1 | `LIMIT-1/a bot past its limit is answered 429 alone, and sent nowhere` |
| LIMIT-2 | `LIMIT-2/an issuer past its limit is answered 429` |
| SEC-1, SEC-2 | `SEC-1/no answer of the proxy's own carries a credential, a token or a subject`. `CALL-3/a call is forwarded …` and `FED-1/a federated tool's subject is exchanged …`: no tool's server is sent the tool token or the subject, and each is sent its own tool's credential alone |
| VER-1 | `SpecRelease` in this package, read by review |
