# Conformance expectation format (`expect.yml`)

fp task 1.5 · Read with `docs/specs/2026-11-29-ingest-protocol-design.md` (the ingest spec). The spec defines what
Telltale must do. This file defines how one fixture states what it expects, so the Go conformance runner (task 1.6)
can check it.

## 1. Where it lives

The capture tool writes the raw files. They are fixed; never edit them by hand:

```
test/conformance/fixtures/<sdk>/<scenario>/
  request.json, body.bin          first request (method, path, raw_query, headers) + raw body bytes
  request-2.json, body-2.bin, …   further requests of the same scenario, in arrival order
  notes.md                        optional, free text
  expect.yml                      this format, written by hand, kept across re-captures
```

`<sdk>` is `python`, `node` or `browser`. Directories starting with `_` (e.g. `_sourcemaps`) are not fixtures. A
fixture directory without `expect.yml` makes the runner fail, so a new scenario cannot slip in unchecked.

## 2. How the runner uses it

1. **Server setup.** The runner starts Telltale with a fixed conformance `telltale.yml`: `compliance.mode: none`,
   default scrubbing (`passwords`, `auth_headers`, `cookies`, `card_numbers`), `ip: keep`, no rate limits, no
   daily cap, spike sampling off, a large queue. It creates the project named by the fixture's path
   (`/api/<project_id>/envelope/`) with the public key found in the fixture's auth (`X-Sentry-Auth` or query
   `sentry_key`), and allowed origins `["*"]`. `setup` (section 3.1) can change three of these per fixture.
2. **Replay.** It sends every `request*.json` in file order (`request.json`, `request-2.json`, `request-3.json`, …)
   with the exact method, path, query, headers and body bytes. Only `Host` is rewritten. Hop-by-hop headers are
   left to the HTTP client. One fixture's requests go over one connection, in order, because later requests may
   depend on earlier ones (a check-in `ok` after its `in_progress`).
3. **Observation.** Each request is checked against its entry in `requests`:
   - the HTTP response: status, body shape, selected headers;
   - the **outcome** recorded for every envelope item (`OutcomeRecorder` port, spec section 12);
   - the **records** handed to the queue (`Queue` port): one extracted record per kept item, using the record
     field names of spec section 7.
   In fixture mode the runner runs ingest in-process with recording fakes behind those two ports. In live mode
   (real SDK scripts against a running server) it reads the same data from a test-only endpoint. Neither mode
   depends on the database schema.
4. **Result.** A fixture passes when every check of every request passes. The runner prints each failure as
   `<sdk>/<scenario> <file> <path.to.field>: want <x>, got <y>`.

## 3. Schema

Strict: **an unknown key at any level is an error**, a missing required key is an error, and a wrong type is an
error. The runner validates every `expect.yml` before replaying anything and reports all schema errors at once.

### 3.1 Top level

| Key | Type | Required | Meaning |
| --- | --- | --- | --- |
| `version` | int | yes | Format version. Must be `1`. |
| `scenario` | string | yes | `<sdk>/<scenario>`. Must equal the directory path (catches copy-paste mistakes). |
| `description` | string | yes | One line: what the SDK did. |
| `pending` | string | no | If set, the runner reports the fixture as skipped with this reason instead of failing. Use it only for a known gap that has a linked open question (e.g. `"Q20: unhandled session status undecided"`). |
| `setup` | map | no | Per-fixture changes to the server setup (below). |
| `requests` | list | yes | One entry per `request*.json` file, in file order. Every file must have exactly one entry, and every entry must name an existing file. |

`setup` keys (all optional):

| Key | Type | Default | Meaning |
| --- | --- | --- | --- |
| `allowed_origins` | list of strings | `["*"]` | Project allowed origins (spec section 3). |
| `key` | `active` \| `disabled` \| `unknown` | `active` | `disabled` creates the key disabled; `unknown` does not create it at all (tests 401). |
| `ip` | `keep` \| `anonymize` \| `drop` | `keep` | `privacy.scrubbing.ip` for this run. |

### 3.2 A request entry

