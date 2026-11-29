-- 0002_organisation_projects: the organisation (one row, D3), projects and their DSN keys.
-- Never edit this file once merged; add a new migration instead (rule 5). Every table is STRICT.
-- Design and the queries each index serves: docs/specs/2026-11-29-schema-design.md.
--
-- Conventions for every table from 0002 on: times are INTEGER Unix milliseconds, UTC; booleans are
-- INTEGER 0/1 with a CHECK; JSON columns are TEXT with a json_valid CHECK and are read whole, never
-- queried inside.

-- One organisation per install (D3, D17). The row exists from the start; the first-run wizard renames
-- it. The public base URL is not here: it comes only from telltale.yml (D21).
CREATE TABLE organisation (
    id                      INTEGER PRIMARY KEY CHECK (id = 1),
    name                    TEXT    NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    slug                    TEXT    NOT NULL CHECK (length(slug) BETWEEN 1 AND 50
                                                    AND slug NOT GLOB '*[^a-z0-9-]*'),
    -- Earlier slugs, still accepted by the sentry-cli endpoints (D17). JSON array of strings.
    slug_aliases            TEXT    NOT NULL DEFAULT '[]'
                                    CHECK (json_valid(slug_aliases) AND json_type(slug_aliases) = 'array'),
    timezone                TEXT    NOT NULL DEFAULT 'UTC',
    event_retention_days    INTEGER NOT NULL DEFAULT 90 CHECK (event_retention_days BETWEEN 1 AND 3650),
    -- NULL = keep activity forever (D18 default).
    activity_retention_days INTEGER CHECK (activity_retention_days >= 1),
    alert_throttle_seconds  INTEGER NOT NULL DEFAULT 300 CHECK (alert_throttle_seconds >= 0),
    require_2fa             INTEGER NOT NULL DEFAULT 0 CHECK (require_2fa IN (0, 1)),
    -- Branding text and colours (D25) and other small settings; images live in branding_assets (Phase 5).
    settings                TEXT    NOT NULL DEFAULT '{}'
                                    CHECK (json_valid(settings) AND json_type(settings) = 'object'),
    created_at              INTEGER NOT NULL,
    updated_at              INTEGER NOT NULL
) STRICT;

INSERT INTO organisation (id, name, slug, created_at, updated_at) VALUES
    (1, 'Organisation', 'default',
     CAST((julianday('now') - 2440587.5) * 86400000 AS INTEGER),
     CAST((julianday('now') - 2440587.5) * 86400000 AS INTEGER));

-- Projects. id is the number in the DSN path (/api/{project_id}/envelope/). AUTOINCREMENT so an id is
-- never handed out twice: an old DSN of a deleted project must never reach a new one.
CREATE TABLE projects (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    slug             TEXT    NOT NULL CHECK (length(slug) BETWEEN 1 AND 50
                                             AND slug NOT GLOB '*[^a-z0-9-]*'
                                             AND slug NOT GLOB '-*' AND slug NOT GLOB '*-'),
    name             TEXT    NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    platform         TEXT    NOT NULL DEFAULT 'other' CHECK (length(platform) BETWEEN 1 AND 64),
    -- CORS / Origin check (ingest spec section 3). JSON array of strings; default allows any origin.
    allowed_origins  TEXT    NOT NULL DEFAULT '["*"]'
                             CHECK (json_valid(allowed_origins) AND json_type(allowed_origins) = 'array'),
    -- Inbound filter settings (ingest spec 9.1, task 3.6). JSON object owned by the filters.
    inbound_filters  TEXT    NOT NULL DEFAULT '{}'
                             CHECK (json_valid(inbound_filters) AND json_type(inbound_filters) = 'object'),
    -- Extra scrubbing rules added in the UI (ingest spec 9.2); can only add to telltale.yml rules.
    scrubbing_rules  TEXT    NOT NULL DEFAULT '{}'
                             CHECK (json_valid(scrubbing_rules) AND json_type(scrubbing_rules) = 'object'),
    -- NULL = organisation.event_retention_days.
    retention_days   INTEGER CHECK (retention_days BETWEEN 1 AND 3650),
    -- Daily error cap (spike protection, ingest spec 8.3). NULL = telltale.yml default; 0 = no cap.
    daily_cap        INTEGER CHECK (daily_cap >= 0),
    spike_sampling   INTEGER NOT NULL DEFAULT 1 CHECK (spike_sampling IN (0, 1)),
    -- Short-id allocator: the last number handed out (WEB-SHOP-142 → 142). Only ever increases.
    last_short_id    INTEGER NOT NULL DEFAULT 0 CHECK (last_short_id >= 0),
    disabled_at      INTEGER,
    created_at       INTEGER NOT NULL,
    updated_at       INTEGER NOT NULL
) STRICT;

CREATE UNIQUE INDEX projects_slug ON projects (slug);

-- DSN keys. Keys are disabled (rotate = new key + disable the old one), not deleted, so usage rows
-- keep pointing at them; deleting a project removes its keys.
CREATE TABLE project_keys (
    id                        INTEGER PRIMARY KEY,
    project_id                INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    -- The user part of the DSN: 32 lowercase hex.
    public_key                TEXT    NOT NULL CHECK (length(public_key) = 32
                                                      AND public_key NOT GLOB '*[^0-9a-f]*'),
    label                     TEXT    NOT NULL DEFAULT 'Default' CHECK (length(label) BETWEEN 1 AND 100),
    is_enabled                INTEGER NOT NULL DEFAULT 1 CHECK (is_enabled IN (0, 1)),
    -- Per-key event rate limit (N per window); both NULL = none.
    rate_limit_count          INTEGER CHECK (rate_limit_count > 0),
    rate_limit_window_seconds INTEGER CHECK (rate_limit_window_seconds > 0),
    created_at                INTEGER NOT NULL,
    updated_at                INTEGER NOT NULL,
    CHECK ((rate_limit_count IS NULL) = (rate_limit_window_seconds IS NULL))
) STRICT;

-- KeyResolver: public key → project, on every cache miss.
CREATE UNIQUE INDEX project_keys_public_key ON project_keys (public_key);
-- Keys of a project (settings page) and the FK cascade from projects.
CREATE INDEX project_keys_project ON project_keys (project_id);
