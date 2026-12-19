# 0004. At-least-once delivery with leases and fencing

Status: accepted

## Context

An HTTP request and a database commit cannot be made atomic. When a worker disappears during a request, nobody knows whether the receiver processed it.

## Decision

Deliver at least once, and say so. A worker claims a delivery with a lease and a random token, writes the attempt before it sends the request, and records the result only if it still holds the token. The scheduler closes abandoned attempts as `unknown` and schedules another.

Every request carries a stable delivery id, so receivers can deduplicate.

## Consequences

- No accepted event is silently lost.
- A receiver can see a request twice. The documentation shows how to handle it.
- The lease must be longer than the longest request. Workers refuse to start otherwise.
- The timeline shows `unknown` attempts. That is less tidy than hiding them, and true.
