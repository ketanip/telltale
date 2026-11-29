# Telltale SDK conformance fixtures

Raw traffic recorded from **current Sentry SDKs**, so the ingest endpoint is built and tested against what SDKs
really send. Everything here is a test tool; production code never imports it. All data is made up (keys, users,
emails, hosts are `127.0.0.1`/`example.com`; machine-specific paths and hardware are scrubbed).

## Re-capture

```bash
./test/conformance/capture.sh
```

It builds and starts `capture/` (a tiny Go HTTP server), runs every Python, Node and browser scenario against it
(`POST /__scenario?sdk=..&name=..` switches the scenario on the one running server), then prints a summary and a
scrub check (no username, hostname or `/Users/` in any request file or decompressed body). Old `request*.json` and
`body*.bin` files are replaced; `expect.yml` files next to them are kept. Needs `go`, `uv`, `node`, `pnpm` and a local
headless Chromium (found in `~/Library/Caches/ms-playwright/chromium_headless_shell-*`, or set `CHROMIUM_PATH`).
Packages come from PyPI and npm; nothing is sent to sentry.io.

Each run draws new random ids, timestamps and ports. Bump the SDK versions below on purpose, re-capture, and review
the diff: that is how protocol drift shows up.

## Pinned versions

| Part | Version |
| --- | --- |
| `sentry-sdk` (Python 3.13, via `uv`, `python/uv.lock`) | **3.0.1** |
| `@sentry/node`, `@sentry/browser`, `@sentry/esbuild-plugin` (`js/pnpm-lock.yaml`) | **11.20.0** |
| `esbuild` / `playwright-core` | 0.28.2 / 1.65.1 |
| Chromium used for the browser run | headless shell 159 (playwright build 1255) |
| `brotli` (only for `python/compression_br`) | 1.2.0 |

## Fixture layout

```
fixtures/<python|node|browser>/<scenario>/
  request.json    method, path, raw_query, all headers (Host is included)
  body.bin        the request body, byte for byte as received (still gzip/br compressed if the SDK compressed it)
  request-2.json, body-2.bin, ...   further requests of the same scenario, numbered in arrival order
fixtures/browser/_sourcemaps/       app.min.js + app.min.js.map of the debug-ID bundle (for source-map work)
```

Several requests per scenario are normal: SDKs send the event, a session update and so on as separate envelopes, and
arrival order is not fixed. OPTIONS preflights are recorded too (`body.bin` empty). The answer is always
`200 {"id": "<event_id or 32 zeros>"}` with permissive CORS headers.

## Scenarios

Names are the same in every SDK where the SDK can do it.

| Scenario | Python | Node | Browser | What it sends |
| --- | :-: | :-: | :-: | --- |
| `exception` | x | x | x | raised and captured error with tags, user (id, email, ip), contexts, extra, breadcrumbs, release, environment |
| `exception_uncaught` | | | x | error thrown from a timer, caught by the global handler |
| `message` | x | x | x | `capture_message` at level warning |
| `custom_fingerprint` | x | x | x | event with `fingerprint: ["payment-gateway", "timeout"]` |
| `cron_checkin` | x | x | | `check_in` in_progress then ok (with monitor config) |
| `cron_checkin_error` | x | x | | `check_in` in_progress then error |
| `cron_monitor_decorator` / `cron_with_monitor` | x | x | | monitor decorator / `withMonitor`, one ok run and one failing run |
| `sessions` | x | x | x | release-health session started and ended normally (`exited`) |
| `sessions_crashed` | x | x | | session ended `crashed` by an unhandled exception |
| `transaction` | x | x | x | performance data (see "What changed" below: `span` items, not `transaction`) |
| `transaction_static` | | x | | classic `transaction` item (`traceLifecycle: 'static'`) |
| `attachment` | x | x | x | event plus an `attachment` item |
| `feedback` | x | x | x | user feedback (`feedback` item) |
| `log` | x | x | x | structured logs (`log` item container) |
| `metric` | x | x | x | metrics (`trace_metric` item container) |
| `compression_gzip` / `compression_none` | x | x | | body gzip-compressed vs plain |
| `compression_br` | x | | | `Content-Encoding: br` |
| `exception_minified` | | | x | error from the minified bundle with a debug ID (event carries `debug_meta`) |
| `cors_preflight` | | | x | custom header forces a real `OPTIONS` preflight before the `POST` |

