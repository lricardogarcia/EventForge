# Third-party licenses

EventForge is licensed under [Apache-2.0](../LICENSE). Nothing it links to conflicts with that. Checked on 19 December 2026 against the pinned versions.

| Part | Licenses | Notes |
|---|---|---|
| Go modules in the binary | Apache-2.0, MIT, BSD-3-Clause | OpenTelemetry, NATS client, gRPC: Apache-2.0. pgx, chi, goose: MIT. `golang.org/x`, protobuf, uuid: BSD-3-Clause |
| npm packages in the dashboard | MIT, Apache-2.0, ISC, BSD-3-Clause | |
| Fonts Instrument Sans and JetBrains Mono | OFL-1.1 | Served by the dashboard itself |
| Browser data of caniuse-lite | CC-BY-4.0 | Used while building |
| libvips, through sharp | LGPL-3.0-or-later | A separate shared library that Next.js installs for image processing. EventForge does not use it directly |

These programs run as separate containers, and are neither modified nor distributed by this repository:

| Program | License |
|---|---|
| PostgreSQL | PostgreSQL License |
| NATS Server, OpenTelemetry Collector, Prometheus | Apache-2.0 |
| Grafana, Tempo | AGPL-3.0 (optional) |
| k6 | AGPL-3.0 (benchmark only) |

To list the licenses of the dashboard's packages, run this in `web/`:

```powershell
pnpm licenses list --prod
```
