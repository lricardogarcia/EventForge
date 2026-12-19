# 0001. One Go codebase with four process roles

Status: accepted

## Context

Ingestion, publishing, delivering and scheduling fail and scale differently. A slow webhook receiver must not affect ingestion, and a broker outage must not stop it. All four share the same tables and the same state machine.

## Decision

One Go module and one image. The first argument selects the role: `api`, `publisher`, `worker` or `scheduler`. Roles never call each other; they meet in PostgreSQL and NATS.

## Consequences

- Each role can be scaled, restarted and limited on its own.
- The rules of a delivery exist once, and one version of them is deployed.
- All roles share one schema, so a migration must suit the version that is still running.
- Splitting a role into its own service later needs no change to the protocol between them.