| Key | Type | Required | Meaning |
| --- | --- | --- | --- |
| `file` | string | yes | `request.json`, `request-2.json`, … |
| `response` | map | yes | See 3.3. |
| `items` | list | when status is `200` | One entry per envelope item, in envelope order (3.4). The count must match the items the parser found. **Not allowed** when status is not `200` (nothing is processed then). |
| `events` | list of records | see below | Records of kept `event` items, in envelope order (3.5). |
| `check_ins` | list of records | see below | Records of kept `check_in` items. |
| `sessions` | list of records | see below | Records of kept `session` items. |
| `session_aggregates` | list of records | see below | One record per aggregate bucket of kept `sessions` items. |
| `client_reports` | list of records | see below | Records of kept `client_report` items. |

**Count rule:** for each record list, the number of entries must equal the number of kept items of that type in
`items` (for `session_aggregates`, the number of buckets). A list that would be empty is left out. A list for a type
with no kept items is an error. An entry `{}` checks nothing but still counts, so "one event was enqueued" is
written as `events: [{}]`.

For an OPTIONS preflight entry: `response` only (no `items`, no records).

### 3.3 `response`

| Key | Type | Required | Meaning |
| --- | --- | --- | --- |
| `status` | int | yes | Exact HTTP status. |
| `body` | `id` \| `empty` \| `error` \| `none` | yes | `id`: JSON object with exactly one key `id` equal to `response.id` if given, otherwise the envelope header `event_id` (lowercase, no dashes). `empty`: exactly `{}`. `error`: JSON object with a string `detail`. `none`: zero-length body (preflight). |
| `id` | string | no | Only with `body: id`. Overrides the default id. |
| `detail` | string or matcher | no | Only with `body: error`. Checks the `detail` text. |
| `headers` | map of header name → string or matcher | no | Checked headers only; others are ignored. Names are case-insensitive. Use `$absent` to require that a header is missing. |

### 3.4 `items`

| Key | Type | Required | Meaning |
| --- | --- | --- | --- |
| `type` | string | yes | The item header `type`, exactly as sent. |
| `outcome` | `kept` \| `dropped` \| `filtered` \| `rate_limited` \| `sampled` \| `invalid` \| `too_large` | yes | `kept`: enqueued. `dropped`: accepted-and-dropped type (spec 5.4). The others as in spec sections 6–9. |
| `reason` | string | no | Only for `filtered` (filter name), `rate_limited` (reason code), `invalid` (reason). |

### 3.5 Records

A record is a map from **record field name** to an expected value. Only the listed fields are checked (a subset
match); an unknown field name is an error. Field names come from spec section 7:

| Record list | Allowed field names |
| --- | --- |
| `events` | `event_id`, `timestamp`, `received`, `level`, `platform`, `logger`, `transaction`, `server_name`, `release`, `dist`, `environment`, `message`, `handled`, `exception.type`, `exception.value`, `exception.module`, `exception.mechanism.type`, `exception.mechanism.handled`, `exception.mechanism.synthetic`, `exceptions_count`, `frame.filename`, `frame.abs_path`, `frame.module`, `frame.function`, `frame.lineno`, `frame.colno`, `frame.in_app`, `frame.context_line`, `frames_count`, `user.id`, `user.email`, `user.username`, `user.ip_address`, `tags`, `fingerprint`, `contexts.os.name`, `contexts.os.version`, `contexts.browser.name`, `contexts.browser.version`, `contexts.runtime.name`, `contexts.runtime.version`, `contexts.device.family`, `contexts.device.model`, `contexts.trace.trace_id`, `contexts.trace.span_id`, `request.url`, `request.method`, `breadcrumbs_count`, `sdk.name`, `sdk.version`, `debug_ids` |
| `check_ins` | `check_in_id`, `monitor_slug`, `status`, `duration`, `release`, `environment`, `monitor_config.schedule.type`, `monitor_config.schedule.value`, `monitor_config.schedule.unit`, `monitor_config.checkin_margin`, `monitor_config.max_runtime`, `monitor_config.timezone`, `monitor_config.failure_issue_threshold`, `monitor_config.recovery_threshold`, `trace_id` |
| `sessions` | `sid`, `did`, `seq`, `init`, `started`, `timestamp`, `duration`, `status`, `errors`, `release`, `environment`, `ip_address` |
| `session_aggregates` | `started`, `did`, `exited`, `errored`, `abnormal`, `crashed`, `unhandled`, `release`, `environment` |
| `client_reports` | `timestamp`, `discarded` |

