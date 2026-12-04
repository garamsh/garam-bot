# cluster-connection v1alpha1

The protocol between garam's connection service (the server) and a connector running in a user's cluster (the client): registration, key rotation, declarations sent to the cluster, and reports sent back. Decided in ADR 0087 to ADR 0092 of `garamsh/garam-bot-operator`. The schemas are `openapi.yaml` beside this file. The conformance tests are `conformance.md`.

The key words MUST, MUST NOT, SHOULD and MAY are used as RFC 2119 defines them. Each requirement carries an identifier that `conformance.md` maps to a test.

## Status and tier

- **Version:** `v1alpha1`, pre-stable.
- **Implementations it must admit from the start:**

  | Side | Production | Reference |
  |---|---|---|
  | Server | garam's connection service, in `garamsh/garam` | An in-memory server, in `reference/` beside this file |
  | Client | The connector, `operator/cmd/connector` in this repository | The server suite's own client, in `conformance/internal/wire/` beside this file |

  The reference server, the connector and the server suite's own client are built. garam's connection service is not.

- **What `v1` needs:** two production server implementations and two production client implementations that pass `conformance.md`.

## Terms

- **Server:** whatever serves this protocol for garam. Where garam serves it is garam's to decide.
- **Client:** a connector. One client is one cluster record of one organization.
- **Cluster record:** the garam resource `grn:<org>/iam/<type>/<id>` that the client authenticates as. garam's is `grn:<org>/iam/instance/<id>`. A client reads nothing of the GRN but its organization.
- **Declaration:** one object of a declared kind, written in garam and placed on one cluster record. It has an identifier and a generation.
- **Declared kinds:** the kinds of garam-bot's interface 1 at its `v1alpha1`, Bot, Workspace, WorkspaceClass and BotPool, and no others.
- **Owner:** `garam` or `cluster`, carried on every object by interface 1's managed-by marker. A garam-owned object's marker also names the cluster record that applied it, by GRN, beside the declaration's identifier and generation.
- **Own object:** for a client, a garam-owned object whose marker names its own record, or a cluster-owned object in a namespace whose claim names its release (CLAIM-2).

## Transport

- **T-1.** Every request MUST be made by the client, over HTTPS. The server MUST NOT open a connection to the client. The client MUST NOT open a socket that garam, or anything outside the cluster, connects to for this protocol. A listener of another interface, which only the place's own policy admits clients to, is not this protocol's concern.
- **T-2.** The client MUST verify the server against the trust root it was configured with. It MUST NOT trust a root carried in any answer.
- **T-3.** Every path in this document is relative to the base URL the client is configured with. It begins `/cluster-connection/v1alpha1/`.
- **T-4.** Bodies are JSON (`application/json`). Both sides MUST ignore a member they do not know.
- **T-5.** An error answer carries `{"error": <code>, "message": <text>}`. A client MUST act on the HTTP status when it does not know the code.
- **T-6.** On 429 the client MUST wait at least the `Retry-After` the server sent, up to 60 seconds: a `Retry-After` of more than 60 seconds is waited as 60. It then sends the same request, and a server that needs longer answers 429 again. On 5xx or no answer it MUST wait at least 1 second, doubling to at least 60 seconds, before the same request.

## Registration

`POST /cluster-connection/v1alpha1/registrations`, with no `Authorization` header.

