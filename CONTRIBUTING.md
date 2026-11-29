# Contributing to Telltale

Thanks for helping. Telltale is a self-hosted, Sentry®-compatible error tracker: one Go binary with an embedded React
UI, SQLite and Litestream backups.

## Development setup

You need:

- Go 1.27
- Node 26
- pnpm 11

```bash
git clone https://github.com/ketanip/telltale.git
cd telltale
cd web && pnpm install && cd ..
make build        # web UI, then a static binary in bin/telltale
make run          # migrate and run with telltale.example.yml on :7419 (GET /healthz)
cd web && pnpm dev   # UI dev server
```

## Before you open a pull request

```bash
make review
```

It runs the format check (`gofmt`), `go vet`, the Go tests, and web lint and typecheck. Fix everything it reports.
Run focused tests for the packages you changed, for example `go test ./internal/modules/errortracker/...`.

If you change the management API, regenerate the OpenAPI document and the frontend SDK:

```bash
make gen          # writes web/openapi.json and the Hey API SDK in web/src/api
```

Commit the generated output. Never edit `web/src/api` by hand.

## Project layout

| Path | What |
| --- | --- |
| `cmd/telltale` | The binary: `serve` and the ops commands (`migrate`, `backup`, `restore`, `admin`, `doctor`, `init`) |
| `internal/app` | Composition root (`wire.go`): the only place that picks concrete adapters |
| `internal/modules/` | `ingest`, `errortracker`, `sourcemaps`, `releases`, `monitors`, `alerts`, `notifications`, `projects`, `identity`, `ops` |
| `internal/platform/` | Shared code: adapter registry, config (`telltale.yml`), database (Bun), event bus, clock |
| `internal/server` | HTTP server and route mounting |
| `internal/api` | Management API (huma v2, OpenAPI 3.1 at `/openapi.json`) |
| `web/` | Vite, React 19, Tailwind v4 and shadcn components |
| `test/conformance` | Sentry® SDK conformance fixtures and runner |
| `deploy/` | The systemd unit |

Each module package holds its model, service, ports, HTTP handlers, MCP tools and events. Read its `doc.go` first.

## Rules that matter

1. **Never break a Sentry® SDK.** Ingest is `POST /api/{project_id}/envelope/` only. Unknown or unsupported item types
   are accepted and dropped, never rejected. Any ingest change must pass the conformance suite.
2. **Respect module boundaries.** Modules in `internal/modules/*` never import each other's internals. They talk
   through a small service interface or through domain events on `internal/platform/eventbus`.
3. **Ports and adapters.** Module code depends on interfaces, never on a concrete adapter, a database driver or config
   loading. Concrete choices live only in `internal/app/wire.go`. A new adapter must pass its port's shared contract
   suite.
4. **Migrations are forward-only.** Add a new migration. Never edit a migration that has been merged, and never write a
   "down". Telltale never migrates automatically in production. Write SQLite-specific SQL only inside a SQLite adapter.
5. **One writer.** All SQLite writes go through the single batching writer.
6. **The frontend talks to the backend only through the generated Hey API SDK** in `web/src/api/`. No `fetch`, no
   axios, no hand-written URLs. Use the shadcn components in `web/src/components/ui/`.
7. **Configuration comes only from `telltale.yml`.** Do not read environment variables or add command-line flags for
   settings. Never hardcode a host; build absolute URLs from the configured base URL.
8. **Every state change writes an activity entry with its actor** (`user`, `agent` or `system`, plus how it arrived:
   ui, api, cli or mcp) in the same transaction. The actor comes from the authenticated token or session, never from
   the request body.
9. **No secrets or personal data** in code, tests, logs or commits. Test data is always made up.

## Pull requests

- Work on a branch and keep each pull request to one change.
- Add or update tests for the behaviour you changed. UI changes are checked by hand, not with UI component tests.
- Describe what changed and why, and how you checked it.
- Do not mention or claim legal compliance anywhere in code, docs or the UI. Telltale is provided as is.

## Releasing

This section is for maintainers. A release is a git tag `vMAJOR.MINOR.PATCH`. Releases are built **locally** by the
maintainer and uploaded to a GitHub release with the `gh` CLI; no workflow builds or publishes them.

**What a release contains** (`dist/` after `make release`):

| File | Platform |
| --- | --- |
| `telltale-<version>-linux-amd64` | Linux x86-64 |
| `telltale-<version>-linux-arm64` | Linux ARM |
| `telltale-<version>-darwin-arm64` | macOS on Apple Silicon |
| `telltale-<version>-darwin-amd64` | macOS on Intel |
| `sha256sums.txt` | SHA-256 of each binary |

Each binary is static (`CGO_ENABLED=0`), contains the web UI, and is built with `-trimpath` and the version stamped in.
`telltale version` prints it; a plain `make build` prints `dev`. Windows is not built.

**Steps**

1. Be on the commit to release, on the main branch, with a clean tree and a green `make review`.
2. Build: `scripts/release.sh v0.1.0`. It refuses a dirty tree or an existing tag, runs `make review`, builds `dist/`,
   verifies `sha256sums.txt` and the version stamp, and prints the publish commands. It pushes nothing.
3. Publish (the commands it prints):

   ```bash
   git tag -a v0.1.0 -m "Telltale v0.1.0"
   git push origin main v0.1.0
   gh release create v0.1.0 dist/telltale-v0.1.0-* dist/sha256sums.txt --title "Telltale v0.1.0" --notes-file CHANGELOG.md
   ```

   A version with a dash (`v0.2.0-rc.1`) gets `--prerelease`.
4. Check the release page: four binaries and `sha256sums.txt`.

**Verifying a download**

```bash
sha256sum --check --ignore-missing sha256sums.txt     # macOS: shasum -a 256 --check --ignore-missing sha256sums.txt
chmod +x telltale-v0.1.0-linux-amd64 && ./telltale-v0.1.0-linux-amd64 version
```

**If something goes wrong**

- **`make review` failed in the script:** fix it on the main branch and run the script again. If a tag was already
  pushed but no release was published, delete it (`git push origin :refs/tags/v0.1.0` and `git tag -d v0.1.0`) and tag
  again. Never reuse a tag that already has a published release;
  use the next patch version.
- **Wrong version in `telltale version`:** the script's stamp check stops the release. Check
  `make -n release-go | grep ldflags`.
- **Rolling back a bad release:** deploy the previous binary. If the bad release ran a migration, restore the database
  from backup first, because migrations are never reversed (see "Upgrading" in the README).