Value rules:

| Expected value | Matches |
| --- | --- |
| string, int, float, bool | Equal after the record's normalisation (spec section 7). Ints and floats compare as numbers (`3` equals `3.0`). |
| time fields (`timestamp`, `started`, `received`) | An RFC 3339 string; compared as instants with 1 ms tolerance. |
| `$any` | Present and not null. |
| `$absent` | Not present, or null. |
| `$re:<pattern>` | String matching the RE2 pattern; the pattern is **anchored** (must match the whole value). |
| `$header_event_id` | Equal to the envelope header `event_id` of this request (normalised). |
| `$client_ip` | Equal to the IP address the runner connected from (for `{{auto}}` / `infer_ip` checks). |
| `$$…` | The literal string starting with one `$` (escape). |
| list (`fingerprint`, `debug_ids`, `discarded`) | Same length, same order, element by element. `discarded` entries are `{reason, category, quantity}` and are compared **ignoring order**. `debug_ids` entries are `{code_file, debug_id}`. |
| `tags` (map) | Subset: every listed tag must be present with a matching value; other tags (including derived ones) are ignored. A value `$absent` requires the tag to be missing. |

Values that change on every re-capture (ids, trace ids, timestamps, ports) are written as `$header_event_id`,
`$any` or `$re:…`, so a re-capture only changes `expect.yml` when SDK behaviour changes. A re-capture that changes
the number or order of request files needs a review of `expect.yml`; that review is the drift check (README
"Re-capture").

## 4. Worked examples

Values come from the 29 Nov 2026 capture (sentry-sdk 3.0.1, @sentry/browser 11.20.0); all data is made up.

### 4.1 Python exception (`python/exception/expect.yml`)

One gzip envelope with `X-Sentry-Auth`, one `event` item with `length`. sentry-python sends no `in_app`, so the top
frame is the last one; the default config keeps the email (`emails` is not a default rule set) and the IP (`keep`).

```yaml
version: 1
scenario: python/exception
description: captured ValueError with tags, user, contexts, extra and three breadcrumbs (gzip, X-Sentry-Auth)
requests:
  - file: request.json
    response:
      status: 200
      body: id
      headers:
        X-Sentry-Rate-Limits: $absent
    items:
      - type: event
        outcome: kept
    events:
      - event_id: $header_event_id
        level: error
        platform: python
        release: py-app@1.0.0
        environment: production
        server_name: conformance-host
        handled: true
        exception.type: ValueError
        exception.value: card declined for amount 1999
        exception.mechanism.type: generic
        exception.mechanism.handled: true
        exceptions_count: 1
        frames_count: 2
        frame.function: charge_card
        frame.filename: scenarios.py
        frame.abs_path: /app/scenarios.py
        frame.module: scenarios
        frame.lineno: 63
        frame.in_app: $absent
        user.id: user-1001
        user.email: jane.doe@example.com
        user.ip_address: 203.0.113.7
        tags:
          feature: checkout
          region: eu-test
        fingerprint: $absent
        contexts.runtime.name: CPython
        contexts.trace.trace_id: $re:[0-9a-f]{32}
        breadcrumbs_count: 3
        sdk.name: sentry.python
        sdk.version: 3.0.1
```

### 4.2 JS browser exception (`browser/exception/expect.yml`)

Three uncompressed `text/plain` POSTs with query auth and an `Origin` header. The SDK's automatic session comes
first, then the event, then a session update. JSON items have no `length`. The app set a user IP, so it is kept as
is, although the browser sends `infer_ip: auto`.

