# Security design

This page describes the controls. The [threat model](threat-model.md) lists what they protect against and what remains open. To report a vulnerability, see [SECURITY.md](../SECURITY.md).

## Identity

| Who | Credential | Can do |
|---|---|---|
| A person | Session cookie, after email and password | What their role allows in each organization |
| An application | API key of one project | `events:write`, `events:read` or both, in that project only |

| Role | Read | Manage projects, endpoints, keys; replay | Audit log | Rename the organization, manage members |
|---|---|---|---|---|
| owner | ✓ | ✓ | ✓ | ✓ |
| admin | ✓ | ✓ | ✓ | |
| viewer | ✓ | | | |

No role can send events; that always needs an API key. There is no default account and no public sign-up. `bootstrap` creates the first owner and refuses to run twice. Asking for something in another organization gives `404`, so the answer does not reveal what exists.

## Sessions

- The cookie holds 256 random bits. The database holds only their SHA-256.
- The cookie is `HttpOnly` and `SameSite=Lax`. In production it is also `Secure` with the `__Host-` prefix.
- A sign-in always creates a new session. Sessions end after 2 idle hours, after 12 hours, on sign-out and on a password reset.
- Requests that change something must carry an `Origin` from `ALLOWED_ORIGINS`.
- Within 15 minutes, sign-in allows 5 failures per account and address, 50 per address and 100 per account. The counters are in the database, so all API copies share them. Every failure gives the same answer.

## Secrets

- API keys and signing secrets are shown once and cannot be read back.
- Signing secrets are encrypted with a master key from the environment. Master keys have versions, so they can be [rotated](runbook.md#rotate-keys).
- The setup script generates every secret at random. Processes refuse to start without them, or while a placeholder remains. Every setting can also be read from a file, with the suffix `_FILE`.
- Logs contain no payloads, tokens, passwords or cookies. A test searches the logs of a whole stack for them.

## Outbound requests

Endpoint URLs come from users, so each request could be aimed at your own network. Before each attempt, the worker:

1. parses the URL again and accepts only `https`, allowed ports (443 and 8443 by default) and public names or addresses, without credentials or unusual spellings of an IP address;
2. resolves the name, and refuses it if **any** answer is private, loopback, link-local, reserved, multicast or an IPv6 form that embeds an IPv4 address;
3. connects to one of the addresses it just checked, without resolving again, which defeats DNS rebinding;
4. verifies the TLS certificate against the original name;
5. never follows a redirect, ignores proxy variables, and reads at most 64 KiB of the answer, which it does not store.

`DEV_WEBHOOK_ALLOWLIST` permits exact `name:port` pairs over plain HTTP, for the bundled receiver. Processes refuse to start if it is set while `APP_ENV=production`.

Add an egress firewall in production as a second barrier: allow workers to reach the internet, PostgreSQL and NATS, and nothing else.

## Containers

Application containers run as a non-root user with a read-only root file system, no capabilities and `no-new-privileges`. PostgreSQL and NATS are on an internal network. Published ports are bound to `127.0.0.1`.

## Browser

Pages carry a Content-Security-Policy that allows only scripts with a fresh nonce, forbids framing and limits connections to the same origin. Payloads are rendered as text. The browser tests fail on any policy violation.

## Before you go to production

- [ ] Set `APP_ENV=production`, an `https` address in `ALLOWED_ORIGINS`, and an empty `DEV_WEBHOOK_ALLOWLIST`.
- [ ] Put a TLS reverse proxy in front of the dashboard, and set `TRUSTED_PROXY_CIDRS` so that limits see real client addresses.
- [ ] Do not start the demo `receiver`.
- [ ] Keep `EVENTFORGE_MASTER_KEYS` in a secret manager, and back it up separately from the database.
- [ ] Use a managed or replicated PostgreSQL with `sslmode=verify-full`, and separate roles for migrations and for the application.
- [ ] Restrict egress with a firewall.
- [ ] Connect an Alertmanager to the [example alerts](../deploy/observability/alerts.yml).
- [ ] Schedule backups, and rehearse a restore.
