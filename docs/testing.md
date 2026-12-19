# Testing

Tests need Docker and Node.js 20 or newer. Go, PostgreSQL, NATS and the browsers run in containers.

| Command | What it runs |
|---|---|
| `node scripts/dev.mjs lint` | golangci-lint, OpenAPI lint, and the web type check, ESLint and generated types |
| `node scripts/dev.mjs test` | `go vet` and the Go unit tests with the race detector |
| `node scripts/dev.mjs test-integration` | The unit tests again, and the tests with real PostgreSQL and NATS |
| `node scripts/dev.mjs test-e2e` | Playwright on a disposable stack, including WCAG 2.2 AA checks with axe |
| `node scripts/dev.mjs test-observability` | Metrics, traces, alerts and the Grafana dashboard on a disposable stack |
| `node scripts/dev.mjs chaos` | Kills, stops and restores parts of a disposable stack |
| `node scripts/dev.mjs security` | govulncheck, gitleaks and Trivy |
| `node scripts/dev.mjs verify` | All of the above, in order |

With `make`, the same tasks are `make lint`, `make verify` and so on. Disposable stacks use their own project names, ports and volumes, and never touch the stack you started.

## Which test proves what

| Requirement | Test |
|---|---|
| Fresh migration, bootstrap and sign-in | `chaos`: "bootstrap works once and refuses to run again"; `TestMigrationsAreReversible` |
| Event to signed delivery, visible in the dashboard | `TestSignedDeliveryEndToEnd`; `e2e`: "from an empty organization to a delivered, failed and replayed event" |
| Idempotency under concurrency; conflict gives 409 | `TestConcurrentIngestionWithOneKeyCreatesOneEvent`, `TestIdempotencyKeySemantics` |
| Broker down: accepted, then drained | `chaos`: "broker outage…", "broker volume loss…"; `TestLostStreamIsRepairedByRedispatch` |
| Worker killed during a request | `chaos`: "worker killed mid-request…"; `TestFencingRejectsAWorkerThatLostItsLease`, `TestLeaseExpiryOnTheLastAttemptDeadLetters` |
| Publisher crash after publishing | `TestPublisherCrashAfterPublishIsHarmless`, `TestExpiredPublisherCannotConfirm` |
| Duplicate and stale notifications | `TestDuplicateAndMalformedNotificationsAreHarmless` |
| 503 twice, then 200: three attempts | `TestRetriesUntilSuccess`, `e2e` |
| 429 with `Retry-After` | `TestRetryAfterIsHonouredAndCapped` |
| 400 is final | `TestPermanentFailuresAreNotRetried` |
| Exhaustion, dead letter and replay with lineage and audit | `TestExhaustionDeadLettersAndReplayPreservesHistory`, `TestConcurrentReplaysWithOneKeyCreateOneDelivery` |
| Several workers never overlap | `TestManyReplicasNeverOverlap`, `TestOnlyOneWorkerClaimsADelivery`; `chaos`: "three workers, two publishers, two schedulers…" |
| Tenant isolation, roles, expired and revoked keys | `TestTenantIsolation`, `TestRolesAndScopes`, `TestAPIKeyLifecycle` |
| SSRF: private, metadata, IPv6, user information, redirects, rebinding | `internal/adapters/httpout`, `internal/domain/webhooks`, `TestEndpointURLPolicyOnTheAPI` |
| Signature over the raw bytes; tampering and old timestamps rejected | `TestVerify`, `TestSignMatchesOpenSSL`, `TestRotationOverlapVerifiesWithEitherSecret` |
| Startup without secrets fails; no secrets in logs | `chaos`: "unsafe or incomplete configuration…", "no credential or payload appears in any log" |
| Whole browser flow, from sign-in to sign-out | `e2e` |
| Backup and restore, graceful stop, health checks | `chaos`: "backup and restore…", "graceful worker stop…"; `TestGracefulStopFinishesInFlightWork`, `TestDatabaseOutageIsReportedHonestly` |
| Database down: never 202 | `chaos`: "database outage…", "database lost while a request is in flight…" |
| The API matches its contract | `test/integration/contract_test.go` validates every answer in the integration tests against OpenAPI, and fails if a route is undocumented |

Retry timing is tested with injected randomness. Three fuzz targets cover the URL policy, the canonical form of payloads and the retry decision. To run one for longer:

```powershell
docker compose -f compose.test.yaml run --rm go go test -fuzz FuzzParse -fuzztime 60s ./internal/domain/webhooks
```

[The implementation report](IMPLEMENTATION_REPORT.md) has the latest results.