```yaml
version: 1
scenario: browser/exception
description: captured Error in the browser with tags, user and breadcrumbs, plus the automatic session
setup:
  allowed_origins: ["127.0.0.1"]   # host-only entry: any scheme and port (spec section 3)
requests:
  - file: request.json
    response:
      status: 200
      body: empty
      headers:
        Access-Control-Allow-Origin: $re:http://127\.0\.0\.1:\d+
        Access-Control-Expose-Headers: $re:.*x-sentry-rate-limits.*
    items:
      - type: session
        outcome: kept
    sessions:
      - sid: $re:[0-9a-f]{32}
        init: true
        status: ok
        errors: 1
        did: user-1001
        release: web-app@1.0.0
        environment: production
        ip_address: 203.0.113.7
  - file: request-2.json
    response:
      status: 200
      body: id
    items:
      - type: event
        outcome: kept
    events:
      - event_id: $header_event_id
        level: error
        platform: javascript
        release: web-app@1.0.0
        environment: production
        handled: true
        exception.type: Error
        exception.value: card declined for amount 1999
        exception.mechanism.type: generic
        frames_count: 4
        frame.function: chargeCard
        frame.filename: $re:http://127\.0\.0\.1:\d+/app\.js
        frame.lineno: 10783
        frame.colno: 9
        frame.in_app: true
        user.id: user-1001
        user.ip_address: 203.0.113.7
        tags:
          feature: checkout
          region: eu-test
        request.url: $re:http://127\.0\.0\.1:\d+/index\.html\?scenario=exception&port=\d+
        breadcrumbs_count: 2
        sdk.name: sentry.javascript.browser
        sdk.version: 11.20.0
        debug_ids: $absent
  - file: request-3.json
    response:
      status: 200
      body: empty
    items:
      - type: session
        outcome: kept
    sessions:
      - init: false
        status: ok
        errors: 1
        release: web-app@1.0.0
```

### 4.3 Cron check-in (`python/cron_checkin/expect.yml`)

Two gzip envelopes: `in_progress` with the monitor config, then `ok` with the same `check_in_id` and no config.
sentry-python puts an `event_id` in the header of check-in envelopes, so the body is `id`.

```yaml
version: 1
scenario: python/cron_checkin
description: capture_checkin in_progress with crontab monitor_config, then ok with duration 12.5
requests:
  - file: request.json
    response:
      status: 200
      body: id
    items:
      - type: check_in
        outcome: kept
    check_ins:
      - check_in_id: $re:[0-9a-f]{32}
        monitor_slug: nightly-report
        status: in_progress
        duration: $absent
        release: py-app@1.0.0
        environment: production
        monitor_config.schedule.type: crontab
        monitor_config.schedule.value: "0 2 * * *"
        monitor_config.timezone: UTC
        monitor_config.checkin_margin: 5
        monitor_config.max_runtime: 30
        monitor_config.failure_issue_threshold: 2
        monitor_config.recovery_threshold: 1
        trace_id: $re:[0-9a-f]{32}
  - file: request-2.json
    response:
      status: 200
      body: id
    items:
      - type: check_in
        outcome: kept
    check_ins:
      - monitor_slug: nightly-report
        status: ok
        duration: 12.5
        monitor_config.schedule.type: $absent
```

The `check_in_id` of both requests must be equal. The format does not compare values across requests; the monitors
module's own tests cover pairing. This keeps the format simple.

### 4.4 Shorter patterns

Accept-and-drop (`python/transaction`, span v2 container, no `event_id` in the header):

```yaml
requests:
  - file: request.json
    response: { status: 200, body: empty }
    items:
      - { type: span, outcome: dropped }
```

Event plus attachment (`node/attachment/request-2.json`): `items: [{type: event, outcome: kept}, {type: attachment,
outcome: dropped}]` and `events: [{exception.value: missing-key}]`.

Preflight (`browser/cors_preflight/request.json`): `response: {status: 204, body: none, headers:
{Access-Control-Allow-Headers: "$re:.*x-sentry-auth.*"}}`.

## 5. Writing rules

- Check what the spec promises, not incidental payload details: an exception, the top frame, release/environment,
  user id, tags, fingerprint, check-in status/slug, session status/counts. Do not check every module or context.
- Every kept item gets a record entry, even if only `{}`.
- Prefer exact values for what the scenario script sets (`card declined for amount 1999`, `nightly-report`), and
  `$re:` / `$any` / `$header_event_id` for what changes per capture.
- Made-up data only (CLAUDE.md rule 10). Fixtures already use `example.com`, `127.0.0.1` and documentation IP
  ranges such as `203.0.113.0/24`.
