# Implementation report

State of EventForge 1.0.0 on 19 December 2026. Everything below was run on one Windows 11 computer with Docker Desktop 29.9.3, unless it is marked as not verified.

**Result:** every required feature is implemented and its tests pass, including in a clean clone. Open points: the GitHub workflows have never run on GitHub, and nothing was run on a Linux host.

## Phases

| Phase | State |
|---|---|
| 0 Discovery, 1 Foundation, 2 Domain and persistence | Done |
| 3 API and security, 4 Delivery pipeline | Done |
| 5 Dashboard, 6 Infrastructure and observability | Done |
| 7 Verification | Done; see the open points |
| 8 Kubernetes (optional) | Not done, see [ADR 0005](adr/0005-docker-compose.md) |

## Definition of Done

| Requirement | Result | Evidence |
|---|---|---|
| One command and a documented bootstrap start the project on a clean environment | PASS | Clean clone, section below |
| Migrations ran; tables, constraints and indexes exist | PASS | Schema version 3; `TestMigrationsAreReversible`, `TestDatabaseEnforcesHistory` |
| Authentication, roles, API keys, tenant isolation | PASS | `TestTenantIsolation`, `TestRolesAndScopes`, `TestAPIKeyLifecycle`, `TestSessionSecurity` |
| `202` only after the commit; idempotency under concurrency | PASS | `TestConcurrentIngestionWithOneKeyCreatesOneEvent`; chaos "database outage" |
| Real outbox, NATS and worker pipeline; publisher crash handled | PASS | `TestPublisherCrashAfterPublishIsHarmless`; chaos suite |
| Signed webhooks, timeouts, backoff, dead letter, replay | PASS | `test/integration/delivery_test.go`; demo |
| Worker crash, broker outage, concurrency, stale messages | PASS | Chaos suite; `TestManyReplicasNeverOverlap` |
| SSRF, sessions, encryption, safe defaults | PASS | `internal/adapters/httpout`, `internal/domain/webhooks`, `internal/config` |
| Dashboard pages real, responsive, accessible | PASS | 8 browser tests, with axe (WCAG 2.2 AA) in both themes and at 360 px |
| Logs, health checks, metrics, traces; observability starts | PASS | 5 observability tests |
| OpenAPI and README match the behaviour | PASS | Contract test; README and runbook commands run in a clean clone |
| Unit, integration, browser and security checks pass | PASS locally | Table below |
| CI on GitHub | NOT VERIFIED | Workflows exist and call the same tasks; they never ran remotely |
| Real load test | PASS | [Benchmarks](benchmarks.md) |
| Builds from a clean clone; no leaked credentials | PASS | Section below; gitleaks |

## Tests

Run in a fresh clone of the files in this repository, as separate tasks in three parallel lanes:

| Command | Result |
|---|---|
| `node scripts/dev.mjs lint` | 0 problems |
| `node scripts/dev.mjs test` | Pass, with the race detector |
| `node scripts/dev.mjs test-integration` | Pass; 41 unit and 39 integration tests; 84.6% of statements in `internal/` |
| `node scripts/dev.mjs test-e2e` | 8 of 8 |
| `node scripts/dev.mjs chaos` | 13 of 13 |
| `node scripts/dev.mjs test-observability` | 5 of 5 |
| `node scripts/dev.mjs security` | govulncheck: none. gitleaks: none. Trivy: no high or critical findings with a fix available in the three images |

Three fuzz targets ran for 15 seconds each without a finding. [Testing](testing.md) maps each requirement to its test.

`node scripts/dev.mjs verify` runs the same tasks one after another. Its only complete attempt stopped at `lint`, on a formatting error that was then corrected.

## Clean clone

The files were committed to a temporary repository, cloned, and used as the README and the runbook describe, with no `.env` and no volumes. All of this worked: setup script, start, bootstrap, sign-in, the PowerShell and curl requests, adding a member and resetting a password, three workers, backup and restore, master key rotation with removal of the old key, NATS password change and restart, stop and start with the data intact, and the observability stack. The first build took 76 seconds with base images and Go modules already downloaded.

Not run: the interactive password prompts of `bootstrap` and of `psql \password`; the piped form was used instead.

## Reliability

`node scripts/demo.mjs` shows these, and the chaos suite asserts them:

| Situation | Observed |
|---|---|
| NATS stopped | 20 events answered `202`; all delivered after it returned |
| NATS storage deleted | Queued deliveries were announced again and delivered |
| Worker killed during a request | Attempt 1 `unknown`, attempt 2 `succeeded` |
| Receiver fails twice | 503, 503, 200 |
| Receiver keeps failing | Dead-lettered; the replay succeeded and the original did not change |
| PostgreSQL stopped | No `202`; the same key succeeded afterwards |
| Three workers, two publishers, two schedulers | No overlapping request for one delivery |

## Defects found by the tests, and fixed

| Found by | Defect | Correction |
|---|---|---|
| Unit test under load | An answer that arrived after the timeout was recorded as a success | It now counts as a timeout. The original race was seen once and could not be provoked again; a deterministic test covers the rule |
| Observability test | The dead-letter gauge was never reported | Counted, with its own index (migration 3) |
| Observability test | The publisher was missing from traces | A span for each published message |
| Browser tests | Opening a dialog focused its Close button, and closing it lost the focus | Focus goes to the first field and returns to the opener |
| Trivy | Three high findings in the dashboard image | System packages are upgraded during the build |
| Benchmark | Delivery waited up to half a second at low rates | Shorter polling interval, [chosen by comparison](benchmarks.md#a-change-that-came-from-measuring) |

## Security

Controls are in [security](security.md), threats and accepted risks in the [threat model](threat-model.md). The most important limits: API rate limits apply per copy, there is no multi-factor authentication or row-level security, and connections inside the Compose network are not encrypted.

## Performance

On a shared desktop computer: about 2,300 events per second accepted with 50 to 200 clients, and up to about 600 per second accepted and delivered to one endpoint, where the disk becomes the limit. Nothing was lost. Other programs were in use during the measurements. [Details](benchmarks.md).

## Not verified

- The workflows in `.github/workflows` on GitHub.
- Linux and macOS hosts. The Linux setup script and the Makefile were only tried inside a container.
- Production mode behind a real TLS proxy, and delivery to real hosts on the internet. Both are covered by tests with local servers.
- Several hosts, a replicated PostgreSQL or a NATS cluster.
- Screen readers. Accessibility was checked with axe and the keyboard.

## Next steps, most important first

1. Push to GitHub, correct what the workflows reveal, and require them for merging.
2. Add automatic expiry for events, deliveries and attempts. Tables grow without limit today.
3. Use separate database roles for migrations and the application, and TLS to PostgreSQL and NATS.
4. Share API rate limits between copies, or enforce them at the proxy.
5. Add multi-factor authentication and invitations.
6. Connect the example alerts to an Alertmanager.
7. Reduce the commits per delivery, which are the limit on throughput.
