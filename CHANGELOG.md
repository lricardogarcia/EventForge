# Changelog

This project follows [Semantic Versioning](https://semver.org).

## Unreleased: 1.0.0

First version.

- Event ingestion with project API keys and idempotency keys; `202` only after the commit.
- Signed webhook delivery through a transactional outbox, NATS JetStream and horizontally scalable workers.
- Retries with exponential backoff and jitter, `Retry-After`, dead letters and manual replay.
- Recovery from crashes of any process and from the loss of the broker, with leases and fencing tokens.
- Organizations, projects, three roles, scoped API keys and an audit log.
- Protection of outbound requests against SSRF and DNS rebinding.
- Encrypted signing secrets, with rotation of secrets and master keys.
- A dashboard for all of the above, in light and dark themes, from phone to desktop.
- Optional OpenTelemetry, Prometheus, Tempo and Grafana stack with a dashboard and example alerts.
