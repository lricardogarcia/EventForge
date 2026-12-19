# Contributing

Bug reports, questions and pull requests are welcome. For anything large, please open an issue first. Report security problems [privately](SECURITY.md).

## Work on the code

You need Docker and Node.js 20 or newer. Go is optional, because the tasks run it in a container. `node scripts/dev.mjs` lists all tasks; `make` offers the same ones.

```powershell
node scripts/dev.mjs setup
```

```powershell
node scripts/dev.mjs up
```

For the dashboard with live reload, stop the `web` container, keep the rest running, and use pnpm in `web/`:

```powershell
docker compose stop web
```

```powershell
pnpm install
```

```powershell
$env:API_INTERNAL_URL = "http://localhost:4811"; pnpm dev
```

## Before you open a pull request

- Run `node scripts/dev.mjs lint` and `test-integration`. If you changed delivery, the Compose files or the dashboard, run `verify`.
- Add a test that fails without your change.
- Change [`openapi/eventforge.yaml`](openapi/eventforge.yaml) together with the API, then run `pnpm generate` in `web/`.
- Add a new file to [`migrations`](migrations) instead of editing a released one, with a working `Down` section.
- Describe visible changes in [`CHANGELOG.md`](CHANGELOG.md).
- Write code, comments, commit messages and documentation in English.
- Use synthetic data only.

## Rules that reviews insist on

- The API answers `202` only after the commit.
- No network call inside a database transaction.
- A worker records a result only while it holds the lease, and acknowledges NATS only after the commit.
- Every query for tenant data is limited to an organization or a project.
- Payloads and credentials never reach a log.

Contributions are licensed under [Apache-2.0](LICENSE).
