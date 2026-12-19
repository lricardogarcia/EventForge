# 0006. Differences from the suggested layout

Status: accepted

The specification suggests a directory structure and asks for an explanation of differences.

| Suggested | Here | Reason |
|---|---|---|
| `deploy/k8s` | Absent | Optional in the specification, and untested manifests would be a false promise. See [0005](0005-docker-compose.md). |
| `test/fixtures` | `test/lib` | Tests create their data through the public API. `test/lib` holds the code that starts disposable stacks. |
| | `test/observability` | Checks metrics, traces, alerts and the dashboard against real series. |
| Commands only in `Makefile` | `scripts/dev.mjs`, called by the `Makefile` | Windows has no `make`. Both run the same code. |
| sqlc | SQL by hand with pgx | The statements that claim, fence and lease are the core of the system and are easier to review in place. |

The project uses the chi router, the goose migration library and pnpm, as suggested.
