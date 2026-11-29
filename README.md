<p align="center">
  <a href="https://ketanip.github.io/telltale/">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset="site/assets/banner-dark.png">
      <img alt="Telltale: catch every error, keep your SDKs, own your data. Built for AI agents from the ground up." src="site/assets/banner.png">
    </picture>
  </a>
</p>

<p align="center">
  A fast, self-hosted, <b>Sentry®-compatible</b> error tracker in one Go binary.<br>
  Your apps keep their Sentry® SDKs and change one line: the DSN.<br>
  <b>✦ Built for AI agents from the ground up.</b>
</p>

<p align="center">
  <a href="https://github.com/ketanip/telltale/releases/latest"><img alt="Latest release" src="https://img.shields.io/github/v/release/ketanip/telltale?label=release&color=ffd60a&labelColor=14130f"></a>
  <a href="https://github.com/ketanip/telltale/actions/workflows/ci.yml"><img alt="CI" src="https://img.shields.io/github/actions/workflow/status/ketanip/telltale/ci.yml?branch=main&label=ci&labelColor=14130f"></a>
  <a href="LICENSE"><img alt="MIT license" src="https://img.shields.io/badge/license-MIT-blue?labelColor=14130f"></a>
  <img alt="Go 1.27" src="https://img.shields.io/badge/go-1.27-00ADD8?labelColor=14130f">
  <img alt="Go test coverage 73%" src="https://img.shields.io/badge/coverage-73.3%25-brightgreen?labelColor=14130f">
  <img alt="Go tests 441" src="https://img.shields.io/badge/go%20tests-441-brightgreen?labelColor=14130f">
  <img alt="No telemetry" src="https://img.shields.io/badge/telemetry-none-2ea44f?labelColor=14130f">
</p>

<p align="center">
  <a href="https://ketanip.github.io/telltale/"><b>Website</b></a> ·
  <a href="#quick-start"><b>Quick start</b></a> ·
  <a href="https://github.com/ketanip/telltale/releases/latest"><b>Download</b></a> ·
  <a href="#built-for-ai-agents"><b>AI agents</b></a> ·
  <a href="#screenshots"><b>Screenshots</b></a>
</p>

<p align="center"><b>Install on a fresh Linux server in one line:</b></p>

```bash
curl -fsSL https://ketanip.github.io/telltale/install.sh | sudo bash
```

<p align="center">
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="site/assets/shots/issues-dark.webp">
  <img alt="Telltale issues list: grouped errors across projects with event counts and status" src="site/assets/shots/issues-light.webp">
</picture>
</p>