## What the current SDKs actually do (worth knowing for ingest)

- **Auth:** Python sends `X-Sentry-Auth: Sentry sentry_key=..., sentry_version=7, sentry_client=...`; Node and
  browser send `sentry_key`, `sentry_version`, `sentry_client` in the **query string** and no auth header.
  All post to `/api/<project>/envelope/`. Browser bodies use `Content-Type: text/plain;charset=UTF-8`.
- **Compression:** Python gzips (level 9) by default, `br` only if the `brotli` package is installed (then br is the
  *default*), and no compression with level 0. Node gzips only bodies above 32 KiB. The browser SDK does not compress
  (the browser may advertise `Accept-Encoding: gzip, deflate, br, zstd`, but that is for responses).
- **What changed:** tracing from all three SDKs is now sent as one **`span`** envelope item (span v2,
  `application/vnd.sentry.items.span.v2+json`, container with `item_count`), not a `transaction` item. Logs and
  metrics are `log` / `trace_metric` containers. Telltale does not keep any of these, so they are accept-and-drop
  fixtures. The classic `transaction` item only appears with the Node `traceLifecycle: 'static'` option.
- **Sessions:** Node and browser start a session at init on their own and send a session item for it, so the
  `session` fixtures also contain that automatic session. Python sends the session item when it ends.
- **CORS:** a plain browser `POST` is a "simple" request and triggers **no** preflight (`text/plain`, no custom
  header). `cors_preflight` shows the preflight a custom header causes (for example a tunnel or custom transport).
- **Envelope header** may carry `trace` (with `public_key`, `release`, `environment`), `sdk`, `sent_at`; `event_id` is
  missing for session, log, metric and span-only envelopes.

## SDK gaps and workarounds

- **Python feedback:** sentry-sdk 3.0.1 has no feedback API. The `python/feedback` fixture builds the same `feedback`
  envelope item with the SDK's own `Envelope` class and transport, so the item shape is real but the call is manual.
- **Python logs:** there is no `enable_logs` option in 3.x; `sentry_sdk.logger` sends logs directly.
- **Python `sessions_crashed`** uses the SDK's `excepthook` integration (the unhandled-exception path).
- **Not emitted during these runs:** `client_report` items (the SDKs send them on a 30 s timer, scenarios end sooner),
  session aggregates (`sessions` item), profiles, replays, `statsd`/`metric_buckets` (replaced by `trace_metric`).

## Source maps (debug ID)

`js/build-browser.mjs` builds `browser-dist/app.min.js` (minified, with a debug ID) and its map. `@sentry/esbuild-plugin`
works offline and injects the runtime snippet, but it only writes `debug_id` into the map during upload (which needs an
auth token and the network), so the build script does the rest of what `sentry-cli sourcemaps inject` does itself: it
adds `debug_id` to the `.map` and a `//# debugId=` comment to the bundle (`sentry-cli` is not installed here). The map
keeps source content only for our own file to stay small. Both files are copied to `fixtures/browser/_sourcemaps/`;
the debug ID is random per build, so the bundle, map and the `exception_minified` fixture always belong to one run.

## Layout of the harness

- `capture/main.go` capture server (`-addr`, `-out`, `-sdk`, `-scenario` flags; it is a test tool, not the telltale binary)
- `python/` `pyproject.toml`, `uv.lock`, `scenarios.py`, `run.py` (launcher), `summarize.py` (summary + scrub check)
- `js/` `package.json`, `pnpm-lock.yaml`, `node-scenarios.mjs`, `browser-scenarios.mjs`, `browser/` (page source), `build-browser.mjs`
- `capture.sh` runs everything

## Expectations and the runner

Every fixture directory has an `expect.yml` (format: `EXPECT_FORMAT.md`): status, response body and headers, the
outcome of every envelope item in order, and the extracted records (spec section 7). Values that change per capture
are matchers (`$header_event_id`, `$any`, `$re:…`, `$client_ip`). A few fixtures use `setup` to cover server-side
rules with real SDK traffic: `browser/exception`, `browser/attachment`, `browser/cors_preflight` (host-only and
multi-entry allowed origins), `browser/metric` (origin not allowed → 403), `node/log` (disabled key → 403),
`node/exception` (`ip: anonymize`).

