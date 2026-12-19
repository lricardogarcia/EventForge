# Architecture

EventForge accepts events over HTTP, stores them, and delivers each one to every active webhook endpoint of its project. It is one Go codebase that runs as four processes, plus a Next.js dashboard.

```mermaid
flowchart LR
  CLIENT[Your application] -->|API key| API[api]
  BROWSER[Browser] --> WEB[web: Next.js]
  WEB -->|session cookie| API
  API --> DB[(PostgreSQL 18)]
  DB --> PUB[publisher]
  PUB --> JS[NATS JetStream]
  JS --> WK[worker x N]
  WK -->|signed POST| DEST[Webhook receivers]
  WK --> DB
  SCHED[scheduler] <--> DB
```

## Processes

| Process | Owns | Needs | May run in several copies |
|---|---|---|---|
| `api` | Sign-in, management, ingestion, queries, replay | PostgreSQL | Yes; rate limits then apply per copy |
| `publisher` | Moving committed outbox rows into JetStream | PostgreSQL, NATS | Yes |
| `worker` | Claiming deliveries, sending signed HTTP requests, recording outcomes | PostgreSQL, NATS, internet | Yes; more copies allow more open requests |
| `scheduler` | Due retries, expired leases, lost notifications, cleanup, pipeline gauges | PostgreSQL | Yes |
| `web` | The dashboard, and a same-origin gateway to the API | `api` | Yes |

All Go roles are the same image started with a different argument ([main.go](../cmd/eventforge/main.go)). The `cli` service runs administrative commands: `migrate`, `bootstrap`, `member` and `keys`.

PostgreSQL is the only source of truth. JetStream carries notifications that say "delivery X, version N, is ready". They contain no event payload, and losing all of them loses no event ([delivery semantics](delivery-semantics.md)).

## One event, step by step

1. `POST /api/v1/projects/{id}/events` arrives with an API key and an `Idempotency-Key`.
2. One transaction inserts the idempotency record, the event, one delivery per active endpoint, and one outbox row per delivery. The API answers `202` after the commit.
3. A publisher claims outbox rows with `FOR UPDATE SKIP LOCKED`, publishes them, waits for the broker's acknowledgment and marks them published.
4. A worker receives the notification and claims the delivery in a short transaction, which also writes the attempt row. It then sends the request outside any transaction.
5. The worker records the outcome, if it still holds the lease, and acknowledges the notification.
6. If a retry is due later, the delivery waits in PostgreSQL as `retry_scheduled`. The scheduler queues it again when the time comes.

## Source layout

| Path | Contents |
|---|---|
| [`internal/domain`](../internal/domain) | Rules without I/O: roles, event validation, the delivery state machine, retry policy, signatures, URL policy |
| [`internal/application`](../internal/application) | Use cases: commands and queries |
| [`internal/adapters`](../internal/adapters) | PostgreSQL, NATS, outbound HTTP, cryptography, telemetry |
| [`internal/jobs`](../internal/jobs) | The publisher, worker and scheduler loops |
| [`internal/transport/http`](../internal/transport/http) | Routes, authentication, error format |
| [`migrations`](../migrations) | Embedded SQL migrations |
| [`openapi/eventforge.yaml`](../openapi/eventforge.yaml) | The API contract; the dashboard's types are generated from it |
| [`web`](../web) | The dashboard |
| [`demo/receiver`](../demo/receiver) | A webhook receiver that can fail on request |

The domain packages import neither HTTP handlers nor NATS types. SQL is written by hand in [`adapters/postgres`](../internal/adapters/postgres), because the guarantees depend on exact statements.

## Networks

Compose defines three networks. `data` is internal: PostgreSQL and NATS have no published port and no route to the internet. `edge` connects the dashboard and the API, whose ports are bound to `127.0.0.1`. Only workers and the demo receiver join `egress`.

## Telemetry

Each process writes JSON logs, with `delivery_id` and `trace_id` where they apply, and never a payload or a credential. When `OTEL_EXPORTER_OTLP_ENDPOINT` is set, the processes also send traces and metrics. The trace context is stored with each delivery, so one trace covers the API request, the publisher and every attempt, including later retries.

[`compose.observability.yaml`](../compose.observability.yaml) adds an OpenTelemetry Collector, Prometheus, Tempo and Grafana. EventForge works the same without them.

## Scaling

- Workers: `docker compose up -d --scale worker=3`. Leases and versions keep two workers off the same delivery. More workers help when receivers are slow, because each worker waits for at most `WORKER_CONCURRENCY` answers. When receivers are fast, PostgreSQL is the limit and more workers change little.
- One endpoint receives at most `WORKER_ENDPOINT_CONCURRENCY` simultaneous requests from each worker, so a slow receiver cannot take every slot.
- Each delivery costs several small write transactions in PostgreSQL. [Benchmarks](benchmarks.md) has measured numbers.

## Decisions

| ADR | Decision |
|---|---|
| [0001](adr/0001-modular-monolith.md) | One Go codebase with four process roles |
| [0002](adr/0002-postgresql-and-nats.md) | PostgreSQL as the source of truth, NATS for notifications |
| [0003](adr/0003-transactional-outbox.md) | Transactional outbox |
| [0004](adr/0004-delivery-semantics.md) | At-least-once delivery with leases and fencing |
| [0005](adr/0005-docker-compose.md) | Docker Compose instead of Kubernetes |
| [0006](adr/0006-repository-layout.md) | Differences from the suggested layout |
