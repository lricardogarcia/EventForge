# 0003. Transactional outbox

Status: accepted

## Context

Accepting an event must store it and announce it. A commit in PostgreSQL and a publish to NATS cannot be made atomic, and a crash between them would lose or invent work.

## Decision

The transaction that creates or re-queues a delivery also inserts a row into `outbox_messages`. Publishers lease rows with `FOR UPDATE SKIP LOCKED`, publish them, wait for the acknowledgment, and then mark them published. The row id is the `Nats-Msg-Id`.

## Consequences

- The API does not depend on NATS.
- A crash after publishing repeats the message. JetStream drops repeats within two minutes, and `dispatch_version` makes later ones harmless.
- Each dispatch costs one extra insert and two updates, and published rows need cleanup.
- The age of the oldest unpublished row is a direct measure of broker trouble, and has an alert.