- **REG-1.** The request carries `registrationToken` and `jwk`, the public half of an RSA key of at least 3072 bits as an RFC 7517 JWK. It also carries `connector.version`.
- **REG-2.** The client MUST generate the key itself. It MUST NOT send the private half in this request or any other.
- **REG-3.** A request whose `registrationToken` the server parses spends that token, whatever the outcome.
- **REG-4.** The server MUST answer a spent, expired or unknown token with one answer: 401 `registration_refused`.
- **REG-5.** A token MUST NOT be accepted more than one hour after it was minted.
- **REG-6.** On success the server answers 201 with `cluster` (the record's GRN), `clientId` and `tokenUrl`. From then on the JWK is the record's only live key, and every key the record held before is withdrawn.
- **REG-7.** The client MUST NOT retry a registration with the same token after any answer but 429, or after no answer. It reports the failure and waits for a new token. After a 429 it waits as T-6 says and retries.
- **REG-8.** The server MUST mint a registration token with at least 128 bits from a cryptographically secure random source. It SHOULD bound registration requests per source address. A server that bounds them MUST answer past the bound with 429 before reading the token, so a 429 spends nothing.

## Authentication

- **AUTH-1.** Every request but registration MUST carry `Authorization: Bearer <token>`. The token is one the client exchanged at `tokenUrl`, under garam's `machine-token.v2`, by a `private_key_jwt` assertion signed RS256 with a live key of its record. The header's `kid` is the key's RFC 7638 thumbprint. `iss` and `sub` are `clientId`, and `aud` is `tokenUrl`.
- **AUTH-2.** The server MUST read, on every request, that the token is live, that its cluster record exists and that the key it was exchanged under is live. A request failing any of these MUST be answered 401.
- **AUTH-3.** On a 401 the client MUST exchange once more and repeat the request once. A second 401 is reported and backed off as T-6 says.
- **AUTH-4.** A token of a cluster record MUST reach only this protocol's routes and the bot-token mint garam names for a cluster. Every other machine operation MUST refuse it.
- **AUTH-5.** The bot-token mint MUST refuse a cluster record's token for a bot that is not placed on that record by a live declaration, with 400 `invalid_request` or `invalid_grant`. It MUST answer an `actor_token` that does not authenticate (AUTH-2) with 401 `invalid_token` and `WWW-Authenticate: DPoP error="invalid_token"`, so the client mints a fresh token of its own and asks once more (interface 6 BOT-2). A form it refuses is answered 400.

## Key rotation

`POST /cluster-connection/v1alpha1/clusters/self/keys`

- **ROT-1.** The request carries `jwk`, the successor's public half, and two compact JWS, each signed RS256 with claims `iss` and `sub` equal to `clientId`, `aud` equal to this route's absolute URL, a fresh `jti`, and `exp` at most 60 seconds after `iat`:
  - `authorization`, signed by a live key of the record. Its header `kid` is that key's thumbprint, its `typ` is `key-rotation+jwt`, and its claim `jkt` is the successor's RFC 7638 thumbprint.
  - `proof`, signed by the successor. Its header `kid` is the successor's thumbprint and its `typ` is `key-proof+jwt`.
- **ROT-2.** The server MUST refuse the request with 400 `invalid_proof` when either JWS fails to verify, names another audience, has expired or repeats a `jti`, when `authorization` is signed by a key that is not live on the record, or when its `jkt` is not the thumbprint of `jwk`. The bearer token alone MUST NOT rotate a key.
- **ROT-3.** On success the server answers 201 with the successor's `kid` and `predecessorRetiresAt`, the time the predecessor stops being live. Until then both keys are live.
  - The deadline is 24 hours away at least, except for a predecessor that already has an earlier one. A predecessor has one when an earlier rotation set it and that rotation's successor was since revoked.
  - The server MUST keep that earlier deadline, and MUST NOT move any deadline later. `predecessorRetiresAt` is the deadline the predecessor has, never a time the server does not hold it to. A rotation therefore never lengthens a key's life.
- **ROT-4.** A request whose `jwk` a rotation made live, and which is still live on the record, MUST be answered as its first success was, with the same `kid` and `predecessorRetiresAt`, provided `authorization` and `proof` verify as ROT-2 requires. A repeat carries freshly signed JWSs, with new `jti` values. A request whose `jwk` is any other key the record has held, the key registration bound included, MUST be answered 400 `invalid_request`. Otherwise, when the record already holds two live keys, the server MUST answer 409 `too_many_keys`.
- **ROT-5.** The client MUST store the successor before it sends the request. It signs with the successor once an answer arrives. When no answer arrives, or the answer is 409, it MUST try an exchange with the successor before trying anything else. An exchange that succeeds means the rotation took place. When it fails, the client repeats the rotation with fresh JWSs after a lost answer. After a 409 it keeps signing with its predecessor and reports the failure, since another key it did not send is live on the record.

## Declarations

`GET /cluster-connection/v1alpha1/clusters/self/declarations?after=<cursor>&wait=<seconds>`

- **DECL-1.** `after` is an opaque cursor from an earlier answer. With no `after`, the server answers the full set: every live declaration placed on the record, each as `apply`, with `full: true`.
- **DECL-2.** With `after`, the server answers the changes written after that cursor, in the order they were written. Each change is `apply`, carrying the whole object, or `delete`, a tombstone carrying the identifier.
- **DECL-3.** When a change exists after the cursor, the server MUST answer at once. Otherwise it MUST hold the request up to `wait` seconds and answer as soon as a change is written. `wait` is from 0 to 50 and defaults to 50.
- **DECL-4.** An answer with no change carries the same cursor and an empty `changes`.
- **DECL-5.** An answer MAY carry `more: true`. The client then asks again at once with the new cursor. A full set is complete only at the answer with `more` absent or false.
- **DECL-6.** The server MUST keep a tombstone for at least 30 days. It records, per cluster record, the latest position up to which it has purged tombstones. A cursor at or before that position MUST be answered 410 `cursor_expired`, whether or not any tombstone remains. The client then reads the full set.
- **DECL-7.** A declaration's object carries `apiVersion`, `kind`, `metadata.namespace`, `metadata.name` and `spec`. Its `kind` MUST be a declared kind. The server MUST NOT store or send any other.
- **DECL-8.** A declaration's object MUST NOT carry a secret value. A secret is named only as `<secret-name>/<key>`, in the object's own namespace. The secret's name is a DNS-1123 subdomain, and the key matches `[-._a-zA-Z0-9]+` and is neither `.` nor `..`.
- **DECL-9.** A declaration's object MUST NOT name a container image. Images are the cluster's configuration.
- **DECL-10.** Applying is idempotent by `(id, generation)`. The client MUST NOT apply a generation lower than the one it has applied for that identifier, and MAY skip one it has already applied.
- **DECL-11.** The client applies an `apply` change as an object owned by `garam`, whose marker carries its own record's GRN and the declaration's identifier and generation. It MUST NOT apply one whose namespace and name are held by any object other than its own garam-owned object for that identifier. That covers a cluster-owned object and a garam-owned object of another record. It reports the change as `conflict` instead.
- **DECL-12.** The client MUST NOT apply a change that breaks DECL-7, DECL-8 or DECL-9, and reports it as `invalid`. It also reports a change for a namespace it does not watch as `namespaceNotWatched`.
- **DECL-13.** The client deletes a garam-owned object only on a `delete` change for its identifier. It MUST NOT delete an object because a full set does not name it. It reports such an object as `orphaned` instead.
- **DECL-14.** The client MUST NOT change or delete a cluster-owned object, or a garam-owned object of another record, on any change.
- **DECL-15.** A client configured to report only applies nothing and deletes nothing, and still reports.
- **DECL-16.** A client loses a tombstone it has not carried out when it reads a full set, at a restart or after a 410 (DECL-6), and the object it names is then reported `orphaned`. The server tells that orphan from one it never asked to delete:
  - when it accepts a report (REP-5) naming a garam-owned object with `orphaned: true` and the `declarationId` of a declaration it has deleted on this record, it writes a `delete` change for that identifier again, with a generation past the last it wrote for it. It writes one such change per identifier per accepted report;
  - it writes none for an orphan whose declaration it never deleted, whether the declaration is live or was never placed on the record (REP-8), and none for an identifier whose deletion it no longer holds. Such an orphan stays reported and in place (DECL-13).

  The client needs no rule of its own: the re-sent tombstone is a `delete` change for the identifier, which DECL-13 has it carry out in the claimed namespaces, and the object's marker names the identifier.

## Namespace claims

- **CLAIM-1.** A namespace's claim is a `coordination.k8s.io` Lease named `garam-connector-claim` in it. Its `holderIdentity` names one release of the client, as `<release-namespace>/<release-name>`, the identity the client is configured with. The claim is created and deleted by whatever installs the client: the connector chart renders it, so `helm uninstall` removes it. It has no duration and never expires.
- **CLAIM-2.** The client MUST NOT create, update or delete a claim. It acts in a watched namespace only while that namespace's claim exists and names its own release. In any other watched namespace, it applies nothing, deletes nothing and reports nothing, and lists the namespace as `claimedElsewhere`.
- **CLAIM-3.** The claim coordinates releases the cluster's administrator installed. It is not a security boundary. What keeps one record from changing or reporting another record's garam-owned objects is the record's GRN in their marker (DECL-11, DECL-14, REP-1).

## Reports

`POST /cluster-connection/v1alpha1/clusters/self/reports`

- **REP-1.** A report is the client's whole view, never a delta. It carries:
  - `observedAt`, when the client observed the view;
  - `connector`, with its `version`, its `mode` (`apply` or `reportOnly`), the `namespaces` whose claim names its release, and the watched namespaces it found `claimedElsewhere`;
  - `declarations`, the outcome of each identifier the client last received: `applied`, `conflict`, `invalid` or `namespaceNotWatched`, with the generation and a message;
  - `objects`, every own object (see Terms) of a declared kind in the namespaces whose claim names its release.
- **REP-2.** Each object carries `apiVersion`, `kind`, `namespace`, `name`, `uid`, `owner`, `generation` and `status`. A garam-owned object also carries its `declarationId` and `orphaned`. A cluster-owned object also carries its `spec`.
- **REP-3.** A report MUST NOT carry a Secret, a ConfigMap, or any object of a kind that is not declared. A secret is named only as DECL-8 names it.
- **REP-4.** The client MUST send a report within 10 seconds of a change it observed, and at least every 5 minutes. It MUST NOT send a report while an earlier one is unanswered, unless it has given that request up.
- **REP-5.** The server answers 204 to a report it accepts. It keeps the report it accepted last, whatever its `observedAt`: `observedAt` is the client's clock, which a replacement Pod may have set behind its predecessor's, and orders nothing. It records the time of every authenticated request as the record's `lastContactAt`.
- **REP-6.** A body over 4 MiB MAY be answered 413 `report_too_large`. The client then reports the error and goes on applying declarations. A client whose report, in the form REP-1 gives, would be over 4 MiB MUST send the degraded form instead: the same report with `objects` empty and `objectsOmitted` the number of own objects it left out, a whole number of 1 or more. The server MUST accept a degraded report as it accepts any report, and MUST NOT take it as a statement that an object is absent; the objects it names none of are unknown, not gone. A server MUST refuse, with 400 `invalid_request`, a report that carries `objectsOmitted` with any object. A degraded report that is still over 4 MiB is answered and handled as the first sentence says.
- **REP-7.** A report is untrusted input. The server MUST refuse, with 400 `invalid_request`, a report carrying an object of a kind that is not declared, or a Secret or ConfigMap.
- **REP-8.** The server MUST ignore an outcome or an object that names a declaration identifier not placed on the reporting record. It records nothing of either.
- **REP-9.** The server MUST treat a cluster-owned object's `spec` and every `status` and `message` as display data. It never acts on them as a declaration, and it renders them only as text. REP-10 is the one exception.

REP-10 and REP-11 are the requirements of release 0.2.0 (garam-bot ADR 0046).

Release 0.5.0 (garam-bot#1217):

- **AUTH-5, a correction (see Compatibility).** AUTH-5 names the mint's refusals: 401 `invalid_token` for the actor token, 400 for the subject and the form. A server of 0.4.0 or earlier may answer a refused actor token 400 `invalid_request`, which a client reads as a refusal of the bot, so it never replaces an expired token on that answer.

Release 0.4.0 (garam-bot#1217):

- **REG-6, a correction (see Compatibility).** The record's GRN is of any `iam` type, where it was `iam/cluster` alone: garam answers `grn:<org>/iam/instance/<id>`, which the earlier pattern refused. A client of 0.3.0 or earlier that holds to `iam/cluster` cannot work with such a record. The marker such a client writes is interface 1's, which takes the GRN from its release 0.5.0.

Release 0.3.0 (garam-bot#1248, #1249, #1250):

- **DECL-16.** The server writes a `delete` again for an orphan of a declaration it deleted, so a tombstone the client lost is carried out. A client needs no change: it already deletes on a `delete` for an identifier whose object it holds (DECL-13).
- **ROT-3.** `predecessorRetiresAt` is the deadline the predecessor has: an earlier one from an earlier rotation is kept and answered, never moved later. A client that took it as 24 hours away reads a true time.
- **REP-5, a correction (see Compatibility).** The server keeps the report it accepted last, not the one with the latest `observedAt`. A server of 0.2.0 or earlier ignores a report whose `observedAt` is behind, so a client that depends on being kept after its Pod is replaced needs a server of 0.3.0.
- **REP-6, REP-4.** The degraded report: a client whose report would be over 4 MiB sends `objects` empty with `objectsOmitted`. A server of 0.2.0 or earlier ignores the member and takes the report as one with no objects. A client sends one report at a time.
- **T-6.** A client waits `Retry-After` up to 60 seconds.

- **REP-10.** A Bot object's `Available` condition (interface 1 STA-2) in a report is the client's statement of whether that bot can take a message. The server MAY read the condition's `status`, `reason` and `observedGeneration` to answer the bot's availability, and MUST NOT read them for anything else. It MUST take only the values STA-2 names, and acts on the `status` alone for a reason it does not know. The condition's `message` stays display data.
- **REP-11.** A client MAY send `connector.contactInterval`, a whole number of seconds from 30 to 300. A client that sends it MUST make an authenticated request at least that often while it runs. A server that answers availability MUST derive it from its own clock alone, in this order:
  - `Unknown`, reason `PlaceUnreachable`, once its clock is past `lastContactAt` (REP-5) by more than `contactInterval` plus 60 seconds, with a `contactInterval` of 300 seconds where the latest report sent none;
  - `Unknown`, reason `ReportStale`, once its clock is past the latest report's arrival by more than 360 seconds;
  - `Unknown`, reason `NotReported`, where the latest report holds no `Available` condition for the bot;
  - otherwise the reported condition's `status` and `reason`.

  A report's `observedAt` and a condition's `lastTransitionTime` are the client's clock. The server MUST NOT compare them with its own, nor an `observedAt` with another report's.

## Compatibility

- **Within `v1alpha1`,** a release of either side MAY add an optional member, an error code or an outcome value. It MUST NOT remove or rename a member, or change what one means.
- **A correction is not a break.** A release MAY change what a member means where the earlier meaning could not be implemented correctly. Release notes name each such change. REP-5 is one: no conforming server could order reports by a client's clock across the replacement of a Pod, so it keeps the report it accepted last.
- **VER-1.** Each release has a number, `SpecRelease` in this package, from `0.1.0`, and the `api/` module's tag moves with every release.
- **A change that breaks the rule above is a new version at a new path,** `v1alpha2` or `v1`. A server serving the new version SHOULD keep serving the earlier one for 30 days.
- **A deprecated member** is marked so in this document with the date it is removed, and is removed only by a new version.
- **Interface 1 versions apart from this protocol.** A new version of interface 1 is carried by a new version of this protocol only if DECL-7's set of kinds changes.

## Open questions

- Whether a cluster-owned bot gets a garam identity, and how.
- An explicit action to adopt or release an object, which changes its owner.
- Sealed static keys sent to the cluster: the owner's decision of 2026-11-21, item 5, deferred past this version.
