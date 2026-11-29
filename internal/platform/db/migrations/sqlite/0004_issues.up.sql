-- 0004_issues: issues, their fingerprints and the per-issue aggregates the batch writer maintains.
-- Never edit this file once merged; add a new migration instead (rule 5). Every table is STRICT.
-- Design and the queries each index serves: docs/specs/2026-11-29-schema-design.md.

-- One row per issue (a group of events with the same fingerprint).
--
-- status is unresolved | resolved | ignored. "Regressed" is an unresolved issue with regressed_at set,
-- so "is:unresolved" (the default list) is one equality on status and one index range, as in Sentry,
-- where regressed is a substatus of unresolved.
--
-- Counters (times_seen, user_count, first_seen, last_seen) are never lowered by event retention: issues
-- keep their counts after their events age out. Only merge and erasure (D26) change them otherwise.
--
-- assignee_user_id and claimed_by_id point at users / tokens (Phase 5). They carry no FOREIGN KEY
-- because SQLite cannot reference a table that does not exist yet, nor add a constraint later without
-- rebuilding this table; users and tokens are therefore never hard-deleted (disabled / revoked).
CREATE TABLE issues (
    id                      INTEGER PRIMARY KEY,
    project_id              INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    -- Per-project number from projects.last_short_id; shown as upper(project slug) || '-' || short_id.
    short_id                INTEGER NOT NULL CHECK (short_id > 0),
    -- error: grouped from an exception; default: a message event.
    type                    TEXT    NOT NULL CHECK (type IN ('error', 'default')),
    title                   TEXT    NOT NULL CHECK (length(title) <= 512),
    culprit                 TEXT    NOT NULL DEFAULT '' CHECK (length(culprit) <= 512),
    level                   TEXT    NOT NULL CHECK (level IN ('fatal', 'error', 'warning', 'info', 'debug')),
    platform                TEXT    NOT NULL,
    -- Exception type/value, top frame filename/function: for the list row and Copy-as-Markdown.
    metadata                TEXT    NOT NULL DEFAULT '{}'
                                    CHECK (json_valid(metadata) AND json_type(metadata) = 'object'),
    status                  TEXT    NOT NULL DEFAULT 'unresolved'
                                    CHECK (status IN ('unresolved', 'resolved', 'ignored')),
    regressed_at            INTEGER,
    first_seen              INTEGER NOT NULL,
    last_seen               INTEGER NOT NULL,
    times_seen              INTEGER NOT NULL DEFAULT 0 CHECK (times_seen >= 0),
    user_count              INTEGER NOT NULL DEFAULT 0 CHECK (user_count >= 0),
    first_release_id        INTEGER REFERENCES releases (id),
    -- Resolution: now | in_release (resolved_in_release_id set) | in_next_release (release set
    -- when the next release of the project appears).
    resolution              TEXT    CHECK (resolution IN ('now', 'in_release', 'in_next_release')),
    resolved_in_release_id  INTEGER REFERENCES releases (id),
    resolved_at             INTEGER,
    -- Snooze ("ignore until"): any condition met → back to unresolved. Absolute targets, so the writer
    -- compares them with the new counters without extra reads.
    ignore_until            INTEGER,
    ignore_until_times_seen INTEGER CHECK (ignore_until_times_seen > 0),
    ignore_until_user_count INTEGER CHECK (ignore_until_user_count > 0),
    assignee_user_id        INTEGER,
    -- Claim with a lease (D16, Phase 11): who holds it and until when.
    claimed_by_type         TEXT    CHECK (claimed_by_type IN ('user', 'agent')),
    claimed_by_id           INTEGER,
    claim_expires_at        INTEGER,
    updated_at              INTEGER NOT NULL,
    CHECK (first_seen <= last_seen),
    CHECK ((status = 'resolved') = (resolution IS NOT NULL AND resolved_at IS NOT NULL)),
    CHECK (resolution IS NOT 'in_release' OR resolved_in_release_id IS NOT NULL),
    CHECK (resolved_in_release_id IS NULL OR resolution IN ('in_release', 'in_next_release')),
    CHECK (status = 'ignored' OR (ignore_until IS NULL AND ignore_until_times_seen IS NULL
                                  AND ignore_until_user_count IS NULL)),
    CHECK (regressed_at IS NULL OR status = 'unresolved'),
    CHECK ((claimed_by_type IS NULL) = (claimed_by_id IS NULL)
           AND (claimed_by_id IS NULL) = (claim_expires_at IS NULL))
) STRICT;

-- WEB-SHOP-142 → issue; also the FK cascade from projects and the retention job's issue walk.
CREATE UNIQUE INDEX issues_project_short_id ON issues (project_id, short_id);
-- Issue list of a project by status, sorted by last seen (default), first seen (new) or events
-- (frequency). The rowid is the implicit last column, so (sort, id) keyset cursors need no sort step.
CREATE INDEX issues_project_status_last_seen  ON issues (project_id, status, last_seen);
CREATE INDEX issues_project_status_first_seen ON issues (project_id, status, first_seen);
CREATE INDEX issues_project_status_times_seen ON issues (project_id, status, times_seen);
-- "All projects" list.
CREATE INDEX issues_status_last_seen ON issues (status, last_seen);
-- "Assigned to me".
CREATE INDEX issues_assignee ON issues (assignee_user_id, status, last_seen)
    WHERE assignee_user_id IS NOT NULL;
