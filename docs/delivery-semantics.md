# Delivery semantics

## What EventForge promises

- **A `202` means stored.** The event, its deliveries and their outbox rows were committed to PostgreSQL first.
- **At least once.** Each delivery is attempted until the receiver answers 2xx, the failure is permanent, or the attempts or the maximum age run out. The outcome is always recorded.
- **One event per key.** Repeating a request with the same `Idempotency-Key` and the same body returns the original event. The same key with another body gets `409`. Keys are remembered for `IDEMPOTENCY_TTL`, 24 hours by default.
- **One request at a time.** Two workers do not send the same delivery at the same moment, as long as the lease outlives the request. Workers refuse to start unless `WORKER_LEASE` exceeds `WORKER_HTTP_TIMEOUT` by at least 10 seconds.

## What it does not promise

- **Exactly once.** A receiver can process a request whose outcome EventForge never learns: the connection breaks before the answer, or the worker dies before it commits. The delivery is then sent again. Receivers must deduplicate.
- **Order.** Events can arrive in any order, also for one endpoint. Use `occurred_at` or a sequence of your own.
- **Byte-identical payloads.** The payload is stored as `jsonb`. Key order and whitespace may change; values do not. The signature covers the exact bytes that are sent.

## States

```mermaid
stateDiagram-v2
  [*] --> queued
  queued --> processing: a worker claims it
  processing --> succeeded: 2xx
  processing --> retry_scheduled: retryable failure
  processing --> failed_terminal: permanent failure
  processing --> dead_lettered: attempts or age exhausted
  retry_scheduled --> queued: due
```

A database trigger rejects every other transition, and terminal rows are immutable. A replay is a new delivery that points to the original.

## Which failures are retried

| Result | Error class | Action |
|---|---|---|
| 2xx | | Success |
| 408, 429, 5xx | `http_status` | Retry |
| No answer in time | `timeout` | Retry |
| Name not resolved | `dns` | Retry |
| Refused or broken connection | `connection` | Retry |
| TLS failure, including an invalid certificate | `tls` | Retry |
| Attempt cancelled by a worker shutdown | `internal` | Retry |
| Worker lost in the middle of a request | `lease_expired` | Attempt recorded as `unknown`, then retry |
| Other 4xx | `http_status` | Permanent failure |
| 3xx | `redirect_refused` | Permanent failure; redirects are never followed |
| URL or address not allowed | `blocked_target` | Permanent failure |
| Endpoint disabled or deleted | `endpoint_inactive` | Permanent failure |

An answer that arrives after the timeout counts as a timeout. Many servers answer `200` when a handler gives up because its client has gone, so such an answer proves nothing.

The wait after failed attempt *n* is a random value between zero and `RETRY_BASE_DELAY × 2^(n-1)`, capped at `RETRY_MAX_DELAY` and never shorter than `RETRY_MIN_DELAY`. A longer `Retry-After` is honoured up to `RETRY_AFTER_MAX`. A delivery gets `DELIVERY_MAX_ATTEMPTS` attempts (8 by default, or the endpoint's own limit). It is dead-lettered earlier if the next attempt would fall after `DELIVERY_MAX_AGE`.

## How failures are survived

| Failure | What happens |
|---|---|
| NATS is down | Events are still accepted. The outbox grows, and drains when NATS returns. |
| The publisher dies between publishing and recording it | The lease expires and the row is published again. JetStream drops the duplicate within its two-minute window; after that, the worker does, by version. |
| NATS loses its storage | Deliveries stay `queued` in PostgreSQL. The scheduler announces them again after `SCHEDULER_QUEUED_STALE_AFTER`. |
| A notification arrives twice or late | Its `dispatch_version` no longer matches, or the delivery is not `queued`. It is acknowledged without a request. |
| A worker is killed during a request | The lease expires. The scheduler marks the attempt `unknown` and schedules another. |
| A stalled worker comes back after its lease expired | Its result is rejected, because the lease token has changed. |
| PostgreSQL is down | The API answers `503` and never `202`. Retry with the same key. |

[Testing](testing.md) names the test behind each row.

## The webhook request

```http
POST /your/path HTTP/1.1
Content-Type: application/json
X-EventForge-Event-Id: 01a28fe5-68ef-7b4e-89f6-dbd9b8c68e65
X-EventForge-Delivery-Id: 01a28fe5-68f7-77ba-80f0-18861e07cc77
X-EventForge-Attempt: 1
X-EventForge-Timestamp: 1797710506
X-EventForge-Signature: v1=5f2c…
```

The signature is the hexadecimal HMAC-SHA256 of `timestamp + "." + raw body`, keyed with the complete signing secret, including its `whsec_` prefix. For `SECRET_ROTATION_OVERLAP` after a rotation, the header carries two signatures separated by a comma. Accept the request if either matches.

### Verify it

```js
import { createHmac, timingSafeEqual } from "node:crypto";

// rawBody must be the bytes as received, before any JSON parsing.
export function verify(headers, rawBody, secret, toleranceSeconds = 300) {
  const timestamp = headers["x-eventforge-timestamp"] ?? "";
  if (!(Math.abs(Date.now() / 1000 - Number(timestamp)) <= toleranceSeconds)) return false;
  const expected = createHmac("sha256", secret).update(`${timestamp}.`).update(rawBody).digest();
  return (headers["x-eventforge-signature"] ?? "").split(",").some((part) => {
    const given = Buffer.from(part.trim().replace(/^v1=/, ""), "hex");
    return given.length === expected.length && timingSafeEqual(given, expected);
  });
}
```

### Receive it safely

1. Verify the signature and the age of the timestamp.
2. Store `X-EventForge-Delivery-Id` under a unique constraint, in the same transaction as your work. If it is already there, answer 2xx and stop. To ignore replays too, use `X-EventForge-Event-Id` instead.
3. Answer within `WORKER_HTTP_TIMEOUT`, 10 seconds by default. Put slow work in a queue of your own.
