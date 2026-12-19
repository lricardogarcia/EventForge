# Database

PostgreSQL 18 holds every fact. The schema lives in [`migrations`](../migrations) and is embedded in the binary. The `migrate` service applies it before any other process starts.

```mermaid
erDiagram
  organizations ||--o{ memberships : has
  users ||--o{ memberships : holds
  users ||--o{ sessions : opens
  organizations ||--o{ projects : owns
  organizations ||--o{ audit_logs : records
  projects ||--o{ api_keys : issues
  projects ||--o{ webhook_endpoints : registers
  projects ||--o{ events : receives
  projects ||--o{ idempotency_records : remembers
  events ||--o{ deliveries : "fans out to"
  webhook_endpoints ||--o{ deliveries : targets
  deliveries ||--o{ delivery_attempts : records
  deliveries ||--o{ outbox_messages : announces
  deliveries |o--o{ deliveries : "is replayed as"
```

`login_throttles` stands alone: it counts failed sign-ins per bucket.

## Rules the database enforces itself

- **Tenancy.** Events, endpoints, deliveries and attempts carry `organization_id` and `project_id`, and their foreign keys include both. A delivery cannot point to an event or an endpoint of another project, whatever the application does.
- **State machine.** The trigger `deliveries_state_machine` allows only the documented transitions, keeps counters monotonic and makes terminal deliveries immutable.
- **Consistent rows.** A lease exists exactly while a delivery is `processing`, a due time exactly while it is `retry_scheduled`, and a completion time exactly when it is terminal.
- **Attempt history.** An attempt can be closed once, and never changed again or deleted.
- **No double fan-out.** A partial unique index allows one original delivery per event and endpoint.
- **Idempotency.** `(project_id, key)` is the primary key of `idempotency_records`. Concurrent requests with the same key wait for each other there.

Primary keys are UUIDv7, so new rows land close together in the index.

## Credentials at rest

| Data | Stored as |
|---|---|
| Passwords | Argon2id |
| API keys, session tokens | SHA-256 of a random 256-bit value |
| Signing secrets | AES-256-GCM, bound to the endpoint id, with the master key version next to it |

## Concurrency

| Operation | Technique |
|---|---|
| Ingestion | One transaction for the idempotency record, the event, the deliveries and the outbox |
| Publisher, scheduler | `FOR UPDATE SKIP LOCKED` in batches, so that copies do not wait for each other |
| Worker claim | Conditional update on status and `dispatch_version`, with a new lease token |
| Worker result | Conditional update on the lease token |
| Lists | Keyset pagination, never `OFFSET` |

## Growth and retention

The scheduler deletes published outbox rows after `OUTBOX_RETENTION` (72 hours), expired idempotency records, and sessions 7 days after they expire. **Events, deliveries, attempts and audit entries are kept forever in v1.0**, so plan disk space for them. Partitioning by month is the natural next step for large volumes.

## Migrations

```powershell
docker compose run --rm cli migrate status
```

`migrate up` applies what is pending. `migrate down` reverts the latest migration and can destroy data. The test suite applies every migration, reverts all of them, applies them again and compares the schemas. Never edit a released migration; add a new one.