-- Snooze expiry job (time-based snoozes).
CREATE INDEX issues_ignore_until ON issues (ignore_until) WHERE ignore_until IS NOT NULL;
-- Lease expiry job.
CREATE INDEX issues_claim_expires ON issues (claim_expires_at) WHERE claim_expires_at IS NOT NULL;
-- "Resolve in next release": issues waiting for the project's next release.
CREATE INDEX issues_in_next_release ON issues (project_id)
    WHERE resolution = 'in_next_release' AND resolved_in_release_id IS NULL;

-- Grouping hash → issue. Many hashes can point at one issue (merge). hash is 16 bytes chosen by the
-- grouper (Phase 4).
CREATE TABLE issue_fingerprints (
    project_id INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    hash       BLOB    NOT NULL CHECK (length(hash) = 16),
    issue_id   INTEGER NOT NULL REFERENCES issues (id) ON DELETE CASCADE,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (project_id, hash)
) STRICT, WITHOUT ROWID;

-- Merge (move every hash of the source issue) and the FK cascade from issues.
CREATE INDEX issue_fingerprints_issue ON issue_fingerprints (issue_id);

-- Short ids of issues merged into another one, so old links (WEB-SHOP-142) still resolve.
CREATE TABLE issue_redirects (
    project_id INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    short_id   INTEGER NOT NULL CHECK (short_id > 0),
    issue_id   INTEGER NOT NULL REFERENCES issues (id) ON DELETE CASCADE,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (project_id, short_id)
) STRICT, WITHOUT ROWID;

CREATE INDEX issue_redirects_issue ON issue_redirects (issue_id);

-- Distinct affected users per issue (D15). user_hash is the 64-bit hash of the event's user key
-- (spec section 5.3); the person behind it is not stored here. Kept when events age out, removed by
-- erasure (D26), which also lowers issues.user_count.
CREATE TABLE issue_users (
    issue_id   INTEGER NOT NULL REFERENCES issues (id) ON DELETE CASCADE,
    user_hash  INTEGER NOT NULL,
    first_seen INTEGER NOT NULL,
    PRIMARY KEY (issue_id, user_hash)
) STRICT, WITHOUT ROWID;

-- Erasure and export by end-user id across all issues.
CREATE INDEX issue_users_user_hash ON issue_users (user_hash);

-- Tag facets (D15): one row per (issue, key) with totals ...
CREATE TABLE issue_tag_keys (
    issue_id    INTEGER NOT NULL REFERENCES issues (id) ON DELETE CASCADE,
    key         TEXT    NOT NULL CHECK (length(key) BETWEEN 1 AND 200),
    times_seen  INTEGER NOT NULL CHECK (times_seen > 0),
    -- Distinct values stored for this key; the writer folds values past the cap into '(other)'.
    values_seen INTEGER NOT NULL CHECK (values_seen > 0),
    PRIMARY KEY (issue_id, key)
) STRICT, WITHOUT ROWID;

-- ... and one row per (issue, key, value). project_id is copied in for tag search across a project.
-- The derived "user" tag is never stored here (personal data; affected users live in issue_users).
CREATE TABLE issue_tag_values (
    issue_id   INTEGER NOT NULL REFERENCES issues (id) ON DELETE CASCADE,
    key        TEXT    NOT NULL CHECK (length(key) BETWEEN 1 AND 200),
    value      TEXT    NOT NULL CHECK (length(value) <= 200),
    project_id INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    times_seen INTEGER NOT NULL CHECK (times_seen > 0),
    first_seen INTEGER NOT NULL,
    last_seen  INTEGER NOT NULL,
    PRIMARY KEY (issue_id, key, value)
) STRICT, WITHOUT ROWID;

-- Search "browser.name:Chrome", "release:1.4.2", "environment:production" within a project. Covering:
-- a WITHOUT ROWID index carries the primary key, so issue_id comes from the index itself.
CREATE INDEX issue_tag_values_search ON issue_tag_values (project_id, key, value);

-- Events per issue per hour: list sparklines, issue graphs and frequency alerts (Phase 8). Kept after
-- events age out; pruned by bucket_start.
CREATE TABLE issue_hourly_counts (
    issue_id     INTEGER NOT NULL REFERENCES issues (id) ON DELETE CASCADE,
    bucket_start INTEGER NOT NULL CHECK (bucket_start % 3600000 = 0),
    times_seen   INTEGER NOT NULL CHECK (times_seen > 0),
    PRIMARY KEY (issue_id, bucket_start)
) STRICT, WITHOUT ROWID;

CREATE INDEX issue_hourly_counts_bucket ON issue_hourly_counts (bucket_start);
