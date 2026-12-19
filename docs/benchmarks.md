# Benchmarks

Measured on 19 December 2026 with `node benchmark/run.mjs`. These numbers describe one computer on one afternoon. They are not a promise for yours.

## Environment

| | |
|---|---|
| Processor | AMD Ryzen 7 5700G, 16 logical CPUs |
| Memory | 16 GB, of which Docker Desktop had 7.7 GB |
| System | Windows 11, Docker 29.9.3 |
| Stack | One container of each process; PostgreSQL 18 with `fsync` on |
| Event | About 1 KiB of JSON |

The load generator (k6), the whole stack and the receiver shared this computer. **It was in use by other programs during the measurements, including video capture and a browser**, so results vary between runs.

## Results

**Accepting events.** Clients send as fast as they are answered. The project has no endpoint, so this is ingestion alone, with one commit per event.

| Clients | Events per second | p50 | p95 | p99 |
|---|---|---|---|---|
| 10 | 1,571 | 5.7 ms | 8.9 ms | 12.5 ms |
| 50 | 2,365 | 19 ms | 33 ms | 47 ms |
| 200 | 2,260 | 83 ms | 123 ms | 166 ms |

**From acceptance to delivery.** Events arrive at a fixed rate for 60 seconds and go to one endpoint that answers at once.

| Events per second | API p50 | API p95 | Delivered p50 | Delivered p95 | Delivered p99 | Waiting at the end |
|---|---|---|---|---|---|---|
| 100 | 13 ms | 188 ms | 124 ms | 1.4 s | 2.9 s | 0 |
| 300 | 6 ms | 575 ms | 305 ms | 3.0 s | 4.8 s | 0 |
| 600 | 8 ms | 58 ms | 412 ms | 2.2 s | 4.4 s | 8 |

At 300 and 600, the load generator could not start 356 and 76 of its requests in time.

**Draining a backlog** of 20,000 deliveries to 4 endpoints.

| Workers | Deliveries per second |
|---|---|
| 1 | 1,080 |
| 3 | 1,663 |

Every event that was sent was accepted, and every delivery succeeded at the first attempt. The receiver counted each delivery once and saw no overlapping requests.

**Peak use** at 600 events per second: PostgreSQL 6.0 CPUs and 736 MiB, worker 2.3 CPUs and 19 MiB, API 2.1 CPUs and 33 MiB, NATS 0.6 CPUs and 51 MiB.

The raw results are in [`latest.json`](../benchmark/results/latest.json).

## What limits it

Writing the PostgreSQL log to disk. An event with one endpoint needs at least three commits: accept, claim, record. During the 600-per-second runs, most waiting database sessions waited for `WALWrite`. About 600 events per second is the edge for this computer: some runs kept up and others built a backlog, which then drained without loss.

More workers do not remove that limit. They help when receivers are slow.

## A change that came from measuring

The first version polled the outbox every 200 ms. At 100 events per second, that forms bursts of about 20, more than the 16 simultaneous requests allowed per endpoint. The rest was handed back and waited up to half a second.

Polling every 50 ms removed the bursts and made high load worse: commits that used to be grouped were written one by one. So three intervals were compared in alternating runs. Each cell is one run and shows the p95 from acceptance to delivery:

| Interval | 100 per second | 600 per second |
|---|---|---|
| 200 ms | 0.50 s, 0.53 s, 1.83 s | 0.94 s, 0.67 s, 16.7 s |
| 100 ms | 0.11 s, 0.12 s, 0.11 s | 13.7 s, 0.58 s, 0.65 s |
| 50 ms | not compared | 0.54 s, 25.5 s, 13.2 s |

The 50 ms runs come from an earlier session, in which three runs at 200 ms stayed between 0.67 s and 0.78 s. The default is now 100 ms. The high values show the disk limit described above, which no interval avoids. `PUBLISHER_POLL_INTERVAL` changes it. The complete run before the change is in [`baseline-poll-200ms.json`](../benchmark/results/baseline-poll-200ms.json); it was faster in several scenarios that do not depend on this setting, which shows how much the computer itself varied.

## Not measured

Receivers across a real network, several hosts, runs longer than a minute, and databases with many millions of rows.

## Run it yourself

Close other programs first. The complete run takes about ten minutes on a disposable stack.

```powershell
node benchmark/run.mjs
```

Add `--quick` for a short check.
