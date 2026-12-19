# EventForge

EventForge is a self-hosted service that receives events from your application and delivers them as signed webhooks. It retries failures, keeps the history of every attempt, and lets you replay what could not be delivered.

It is written in Go and TypeScript, stores everything in PostgreSQL, uses NATS JetStream to distribute work, and runs with Docker Compose. It needs no external account or paid service.

![Overview of a project: events accepted, delivery rate, backlog and response time](docs/images/overview.png)

## What it does

- **Accepts events durably.** The API answers `202` only after the event is committed. Repeating a request with the same `Idempotency-Key` does not create a second event.
- **Delivers at least once.** Deliveries survive a crash of any process and the loss of the message broker. [What this means for receivers](docs/delivery-semantics.md).
- **Retries with care.** Exponential backoff with jitter, `Retry-After`, a limit of attempts, then a dead letter that can be replayed.
- **Signs every request** with HMAC-SHA256, and rotates secrets without interruption.
- **Protects your network.** Webhook URLs cannot reach private addresses, not even through DNS rebinding or redirects.
- **Separates tenants.** Organizations, projects, three roles, scoped API keys and an audit log.

![Timeline of a delivery that failed twice and succeeded on the third attempt](docs/images/delivery.png)

## Quick start

You need Docker with Compose 2.24 or newer, and about 4 GB of free memory. On Windows, use Docker Desktop.

1. Create `.env` with random secrets. On Linux or macOS, use `sh scripts/setup.sh`.

   ```powershell
   powershell -ExecutionPolicy Bypass -File scripts/setup.ps1
   ```

2. Build and start. The first time takes a few minutes.

   ```powershell
   docker compose up -d --build --wait
   ```

3. Create your account. The command asks for a password of at least 12 characters.

   ```powershell
   docker compose run --rm cli bootstrap --email owner@example.com --organization "Acme"
   ```

4. Sign in at http://localhost:4810. Create a project, an endpoint with the URL `http://receiver:8090/ok` (a test receiver that is included), and an API key with the scope `events:write`.

5. Send an event:

   ```bash
   curl -X POST "http://localhost:4811/api/v1/projects/$PROJECT_ID/events" \
     -H "Authorization: Bearer $API_KEY" \
     -H "Idempotency-Key: order-1001" \
     -H "Content-Type: application/json" \
     -d '{"type":"order.created","payload":{"order_id":"1001"}}'
   ```

   The [runbook](docs/runbook.md#send-an-event) has the same request for PowerShell.

`docker compose down` stops everything and keeps the data. If a port is taken, see [port conflicts](docs/runbook.md#port-conflicts).

To see failures, retries, a broker outage and a worker crash without any setup, run `node scripts/demo.mjs` (needs Node.js 20 or newer). [More about the demo](docs/demo.md).

## How it works

```mermaid
flowchart LR
  APP[Your application] -->|event| API[api]
  UI[Dashboard] --> API
  API -->|one transaction| DB[(PostgreSQL)]
  DB --> PUB[publisher]
  PUB --> JS[NATS JetStream]
  JS --> WK[workers]
  WK -->|signed POST| RCV[Webhook receivers]
  WK -->|result| DB
  SCHED[scheduler] <-->|retries, recovery| DB
```

PostgreSQL is the source of truth, and the broker only announces work. A worker claims a delivery with a lease, sends the request, and records the result if it still holds the lease. The scheduler repeats what is due and recovers what was abandoned. [Architecture](docs/architecture.md) has the details.

## Documentation

| | |
|---|---|
| [Architecture](docs/architecture.md), [database](docs/database.md), [decisions](docs/adr) | How it is built, and why |
| [Delivery semantics](docs/delivery-semantics.md) | Guarantees, retries, and how to verify and receive a webhook |
| [OpenAPI](openapi/eventforge.yaml) | The HTTP API |
| [Runbook](docs/runbook.md) | Operation, backup, key rotation, troubleshooting |
| [Security](docs/security.md), [threat model](docs/threat-model.md) | Controls, accepted risks, and a checklist for production |
| [Testing](docs/testing.md), [benchmarks](docs/benchmarks.md) | What was verified and measured |
| [Implementation report](docs/IMPLEMENTATION_REPORT.md) | State of version 1.0, with evidence and open points |

## Limits to know about

- A receiver can get the same delivery twice, and events can arrive out of order.
- Compose runs on one host, which is a single point of failure. Production needs a replicated PostgreSQL and a NATS cluster.
- Events and deliveries are kept forever; there is no automatic expiry yet.
- Accounts are created on the command line. There are no invitations by email and no multi-factor authentication.

The [threat model](docs/threat-model.md#accepted-risks-in-v10) lists the accepted security risks.

## Development

`node scripts/dev.mjs` lists the tasks for building, testing and measuring, on every platform. [CONTRIBUTING.md](CONTRIBUTING.md) explains the rules.

## License

[Apache-2.0](LICENSE). Dependencies are listed in [third-party licenses](docs/third-party-licenses.md).
