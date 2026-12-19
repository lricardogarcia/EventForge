# 0002. PostgreSQL as the source of truth, NATS for notifications

Status: accepted

## Context

Deliveries need transactions, constraints and queries. Workers need work pushed to them with low latency, flow control and redelivery.

## Decision

PostgreSQL stores every fact. NATS JetStream carries small notifications with a delivery id and a version, in a file-backed work-queue stream read by one durable pull consumer.

Retries wait in PostgreSQL, not in the broker. A delayed message in the broker would be a second place that knows the state of a delivery.

## Consequences

- Losing the broker, even its disk, loses no event. The scheduler announces stale deliveries again.
- There are two systems to run. A queue made only of PostgreSQL polling would be simpler, and would be a fair choice at low volume; JetStream gives push, acknowledgment and back-pressure across many workers.
- A notification can be stale or repeated, so every worker must check the version before it acts.
- Kafka, Redis and Temporal were not needed for these guarantees.
