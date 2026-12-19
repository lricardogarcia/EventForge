# 0005. Docker Compose instead of Kubernetes

Status: accepted

## Context

The project must run on a fresh computer with Windows or Linux, without paid services, and show how it behaves when parts of it fail.

## Decision

Docker Compose is the only supported way to run v1.0. Kubernetes manifests are not included, because they were not tested.

## Consequences

- One command starts everything, and the fault tests use the same file as the user.
- One host is a single point of failure. Production needs a replicated PostgreSQL and a NATS cluster.
- Nothing in the code depends on Compose. Processes take their settings from the environment, expose `/health/live` and `/health/ready`, stop gracefully on `SIGTERM` and keep no local state, so they suit any orchestrator.