<p align="center"><b>Go · single binary · zero setup · built-in HTTPS (Let's Encrypt) · continuous S3 backups</b><br><sub>No Docker, no Postgres, no Redis, no Kafka. SQLite on your own disk, streamed to S3 with Litestream.</sub></p>

## By the numbers

| | |
| --- | --- |
| **8,570 events/s** | stored at 10,000 envelopes/s offered, on one laptop (Apple M5, 16 GiB, load generator on the same machine) |
| **0.89 ms** | ingest p99 latency at 8,000 envelopes/s |
| **44 / 44** | live conformance fixtures passing with the real Sentry® Python, Node and browser SDKs |
| **73.3 %** | Go test coverage (statements), across 49 packages |
| **441** | Go tests, plus 3 fuzz targets (envelope parser) and 10 benchmarks |
| **150** | management API operations, documented with OpenAPI 3.1 |
| **1** | static binary, with the web UI inside; **0** outbound calls you did not configure |

## Why

- **Drop-in.** Current Sentry® SDKs work unchanged. Only the DSN changes: `https://<key>@your-host/<project_id>`.
- **One file to run.** A static binary with the UI inside. No Docker, Postgres, Redis, Kafka or ClickHouse.
- **Cheap to operate.** SQLite on local disk, replicated to S3 (or a second disk) with point-in-time restore.
- **Built for AI agents from the ground up.** MCP tools are generated from the same API. Agents get their own tokens,
  trust levels and budgets, claim issues, write notes and propose fixes; a person approves; the activity log always
  shows what an agent did.
- **Manage it your way.** UI, API, CLI and MCP all use the same API and the same permission checks.
- **No telemetry.** The binary makes no outbound calls except the ones you configure.

Scope: one organisation, many projects. This is a focused v1, not a full Sentry® clone.

## Features

| Area | What it does |
| --- | --- |
| Errors | Envelope ingestion, grouping into issues, regressions, search, resolve, ignore, snooze, assign, merge, comments |
| Noise control | Inbound filters (browser extensions, crawlers, localhost, old browsers, message and release patterns), rate limits, daily caps |
| JavaScript | Source maps uploaded with `sentry-cli` (debug IDs and release files), applied before grouping |
| Releases | Releases, deploys, environments, release health (crash-free sessions and users), "resolve in next release" |
| Monitoring | Cron monitors (SDK check-ins), heartbeat URLs, uptime checks, status badges |
| Alerts | Rules for new issues, regressions, spikes and monitor failures |
| Notifications | E-mail, Slack, signed webhooks, Telegram, weekly digest |
| Agents | MCP server, agent tokens with trust levels, approvals, `llms.txt` |
| Access | Username and password, optional TOTP two-factor, roles, API and agent tokens, IP allowlist, an activity log of every change |
| Privacy | Scrubbing of personal data before storage, IP anonymising, data modes `none`, `gdpr`, `hipaa`, `strict`, retention. **Not a compliance feature:** see the [warning](#data-modes) |
| Operations | Continuous S3 backups with verify and restore, health and Prometheus metrics, `telltale doctor`, automatic HTTPS |

Not in v1: performance tracing, logs, session replay and profiling. Telltale accepts that data and drops it, so SDKs
never break.

## Screenshots

<table>
<tr>
<td width="50%"><b>Issue detail</b> with stack trace, agent claim and one-click actions<br><br>
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="site/assets/shots/issue-detail-dark.webp">
  <img alt="Issue detail with a Python stack trace" src="site/assets/shots/issue-detail-light.webp">
</picture></td>
<td width="50%"><b>Monitors</b>: cron check-ins, heartbeat URLs and uptime checks<br><br>
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="site/assets/shots/monitors-dark.webp">
  <img alt="Monitors list with cron, heartbeat and uptime monitors" src="site/assets/shots/monitors-light.webp">
</picture></td>
</tr>
<tr>
<td><b>Agents</b>: changes proposed over MCP wait for a person to approve<br><br>
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="site/assets/shots/agents-dark.webp">
  <img alt="Pending agent proposals with Approve and Reject buttons" src="site/assets/shots/agents-light.webp">
</picture></td>
<td><b>Activity log</b>: every change with its actor, person, agent or system<br><br>
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="site/assets/shots/activity-dark.webp">
  <img alt="Activity log showing user, agent and system actions" src="site/assets/shots/activity-light.webp">
</picture></td>
</tr>
<tr>
<td><b>Alert rules</b> for new issues, regressions, spikes and monitor failures<br><br>
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="site/assets/shots/alerts-dark.webp">
  <img alt="Alert rules list" src="site/assets/shots/alerts-light.webp">
</picture></td>
<td><b>Release health</b>: crash-free sessions and users per release<br><br>
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="site/assets/shots/release-dark.webp">
  <img alt="Release detail with crash-free sessions chart" src="site/assets/shots/release-light.webp">
</picture></td>
</tr>
</table>

All data in the screenshots is made up.

## Quick start

### One line on a fresh server (EC2, any VPS)

On a Linux server with systemd (Ubuntu, Debian, Amazon Linux, …), amd64 or arm64:

```bash
curl -fsSL https://ketanip.github.io/telltale/install.sh | sudo bash
```

It downloads the latest release, checks its SHA-256, installs the binary, a `telltale` system user, the config
`/etc/telltale/telltale.yml` and the systemd service, runs the migrations, starts Telltale on
`http://<server-ip>:7419` and prints the one-time admin password. Open port 7419 in your firewall or security group.

With your own domain and automatic HTTPS (point the DNS name at the server first, open ports 80 and 443):

```bash
curl -fsSL https://ketanip.github.io/telltale/install.sh | sudo bash -s -- --domain errors.example.com
```

Run the same command again to upgrade: the config and data are kept, the new binary is installed, migrations run and
the service restarts. Read the script before you run it ([`scripts/install.sh`](scripts/install.sh)). Backups stay off
until you set them up (see [Backups](#backups)).

### Manual install

1. **Download** the binary for your platform from the [latest release](https://github.com/ketanip/telltale/releases/latest).
   Builds exist for Linux (amd64, arm64) and macOS (arm64, amd64). Check it against `sha256sums.txt`, then make it
   executable:

   ```bash
   sha256sum --check --ignore-missing sha256sums.txt   # macOS: shasum -a 256 --check --ignore-missing sha256sums.txt
   mv telltale-v0.1.0-linux-amd64 telltale && chmod +x telltale
   ./telltale version
   ```

2. **Create the config.** `init` asks a few questions and writes `telltale.yml` next to the binary:

   ```bash
   ./telltale init
   ```

3. **Create the database and start the server.** `serve` refuses to start until the database is migrated:

   ```bash
   ./telltale migrate
   ./telltale serve        # listens on :7419 unless you chose otherwise
   ```

4. **Sign in.** On first start Telltale creates the user `admin` and prints a one-time password once in the console
   (or the journal under systemd). Open the `url` you chose, sign in as `admin` and set a new password. Lost it? Stop
   the server and run `./telltale admin reset-password`.
5. **Create a project** in the UI. Its **DSN** is on the project's keys page.
6. **Point your Sentry® SDK at the DSN.** Nothing else changes:

   ```python
   import sentry_sdk
   sentry_sdk.init(dsn="https://<key>@telltale.example.com/1", release="web-shop@1.4.2")
   ```

7. **Send a test error** and watch the issue appear.

Telltale accepts `POST /api/<project_id>/envelope/`, which every current Sentry® SDK uses. Very old SDKs that use the
legacy `/store/` endpoint are not supported. Set a `release` in your SDK: release health and "resolve in next release"
depend on it.

`./telltale doctor` checks the config, files, database, disk, backups, certificate, clock and ports.

## Configuration

All settings live in one file, `telltale.yml`, read from next to the binary or from `--config <path>`. Telltale reads no
environment variables and takes no command-line flags for settings. Unknown keys are an error, so a typo fails at
startup with a message naming the key.

[`telltale.example.yml`](telltale.example.yml) lists every setting with its default and a comment. The main sections:

| Section | What it controls |
| --- | --- |
| `url`, `data_dir` | The public address (DSNs, links, cookies are built from it) and where the database lives (local disk only, never NFS or EFS) |
| `server` | Listen address, HTTPS mode (`auto` Let's Encrypt, `manual`, or `off` behind a proxy), trusted proxies |
| `database`, `ingest` | SQLite tuning, request and event size limits, queue and batch writer |
| `privacy`, `compliance` | Scrubbing rules and the data mode |
| `auth` | Password rules, session timeouts, two-factor, lockout, IP allowlist |
| `backup` | S3 or file replica, intervals, retention, encryption key |
| `monitors`, `notifications` | Uptime and cron monitors, SMTP and channel settings |
| `self_monitoring` | Telltale's own health alerts |

## Commands

```text
telltale serve | migrate | init | doctor | version
telltale admin reset-password [user]
telltale backup status | now | verify | genkey <file>
telltale restore --to <file> [--timestamp <time>] [--force]
telltale project create --slug <slug>     # a development shortcut; the UI and API manage projects
```

Every command that needs settings takes `--config <path>`.

## Backups


Telltale backs up its database continuously with Litestream, built into the binary. Each committed change is copied to
the replica about once a second. A full snapshot is written every 24 hours by default, and snapshots are kept for 7
days. You can restore the database as it was at any second inside that window.

Set it up in `telltale.yml`. This example uses an S3 bucket and an encryption key:

```yaml
backup:
  replica: s3                          # s3 | file
  s3:
    bucket: my-telltale-backups
    path: telltale/prod
    region: eu-central-1               # for other stores set endpoint instead
    access_key_id_file: /etc/telltale/s3-access-key-id
    secret_access_key_file: /etc/telltale/s3-secret-access-key
  encryption:
    key_file: /etc/telltale/backup.key
```

Create the key with `telltale backup genkey /etc/telltale/backup.key`. Backup files are encrypted on the server before
upload. **Keep a copy of the key off the server.** Without it no backup can be restored. A `file` replica must be a
directory on another disk, not inside `data_dir`. Use an S3 access key that can reach only that bucket. Telltale uses
only the credentials in `telltale.yml`, never AWS environment variables or instance roles.

Check and use backups with:

```bash
telltale backup status        # restore window, snapshots, replication lag
telltale backup verify        # restores the latest backup to a temp file, runs an integrity check, compares row counts
telltale backup now           # take a snapshot now (before an upgrade, for example)
telltale restore --to /tmp/restored.db --timestamp 2026-11-28T09:00:00Z   # restore to a new file
```

`restore` always writes a new file and checks it before moving it into place. It replaces the live database only with
`--force` and only while the server is stopped. The server also test-restores its latest backup every 24 hours by
default. A backup you have never restored is a hope, not a backup.

## Run as a service

On a Linux server, run Telltale under systemd with HTTPS. About 20 minutes.

1. **Create a user and folders.**

   ```bash
   sudo useradd --system --home-dir /var/lib/telltale --shell /usr/sbin/nologin telltale
   sudo install -d -m 0750 -o root -g telltale /etc/telltale
   sudo install -d -m 0700 -o telltale -g telltale /var/lib/telltale
   ```

2. **Install the binary** from a release (`linux-amd64` or `linux-arm64`):

   ```bash
   sudo install -m 0755 -o root -g root telltale-v0.1.0-linux-amd64 /usr/local/bin/telltale
   telltale version
   ```

3. **Point a DNS record** such as `telltale.example.com` at the server. For automatic HTTPS, ports 80 and 443 must be
   reachable from the internet.
4. **Write the config.** `init` asks for the public address, HTTPS mode, data folder, data mode and backups:

   ```bash
   sudo telltale init --config /etc/telltale/telltale.yml
   sudo chown root:telltale /etc/telltale/telltale.yml /etc/telltale/backup.key
   sudo chmod 0640 /etc/telltale/telltale.yml /etc/telltale/backup.key
   ```

   Set `data_dir: /var/lib/telltale`. If a reverse proxy does HTTPS for you, choose HTTPS mode `off` and set
   `server.trusted_proxies`.
5. **Check, migrate, install the unit and start.** Run the ops commands as the `telltale` user so files in the data
   folder stay readable by the service:

   ```bash
   sudo -u telltale telltale doctor  --config /etc/telltale/telltale.yml
   sudo -u telltale telltale migrate --config /etc/telltale/telltale.yml
   sudo install -m 0644 deploy/telltale.service /etc/systemd/system/telltale.service
   sudo systemctl daemon-reload
   sudo systemctl enable --now telltale
   ```

6. **Sign in.** Read the one-time `admin` password from `sudo journalctl -u telltale -n 50`, then open your URL.

[`deploy/telltale.service`](deploy/telltale.service) runs the service unprivileged with a read-only file system apart
from its data folder, and with the usual systemd sandboxing. Day to day:

| Task | Command |
| --- | --- |
| Status and logs | `systemctl status telltale`, `journalctl -u telltale -f` |
| Apply a config change | `sudo systemctl restart telltale` |
| Reload a manual TLS certificate | `sudo systemctl reload telltale` |
| Health checks for monitoring | `GET /healthz` (process up), `GET /readyz` (database and writer ready) |

## Upgrading

An upgrade replaces the binary and runs `telltale migrate`. Database changes are versioned and only go forward:
`telltale serve` never changes the schema and refuses to start while migrations are pending. There is no "down". To
go back to an older version, restore the backup you took before upgrading.

```bash
# 1. Snapshot first, and check it
sudo -u telltale telltale backup now    --config /etc/telltale/telltale.yml
sudo -u telltale telltale backup verify --config /etc/telltale/telltale.yml

# 2. Replace the binary (keep the old one)
sudo cp /usr/local/bin/telltale /usr/local/bin/telltale.previous
sudo install -m 0755 telltale-v0.2.0-linux-amd64 /usr/local/bin/telltale

# 3. Stop, migrate, start
sudo systemctl stop telltale
sudo -u telltale telltale migrate --config /etc/telltale/telltale.yml
sudo systemctl start telltale

# 4. Check
sudo -u telltale telltale doctor --config /etc/telltale/telltale.yml
curl -fsS https://telltale.example.com/readyz
```

SDKs retry, so a short restart loses nothing. New settings always have defaults, so a config that worked before keeps
working. If the new version misbehaves, put the old binary back only if no migration ran. If one did, restore the
pre-upgrade backup first, because an old binary does not understand a newer schema. Events accepted after that backup
are lost, so upgrade at a quiet time. Read the release notes before each upgrade.

Without backups configured, stop the service and copy the whole `data_dir` (`telltale.db`, `telltale.db-wal` and
`secret.key` together) before you upgrade.

## API, CLI and MCP

### Built for AI agents

Telltale was designed for AI coding agents from the start, not with a plug-in added later:

- **MCP server** at `<url>/mcp`: tools are generated from the management API's OpenAPI spec, filtered by the token's scopes.
- **Agent tokens** (`tt_agent_...`) with a trust level: `read_only`, `approval` (every change becomes a proposal a
  person approves) or `full`. Agents can never discard, delete or act as admin.
- **Claims** with leases so agents do not collide, **structured notes** (root cause, fix plan, handoff) and **fix links**
  that resolve an issue when the pull request merges.
- **Budgets and rate limits** per agent, and **triggers** that call your agent (signed) when an issue appears.
- **`/llms.txt`** and **`/api/v1/agent/context`** describe the instance for an agent; **"Copy for agent"** turns an issue
  into a ready prompt.
- The **activity log** records every agent action as agent, with the approving person.


Everything the UI does goes through one management API, so one permission check covers the UI, the CLI and MCP.

**API.** OpenAPI 3.1 at `<url>/openapi.json`, operations under `/api/v1/`. Authenticate with an API token
(`Authorization: Bearer tt_api_...`) created in the UI under Tokens. A token carries only the scopes you give it, and
a few operations (sign-in, creating tokens, member and organisation changes) need a signed-in person.

**CLI (Restish).** Telltale has no CLI of its own. [Restish](https://rest.sh) reads the OpenAPI document and turns each
operation into a command:

```bash
restish api configure telltale https://telltale.example.com/openapi.json
restish telltale list-issues --query 'is:unresolved level:error' --project web-shop
restish telltale resolve-issue WEB-SHOP-142 resolution: in_next_release
```

Put your API token in the Restish profile as an `Authorization: Bearer` header. Adding `X-Telltale-Via: cli` makes the
activity log record the change as made from the command line.

**MCP for AI agents.** The remote MCP server is at `<url>/mcp` (Streamable HTTP). An agent connects with an **agent
token** (`tt_agent_...`). Everything it does is recorded as done by that agent. Its **trust level** sets what it may do:

| Trust level | State changes (resolve, ignore, assign, ...) | Comments | Discard and delete |
| --- | --- | --- | --- |
| `read_only` | Refused | Refused | Never |
| `approval` (default) | Become proposals that a person approves in the UI | Allowed | Never |
| `full` | Happen at once, shown as the agent | Allowed | Never |

Agents never get the admin scope. Each agent also has a per-minute rate limit and a daily action budget. For Claude Code:

```bash
claude mcp add --transport http telltale https://telltale.example.com/mcp \
  --header "Authorization: Bearer tt_agent_..."
```

`<url>/llms.txt` describes the server and every operation in plain text for LLMs.

## Data modes

> [!CAUTION]
> **Provided as is, with no warranty. Not certified for HIPAA, GDPR, SOC 2 or any other standard; you are solely
> responsible for your deployment and compliance.**
>
> - Data modes are presets of default settings, not a compliance feature. A mode named `gdpr` or `hipaa` does not make
>   you compliant.
> - Scrubbing is pattern-based and will miss personal data it does not recognise, such as names or free text in error
>   messages.
> - The authors accept no liability for any loss, breach, fine or damage. Get your own legal advice before storing
>   personal or health data.

A data mode is a preset of defaults, set with one line in `telltale.yml`:

```yaml
compliance:
  mode: gdpr    # none | gdpr | hipaa | strict
```

| Mode | What it sets |
| --- | --- |
| `none` (default) | Events stored exactly as the SDK sent them: no scrubbing, IP addresses kept |
| `gdpr` | Scrubbing on (passwords, auth headers, cookies, card numbers, e-mail addresses), IPs anonymised, stricter sign-in defaults |
| `hipaa` | All scrub rule sets, IPs dropped, request bodies, cookies, query values and some user fields removed, two-factor for everyone, short sessions |
| `strict` | As `hipaa`, and also removes `extra`, breadcrumb data and `user.email`, with the shortest sessions |

You can override any single value, looser or stricter. Overrides are logged at startup and shown as "customised" by
`telltale doctor`. A mode is a starting point. It does not make a deployment lawful, secure or fit for any purpose, and
you are responsible for checking it against your own needs. Event retention is an organisation setting (default 90
days); the modes do not change it.

## Performance

These numbers were measured on one machine: an Apple M5 laptop (4 performance and 6 efficiency cores, 16 GiB, internal
SSD), with default settings, pure-Go SQLite, and the load generator running on the same machine. A server with the CPU
to itself should do at least as well, but that was not measured.

| Measurement | Result |
| --- | --- |
| Live ingest at 8,000 envelopes/s offered (about 7,000 error events/s plus check-ins and sessions) | ingest p99 0.89 ms, queue never above 2 |
| Live ingest at 10,000 envelopes/s offered | every error event accepted (about 9,000/s), ingest p99 1.8 ms |
| Saturation (single writer) | about 8,500 stored events/s, beyond which Telltale answers 429 instead of growing memory |
| Reads during ingest at 2,000 envelopes/s | issue list p99 0.92 ms, free-text search p99 12.8 ms, project facets p99 23.6 ms |
| Writer benchmark (store only, made-up events) | about 21,500 events/s end to end |

The live runs replayed recorded SDK traffic over HTTP against a real `telltale serve`. Backups and the embedded UI were
off during those runs. Results on your hardware, disk and traffic will differ, so measure before you size a server.

## Building from source

You need Go 1.27, Node 26 and pnpm 11.

```bash
make build     # build the web UI, then a static binary in bin/telltale
make run       # migrate and run with telltale.example.yml on :7419
make test      # Go tests
make review    # format check, vet, tests, web lint and typecheck: run before a PR
```

## Contributing

Contributions are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md). To report a security problem, see
[SECURITY.md](SECURITY.md).

## No warranty, no liability

Telltale is provided "as is", without warranty of any kind, express or implied. It is not certified for HIPAA,
GDPR, SOC 2 or any other law or standard, and using it does not make you compliant with any of them. **You, the
operator, are solely and fully responsible** for your deployment, your data, its security, its backups and your
compliance. The authors accept no liability for any loss, breach, fine or damage that comes from using it.

## Trademarks

Sentry® is a registered trademark of Functional Software, Inc. Telltale is an independent project and is not
affiliated with, endorsed by or sponsored by Functional Software, Inc. "Sentry-compatible" only means that Telltale accepts
data from Sentry® SDKs.

## License

MIT. See the [LICENSE](LICENSE) file.
