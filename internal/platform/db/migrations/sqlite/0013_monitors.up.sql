-- 0013_monitors: cron, heartbeat and uptime monitors, their check-ins and hourly uptime results (Phase 9).
-- Never edit this file once merged; add a new migration instead (rule 5). Every table is STRICT.
-- Design and the queries each index serves: docs/specs/2026-11-29-schema-design.md section 14.
-- Every change to a monitor's settings or status writes an activity_log entry in the same transaction (D18).

-- One row per monitor. kind decides which columns are used:
--   cron      : SDK check-ins (check_in envelope items); schedule crontab or interval.
--   heartbeat : pings to /api/v1/heartbeat/{ping_token}; schedule is an interval.
--   uptime    : Telltale requests uptime_url every schedule_interval seconds (unit 'second', >= 30).
--
-- status is the health the UI shows (ok | error | missed | timeout) or an operator state (paused |
-- disabled). A monitor that never checked in is ok with last_checkin_at NULL. next_expected_at is the
-- next scheduled slot and next_due_at the moment it counts as missed (slot + margin); for uptime
-- next_due_at is when the next request runs. Both are NULL while paused or disabled.
CREATE TABLE monitors (
    id                     INTEGER PRIMARY KEY,
    project_id             INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    slug                   TEXT    NOT NULL CHECK (length(slug) BETWEEN 1 AND 50
                                                   AND slug NOT GLOB '*[^a-z0-9_-]*'),
    name                   TEXT    NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    kind                   TEXT    NOT NULL CHECK (kind IN ('cron', 'heartbeat', 'uptime')),
    status                 TEXT    NOT NULL DEFAULT 'ok'
                                   CHECK (status IN ('ok', 'error', 'missed', 'timeout', 'paused', 'disabled')),
    schedule_type          TEXT    NOT NULL CHECK (schedule_type IN ('crontab', 'interval')),
    schedule_crontab       TEXT    CHECK (length(schedule_crontab) BETWEEN 1 AND 100),
    schedule_interval      INTEGER CHECK (schedule_interval > 0),
    schedule_unit          TEXT    CHECK (schedule_unit IN ('year', 'month', 'week', 'day', 'hour', 'minute', 'second')),
    timezone               TEXT    NOT NULL DEFAULT 'UTC' CHECK (length(timezone) BETWEEN 1 AND 64),
    -- Minutes (Sentry units). The margin counts as at least one minute.
    checkin_margin         INTEGER NOT NULL DEFAULT 1 CHECK (checkin_margin BETWEEN 0 AND 40320),
    max_runtime            INTEGER NOT NULL DEFAULT 30 CHECK (max_runtime BETWEEN 1 AND 40320),
    failure_threshold      INTEGER NOT NULL DEFAULT 1 CHECK (failure_threshold BETWEEN 1 AND 720),
    recovery_threshold     INTEGER NOT NULL DEFAULT 1 CHECK (recovery_threshold BETWEEN 1 AND 720),
    consecutive_failures   INTEGER NOT NULL DEFAULT 0 CHECK (consecutive_failures >= 0),
    consecutive_successes  INTEGER NOT NULL DEFAULT 0 CHECK (consecutive_successes >= 0),
    last_checkin_at        INTEGER,
    last_checkin_status    TEXT    CHECK (last_checkin_status IN ('in_progress', 'ok', 'error', 'missed', 'timeout')),
    next_expected_at       INTEGER,
    next_due_at            INTEGER,
    -- Uptime only.
    uptime_url             TEXT    CHECK (length(uptime_url) BETWEEN 1 AND 2048),
    uptime_method          TEXT    CHECK (uptime_method IN ('GET', 'HEAD', 'POST')),
    -- NULL = any 2xx.
    uptime_expected_status INTEGER CHECK (uptime_expected_status BETWEEN 100 AND 599),
    uptime_timeout_ms      INTEGER CHECK (uptime_timeout_ms BETWEEN 100 AND 60000),
    uptime_follow_redirects INTEGER NOT NULL DEFAULT 1 CHECK (uptime_follow_redirects IN (0, 1)),
    -- Last uptime result: {"status_code":200,"duration_ms":81} or {"error":"..."}. JSON object.
    uptime_last_result     TEXT    NOT NULL DEFAULT '{}'
                                   CHECK (json_valid(uptime_last_result) AND json_type(uptime_last_result) = 'object'),
    -- Unguessable public tokens (26 lowercase base32 characters, 130 bits): heartbeat URL and badge URL.
    ping_token             TEXT    CHECK (length(ping_token) = 26),
    badge_token            TEXT    NOT NULL CHECK (length(badge_token) = 26),
    created_at             INTEGER NOT NULL,
    updated_at             INTEGER NOT NULL,
    CHECK ((schedule_type = 'crontab') = (schedule_crontab IS NOT NULL)),
    CHECK ((schedule_type = 'interval') = (schedule_interval IS NOT NULL AND schedule_unit IS NOT NULL)),
    CHECK (kind = 'cron' OR schedule_type = 'interval'),
    CHECK ((schedule_unit = 'second') = (kind = 'uptime')),
    CHECK (kind <> 'uptime' OR schedule_interval >= 30),
    CHECK ((kind = 'uptime') = (uptime_url IS NOT NULL AND uptime_method IS NOT NULL AND uptime_timeout_ms IS NOT NULL)),
    CHECK ((kind = 'heartbeat') = (ping_token IS NOT NULL)),
    CHECK (status NOT IN ('paused', 'disabled') OR (next_due_at IS NULL AND next_expected_at IS NULL))
) STRICT;