```
test/conformance/
  runner/          loader + strict expect.yml validator, replayer, matchers, checks (library; unit tests)
  fixture_test.go  fixture mode (default)
  live_test.go     live mode (opt-in)
  scrub_test.go    which Scrubber fixture mode uses (nil until task 3.8 lands)
```

### Fixture mode (default)

```bash
go test ./test/conformance/...
```

Validates **every** `expect.yml` first and reports all schema errors at once (unknown keys, wrong types, bad
matchers, count rule, one entry per request file in order, and a drift check: `items` must match the item types of
the captured envelope). Then, per fixture (`t.Run("<sdk>/<scenario>")`), it builds `ingest.NewHandler` with
recording fakes (KeyResolver from the fixture's key and `setup`, Queue, OutcomeRecorder, unlimited Quotas, a fixed
clock at 2026-11-29T07:25:00Z inside the capture window), serves it on a loopback `httptest` server and replays
each request over one connection (exact method, path, query, headers, body; requests captured without
`Content-Length` are sent chunked). Failures read `<sdk>/<scenario> <file> <path>: want <x>, got <y>`. A fixture with
`pending:` is reported as skipped. No network, no database.

### Live mode (opt-in, end-to-end)

```bash
TELLTALE_CONFORMANCE_LIVE=1 go test -run TestLive -timeout 30m ./test/conformance/
```

Run it only when the backend is done (owner rule). It builds `./cmd/telltale`, writes a conformance `telltale.yml`,
runs `telltale migrate` and `telltale serve`, installs the pinned SDKs (`uv sync`, `pnpm install`, browser
bundle), and starts a recording proxy. Each scenario script gets the proxy's port, so the SDK's DSN points at the
proxy; the proxy answers `POST /__scenario` itself and forwards everything else to telltale with an
`X-Telltale-Conformance-Seq: <n>` header. The same checks then run on the live responses; `$header_event_id` refers
to the live envelope. Each live request is paired with the first unused captured request of the same shape (method
and envelope item types) whose checks pass, else the first of that shape: SDKs do not fix the order of concurrent
sends (a browser message before its session, a Node `error` check-in before `in_progress`), and a browser that
cached a preflight (`Access-Control-Max-Age`) sends fewer OPTIONS than at capture. A live request with no captured
counterpart, or a captured non-preflight request that never arrived, is reported as drift to review.

**What telltale must provide for live mode** (test-only, off by default):

| Piece | Contract |
| --- | --- |
| Config | `conformance: {enabled: true}` in `telltale.yml` turns the endpoints below on. Never set in production. |
| `POST /__conformance/setup` | Body `{"project_id": 1, "public_keys": ["<32 hex>", …], "key": "active\|disabled\|unknown", "allowed_origins": ["*"], "ip": "keep\|anonymize\|drop"}`. Creates or resets the project and keys as `setup` says, clears recorded observations, answers 2xx. |
| `GET /__conformance/observations/<seq>` | For the ingest request that carried `X-Telltale-Conformance-Seq: <seq>`: `{"outcomes_recorded": bool, "outcomes": [{"item_index", "item_type", "kind", "reason"}], "records": {"events": [{<record field>: value}], "check_ins": […], "sessions": […], "session_aggregates": […], "client_reports": […]}}`, i.e. the `OutcomeBatch` and the work units' `Records()` (times as RFC 3339). |

Telltale implements this in `internal/modules/ops/conformance` (wired in `internal/app/wire.go` only when
`conformance.enabled` is true; config refuses it unless `server.listen` is a loopback address, and `serve` logs a
warning). Setup resets the project with `projects.Repository.PutFixedProject` (fixed id and keys, no inbound filters,
no daily cap, spike sampling off) and switches scrubbing to the fixed conformance set with the requested `ip`.
Observations wait until the batch writer has finished with the request's work units. When it is off,
`/__conformance/*` answers 404. Needs `go`, `uv`, `node`,
`pnpm`, Chromium (see Re-capture) and cached packages (otherwise `uv`/`pnpm` download them).
