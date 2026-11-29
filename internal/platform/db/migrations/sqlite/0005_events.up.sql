-- 0005_events: stored events (the biggest table by far).
-- Never edit this file once merged; add a new migration instead (rule 5). Every table is STRICT.
-- Design and the queries each index serves: docs/specs/2026-11-29-schema-design.md.
--
-- Every secondary index here is paid on every event insert, so there are three. Retention walks the
-- project's issues and deletes by (issue_id, occurred_at); there is deliberately no (project_id,
-- received_at) index.
--
-- payload is the scrubbed, normalised event JSON compressed with zstd (payload_format 1). It is the
-- last column on purpose: SQLite reads a row's columns in order, so queries that need only the
-- columns before it never touch the payload's overflow pages.
CREATE TABLE events (
    id             INTEGER PRIMARY KEY,
    project_id     INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    issue_id       INTEGER NOT NULL REFERENCES issues (id) ON DELETE CASCADE,
    -- The SDK's event id: 16 bytes (the 32 hex digits, decoded).
    event_id       BLOB    NOT NULL CHECK (length(event_id) = 16),
    received_at    INTEGER NOT NULL,
    -- Event timestamp after drift correction (ingest spec 7.4): within 30 days before / 60 s after
    -- received_at.
    occurred_at    INTEGER NOT NULL,
    level          TEXT    NOT NULL CHECK (level IN ('fatal', 'error', 'warning', 'info', 'debug')),
    platform       TEXT    NOT NULL,
    release_id     INTEGER REFERENCES releases (id),
    environment_id INTEGER REFERENCES environments (id),
    -- 64-bit hash of the user key (id:…, email:…, username:… or ip:…); NULL when the event has no user.
    user_hash      INTEGER,
    handled        INTEGER NOT NULL CHECK (handled IN (0, 1)),
    title          TEXT    NOT NULL CHECK (length(title) <= 512),
    culprit        TEXT    NOT NULL DEFAULT '' CHECK (length(culprit) <= 512),
    -- 1 = zstd-compressed JSON, no dictionary. New formats (e.g. a trained dictionary) get new numbers.
    payload_format INTEGER NOT NULL DEFAULT 1 CHECK (payload_format IN (1)),
    -- Uncompressed payload size in bytes, for storage stats.
    payload_size   INTEGER NOT NULL CHECK (payload_size >= 0),
    payload        BLOB    NOT NULL
) STRICT;

-- Dedupe on insert (INSERT ... ON CONFLICT (project_id, event_id) DO NOTHING), event by id
-- (/events/{event_id}/) and the FK cascade from projects.
CREATE UNIQUE INDEX events_project_event_id ON events (project_id, event_id);
-- Events of an issue, newest first; latest event; retention by age; FK cascade from issues.
CREATE INDEX events_issue_occurred ON events (issue_id, occurred_at);
-- Erasure and export by end-user id (D26). Partial: events without a user cost nothing.
CREATE INDEX events_user_hash ON events (user_hash) WHERE user_hash IS NOT NULL;
