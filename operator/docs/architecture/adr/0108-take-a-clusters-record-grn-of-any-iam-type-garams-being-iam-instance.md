# ADR 0108: A cluster's record GRN is of any iam type, garam's being iam/instance

> Status: accepted; supersedes in part ADR-0088 decision 1, for the record's GRN
> Date: 2026-12-05

Append-only: once merged, the body below is not rewritten. A fact later found wrong is corrected in an appended note, not edited out; a revised decision is a new ADR that supersedes this one.

## Context

- ADR 0088 decision 1 fixes the record's GRN as `grn:<org>/iam/cluster/<id>`.
- garam answers a registration with `grn:<org>/iam/instance/<id>` (garam ADR-0192). Interface 1's ownership marker, interface 4's `Grn` schema and the connector each refused it (garam-bot#1217).

## Decision

1. **The record's GRN is `grn:<org>/iam/<type>/<id>`, of any type.** garam's is `iam/instance`.
2. **The connector reads nothing of it but its organization.** A bot's GRN stays `grn:<org>/iam/bot/<declaration id>`, whatever the record's type.

The rest of ADR 0088 decision 1 stands.

## Consequences

- Interface 1 takes the form from its release 0.5.0 and interface 4 from its release 0.4.0.
- A reader of interface 1 older than 0.5.0 takes an `iam/instance` marker as malformed and does not act on the object. Nothing of the connector has been published when this is decided, so no such reader is deployed.
- A type garam takes later needs no change here.

## Signs the decision was wrong

- The connector or a reader of the marker has to treat records of two types differently.
