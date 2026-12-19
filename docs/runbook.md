# Runbook

Run the commands from the repository root. They work in PowerShell and in a POSIX shell unless a block says otherwise.

| Task | |
|---|---|
| Set up | [Start](#start) · [Create the first account](#create-the-first-account) · [Send an event](#send-an-event) · [Add a member](#add-a-member) |
| Operate | [Scale workers](#scale-workers) · [Migrations](#migrations) · [Back up](#back-up) · [Restore](#restore) · [Roll back a version](#roll-back-a-version) · [Rotate keys](#rotate-keys) |
| Solve problems | [Backlog](#resolve-a-backlog) · [NATS](#restart-nats) · [Dead letters](#restore-a-dead-lettered-delivery) · [Blocked URLs](#diagnose-dns-and-ssrf-rejections) · [Traces](#view-traces) · [Logs](#inspect-logs) · [Ports](#port-conflicts) |
| Stop | [Keep data](#stop-without-deleting-data) · [Delete everything](#delete-everything) |

## Start

You need Docker with Compose 2.24 or newer. Create `.env` with random secrets, once:

```powershell
powershell -ExecutionPolicy Bypass -File scripts/setup.ps1
```

On Linux or macOS, run `sh scripts/setup.sh` instead. Keep a copy of `.env` in a safe place: without `EVENTFORGE_MASTER_KEYS`, stored signing secrets cannot be read.

```powershell
docker compose up -d --build --wait
```

| Address | |
|---|---|
| http://localhost:4810 | Dashboard |
| http://localhost:4811 | API; `/health/live` and `/health/ready` report its state |
| http://localhost:4812 | Grafana, with the [observability stack](#view-traces) |

## Create the first account

The command asks for the password, so it stays out of the shell history. It works once.

```powershell
docker compose run --rm cli bootstrap --email owner@example.com --organization "Acme"
```

Scripts can add `-T` after `run` and `--password-stdin` at the end, and pipe the password in.

## Send an event

1. Sign in and create a project.
2. Add an endpoint. For a local test, use `http://receiver:8090/ok`, the bundled receiver. Copy the signing secret; it is shown once.
3. Create an API key with the scope `events:write`. Copy the token; it is shown once.
4. Send a request. The project id is in the address of the dashboard.

```bash
curl -X POST "http://localhost:4811/api/v1/projects/$PROJECT_ID/events" \
  -H "Authorization: Bearer $API_KEY" \
  -H "Idempotency-Key: order-1001" \
  -H "Content-Type: application/json" \
  -d '{"type":"order.created","payload":{"order_id":"1001"}}'
```

```powershell
Invoke-RestMethod -Method Post -Uri "http://localhost:4811/api/v1/projects/$ProjectId/events" `
  -Headers @{ Authorization = "Bearer $ApiKey"; "Idempotency-Key" = "order-1001" } `
  -ContentType "application/json" -Body '{"type":"order.created","payload":{"order_id":"1001"}}'
```

The bundled receiver has paths that misbehave on purpose: `/fail/2` fails twice and then succeeds, `/status/503` always answers 503, and `/slow/6000` answers after 6 seconds.

## Add a member

```powershell
docker compose run --rm cli member add --email viewer@example.com --organization-id ORGANIZATION_ID --role viewer
```

Roles are `owner`, `admin` and `viewer`. `member reset-password --email …` replaces a password and ends the sessions of that account. Roles can be changed and members removed in the dashboard.

## Scale workers

```powershell
docker compose up -d --no-recreate --scale worker=3
```

Each worker sends up to `WORKER_CONCURRENCY` requests at once and uses its own database connections. PostgreSQL accepts 300 in this stack.

## Migrations

They run at every start, before the other processes.

```powershell
docker compose run --rm cli migrate status
```

## Back up

```powershell
docker compose exec -T postgres pg_dump -U eventforge -d eventforge -Fc -f /tmp/eventforge.dump
```

```powershell
docker compose cp postgres:/tmp/eventforge.dump ./eventforge.dump
```

Back up `EVENTFORGE_MASTER_KEYS` too, in another place. NATS needs no backup.

## Restore

This replaces the current database.

```powershell
docker compose stop api publisher scheduler worker
```

```powershell
docker compose cp ./eventforge.dump postgres:/tmp/eventforge.dump
```

```powershell
docker compose exec -T postgres dropdb -U eventforge --force eventforge
```

```powershell
docker compose exec -T postgres createdb -U eventforge eventforge
```

```powershell
docker compose exec -T postgres pg_restore -U eventforge -d eventforge --exit-on-error /tmp/eventforge.dump
```

```powershell
docker compose up -d --wait
```

Deliveries that were open at the time of the backup are sent again. Receivers that deduplicate are not affected.

## Roll back a version

1. [Back up](#back-up).
2. If the new version added a migration, revert it with the **new** image: `docker compose run --rm cli migrate down`. This reverts one migration and can delete data. `migrate status` shows where you are.
3. Check out the previous version and run `docker compose up -d --build --wait`.

If a migration cannot be reverted safely, restore the backup instead.

## Rotate keys

**Signing secret of an endpoint:** open the endpoint in the dashboard and choose to rotate its secret. For 24 hours, requests carry signatures of both secrets. Deploy the new one to the receiver in that time.

**API key:** create a new key, change the application, then revoke the old key. Revocation is immediate.

**Master key:**

1. Generate a key. On Linux or macOS: `openssl rand -base64 32`. In PowerShell:

   ```powershell
   $b = New-Object byte[] 32; [Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($b); [Convert]::ToBase64String($b)
   ```

2. In `.env`, append it with the next version: `EVENTFORGE_MASTER_KEYS=1:OLD,2:NEW`. The highest version encrypts; the others can only decrypt.
3. Restart and encrypt the stored secrets again:

   ```powershell
   docker compose up -d --wait
   ```

   ```powershell
   docker compose run --rm cli keys reencrypt
   ```

4. Remove the old version from `.env` and run `docker compose up -d --wait` again. Keep the old key for as long as you keep backups that need it.

**PostgreSQL password:** run `docker compose exec postgres psql -U eventforge -c "\password eventforge"`, put the same value in `.env`, and run `docker compose up -d --wait`.

**NATS password:** change it in `.env` and run `docker compose up -d --wait`.

## Resolve a backlog

Alerts: `EventForgeOutboxStalled`, `EventForgeBacklogGrowing`.

```powershell
docker compose exec -T postgres psql -U eventforge -d eventforge -c "SELECT status, count(*), min(created_at) FROM deliveries WHERE completed_at IS NULL GROUP BY status"
```

```powershell
docker compose exec -T postgres psql -U eventforge -d eventforge -c "SELECT state, count(*), min(created_at) FROM outbox_messages WHERE state <> 'published' GROUP BY state"
```

| What you see | Meaning | Action |
|---|---|---|
| Many outbox rows that are not published | The publisher cannot reach NATS | Check both with `docker compose ps`; [restart NATS](#restart-nats) |
| Many `queued`, outbox empty | Workers are too few, or stopped | [Scale workers](#scale-workers) |
| Many `processing` | Receivers are slow | Look at the response time in the dashboard; contact the receiver's owner or disable the endpoint |
| Many `retry_scheduled` | Receivers are failing | They are tried again by themselves. Look at the error in the dashboard |

No action is needed to avoid losing events: they are in PostgreSQL.

## Restart NATS

```powershell
docker compose restart nats
```

Publishers and workers reconnect by themselves. If the NATS volume is damaged, it can be deleted. The stream is created again, and the scheduler announces the open deliveries after `SCHEDULER_QUEUED_STALE_AFTER`, 5 minutes by default.

## Restore a dead-lettered delivery

Alert: `EventForgeDeadLetters`.

1. In the dashboard, open Deliveries and filter by "Dead-lettered".
2. Open one, and read its attempts. Repair the receiver or the endpoint URL first.
3. Choose to replay it. A new delivery is created with its own attempts, and the original stays as it is.

With a session, the API does the same: `POST /api/v1/projects/{projectId}/deliveries/{deliveryId}/replay`, with an `Idempotency-Key`.

## Diagnose DNS and SSRF rejections

Alert: `EventForgeAttemptFailures`. Open a failed delivery and read the error of its last attempt.

| Error | Cause | Action |
|---|---|---|
| `blocked_target` | The URL or one of its addresses is not public, or the port is not allowed | Use a public HTTPS address. Ports are set in `WEBHOOK_ALLOWED_PORTS` |
| `dns` | The name does not resolve | Check it from outside: `nslookup NAME 1.1.1.1` |
| `tls` | The certificate is expired, incomplete or for another name | Repair the certificate |
| `redirect_refused` | The receiver answered 3xx | Use the final URL |
| `connection`, `timeout` | The receiver is down, blocked by a firewall or slow | Ask its owner |

One private address among several public ones is enough for a rejection. Never add a production host to `DEV_WEBHOOK_ALLOWLIST`.

## View traces

```powershell
docker compose -f compose.yaml -f compose.observability.yaml up -d --build --wait
```

Open http://localhost:4812 and sign in as `admin`, with `GRAFANA_ADMIN_PASSWORD` from `.env`. The EventForge dashboard is the home page. For traces, choose Explore and the Tempo data source, and search by service name, or paste a `trace_id` from a log line.

To return to the plain stack, run `docker compose up -d --remove-orphans`.

## Inspect logs

```powershell
docker compose logs --since 15m api worker
```

Each line is JSON. Search for the request id of an error message, or for a `delivery_id`:

```powershell
docker compose logs --no-log-prefix worker | Select-String DELIVERY_ID
```

| Alert | Look for |
|---|---|
| `EventForgeApiErrors` | Level `ERROR` in `api`, and the state of PostgreSQL |
| `EventForgeLeasesExpiring` | Restarts and memory limits of `worker` in `docker compose ps` |
| `EventForgeTelemetryMissing` | The logs of `otel-collector` |

## Port conflicts

If a start fails with "port is already allocated", choose free ports in `.env` with `WEB_PORT`, `API_PORT` and `GRAFANA_PORT`, and run `docker compose up -d --wait`. To see who uses a port on Windows:

```powershell
Get-NetTCPConnection -LocalPort 4810 -State Listen | Select-Object OwningProcess
```

## Stop without deleting data

```powershell
docker compose down
```

Workers finish the requests in progress first. `docker compose up -d --wait` continues where they stopped.

## Delete everything

> **Destructive.** This deletes all events, deliveries, accounts and keys. It cannot be undone.

```powershell
docker compose -f compose.yaml -f compose.observability.yaml down --volumes
```