-- Check-in routing: (project, slug) → monitor; also the project's monitor list and the FK cascade.
CREATE UNIQUE INDEX monitors_project_slug ON monitors (project_id, slug);
-- Missed-check-in job (kind IN cron, heartbeat) and uptime scheduler (kind = uptime): due monitors only.
CREATE INDEX monitors_due ON monitors (kind, next_due_at) WHERE next_due_at IS NOT NULL;
-- Heartbeat ping and badge lookups by token.
CREATE UNIQUE INDEX monitors_ping_token ON monitors (ping_token) WHERE ping_token IS NOT NULL;
CREATE UNIQUE INDEX monitors_badge_token ON monitors (badge_token);

-- Check-ins of cron and heartbeat monitors: from SDKs (check_in_id set), heartbeat pings, and the
-- server-made missed / timeout rows. Uptime results are not stored one per request (uptime_hourly).
CREATE TABLE check_ins (
    id          INTEGER PRIMARY KEY,
    monitor_id  INTEGER NOT NULL REFERENCES monitors (id) ON DELETE CASCADE,
    -- The SDK's check_in_id (16 bytes); NULL for pings and server-made rows.
    check_in_id BLOB    CHECK (length(check_in_id) = 16),
    status      TEXT    NOT NULL CHECK (status IN ('in_progress', 'ok', 'error', 'missed', 'timeout')),
    -- The scheduled slot the check-in belongs to, when known.
    expected_at INTEGER,
    started_at  INTEGER NOT NULL,
    finished_at INTEGER,
    duration_ms INTEGER CHECK (duration_ms >= 0),
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL,
    CHECK ((status = 'in_progress') = (finished_at IS NULL))
) STRICT;

-- A monitor's check-in history newest first (rowid tiebreak), retention by age per monitor, FK cascade.
CREATE INDEX check_ins_monitor_started ON check_ins (monitor_id, started_at);
-- Closing an in_progress check-in by the SDK's id.
CREATE UNIQUE INDEX check_ins_monitor_check_in_id ON check_ins (monitor_id, check_in_id) WHERE check_in_id IS NOT NULL;
-- Timeout job: the few check-ins still running.
CREATE INDEX check_ins_in_progress ON check_ins (started_at) WHERE status = 'in_progress';

-- Uptime results per monitor per hour: checks made, how many failed, summed response time (for the mean).
CREATE TABLE uptime_hourly (
    monitor_id   INTEGER NOT NULL REFERENCES monitors (id) ON DELETE CASCADE,
    bucket_start INTEGER NOT NULL CHECK (bucket_start % 3600000 = 0),
    checks       INTEGER NOT NULL CHECK (checks > 0),
    failures     INTEGER NOT NULL CHECK (failures BETWEEN 0 AND checks),
    total_ms     INTEGER NOT NULL CHECK (total_ms >= 0),
    PRIMARY KEY (monitor_id, bucket_start)
) STRICT, WITHOUT ROWID;
