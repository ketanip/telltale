-- 0016_agent_workflow: structured notes and their ratings, linked fixes, agent triggers and their delivery
-- log (D16, D18; Phase 11, tasks 11.2-11.4). Claims (11.1) use the issues.claimed_by_* columns of 0004.
-- Never edit this file once merged; add a new migration instead (rule 5). Every table is STRICT.
-- Design: docs/specs/2026-11-29-schema-design.md section 16; code: internal/modules/errortracker/agentwork.
-- Every change to notes, ratings, fixes and triggers writes an activity_log entry in the same transaction
-- (D18). The trigger delivery log is itself a log and writes none (like notification_deliveries).
-- Times are Unix milliseconds.

-- Structured notes on an issue (analysis, root cause, fix plan, progress, handoff), written by agents or
-- people. Distinct from comments: they carry a kind, an optional confidence and links, and people rate
-- them. The author name is a snapshot (tokens and users are renamed, never deleted; no FK, as for
-- issue_comments.author_id).
CREATE TABLE issue_notes (
    id          INTEGER PRIMARY KEY,
    issue_id    INTEGER NOT NULL REFERENCES issues (id) ON DELETE CASCADE,
    kind        TEXT    NOT NULL CHECK (kind IN ('analysis', 'root_cause', 'fix_plan', 'progress', 'handoff')),
    author_type TEXT    NOT NULL CHECK (author_type IN ('user', 'agent')),
    author_id   INTEGER NOT NULL,
    author_name TEXT    NOT NULL CHECK (length(author_name) BETWEEN 1 AND 100),
    body        TEXT    NOT NULL CHECK (length(body) BETWEEN 1 AND 20000),
    -- 0..1, the author's own estimate; NULL = not given.
    confidence  REAL    CHECK (confidence IS NULL OR (confidence >= 0 AND confidence <= 1)),
    -- JSON array of {"url", "title"} objects (code, docs, PRs); at most 20, validated by the service.
    links       TEXT    NOT NULL DEFAULT '[]' CHECK (json_valid(links) AND json_type(links) = 'array'),
    created_at  INTEGER NOT NULL
) STRICT;

-- The notes of an issue in order; FK cascade from issues.
CREATE INDEX issue_notes_issue ON issue_notes (issue_id, created_at);

-- A person's rating of a note: +1 helpful, -1 not helpful. One per person and note; changing it updates
-- the row. Totals are summed on read over the primary key prefix (a handful of rows per note).
CREATE TABLE issue_note_ratings (
    note_id    INTEGER NOT NULL REFERENCES issue_notes (id) ON DELETE CASCADE,
    user_id    INTEGER NOT NULL,
    rating     INTEGER NOT NULL CHECK (rating IN (-1, 1)),
    created_at INTEGER NOT NULL,
    PRIMARY KEY (note_id, user_id)
) STRICT, WITHOUT ROWID;

-- Fixes linked to an issue: a pull/merge request or commit URL. provider and kind are detected from the
-- URL. resolve_on_merge says what happens to the issue when CI reports the fix merged: nothing, resolve
-- now, or resolve in the next release (the regression check of the batch writer reopens it if the error
-- comes back).
CREATE TABLE issue_fixes (
    id               INTEGER PRIMARY KEY,
    issue_id         INTEGER NOT NULL REFERENCES issues (id) ON DELETE CASCADE,
    url              TEXT    NOT NULL CHECK (length(url) BETWEEN 8 AND 2048),
    provider         TEXT    NOT NULL CHECK (provider IN ('github', 'gitlab', 'other')),
    kind             TEXT    NOT NULL CHECK (kind IN ('pull_request', 'commit', 'other')),
    title            TEXT    CHECK (title IS NULL OR length(title) BETWEEN 1 AND 300),
    status           TEXT    NOT NULL CHECK (status IN ('open', 'merged', 'closed')),
    resolve_on_merge TEXT    NOT NULL DEFAULT 'none' CHECK (resolve_on_merge IN ('none', 'now', 'next_release')),
    linked_by_type   TEXT    NOT NULL CHECK (linked_by_type IN ('user', 'agent')),
    linked_by_id     INTEGER NOT NULL,
    linked_by_name   TEXT    NOT NULL CHECK (length(linked_by_name) BETWEEN 1 AND 100),
    created_at       INTEGER NOT NULL,
    updated_at       INTEGER NOT NULL,
    merged_at        INTEGER,
    CHECK ((status = 'merged') = (merged_at IS NOT NULL))
) STRICT;

-- One link per URL and issue; serves the fixes of an issue, lookup by URL (merged webhook) and the FK
-- cascade from issues.
CREATE UNIQUE INDEX issue_fixes_issue_url ON issue_fixes (issue_id, url);

-- Agent triggers: per-project rules that POST a signed webhook (HMAC-SHA-256, the notifications webhook
-- headers) to an agent endpoint when an issue is created or regresses, optionally only when it matches a
-- search query. secret is the signing secret sealed with AES-256-GCM (AAD "agent_trigger:<id>"); it is
-- write-only (rule 10). max_per_hour caps deliveries per trigger.
CREATE TABLE agent_triggers (
    id           INTEGER PRIMARY KEY,
    project_id   INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    name         TEXT    NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    on_created   INTEGER NOT NULL CHECK (on_created IN (0, 1)),
    on_regressed INTEGER NOT NULL CHECK (on_regressed IN (0, 1)),
    -- Issue search query the issue must match ('' = every issue).
    query        TEXT    NOT NULL DEFAULT '' CHECK (length(query) <= 2000),
    url          TEXT    NOT NULL CHECK (length(url) BETWEEN 8 AND 2048),
    secret       BLOB    NOT NULL,
    max_per_hour INTEGER NOT NULL DEFAULT 30 CHECK (max_per_hour BETWEEN 1 AND 3600),
    is_enabled   INTEGER NOT NULL DEFAULT 1 CHECK (is_enabled IN (0, 1)),
    created_at   INTEGER NOT NULL,
    updated_at   INTEGER NOT NULL,
    CHECK (on_created = 1 OR on_regressed = 1)
) STRICT;

-- Triggers of a project (dispatcher, list); FK cascade from projects.
CREATE INDEX agent_triggers_project ON agent_triggers (project_id);

-- Delivery log of agent triggers. issue_id has no FK: the log outlives the issue (NULL for test sends).
-- Rate-limited sends are logged as skipped with last_error 'rate_limited'.
CREATE TABLE agent_trigger_deliveries (
    id              INTEGER PRIMARY KEY,
    trigger_id      INTEGER NOT NULL REFERENCES agent_triggers (id) ON DELETE CASCADE,
    issue_id        INTEGER,
    event           TEXT    NOT NULL CHECK (event IN ('issue_created', 'issue_regressed', 'test')),
    payload         TEXT    NOT NULL CHECK (json_valid(payload)),
    status          TEXT    NOT NULL CHECK (status IN ('pending', 'delivered', 'failed', 'skipped')),
    attempts        INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at INTEGER,
    response_code   INTEGER,
    last_error      TEXT    CHECK (last_error IS NULL OR length(last_error) <= 500),
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL,
    delivered_at    INTEGER,
    CHECK ((status = 'pending') = (next_attempt_at IS NOT NULL)),
    CHECK ((status = 'delivered') = (delivered_at IS NOT NULL))
) STRICT;

-- Delivery log of a trigger, newest first; the per-trigger hourly rate count; FK cascade.
CREATE INDEX agent_trigger_deliveries_trigger ON agent_trigger_deliveries (trigger_id, created_at);
-- Worker: due deliveries.
CREATE INDEX agent_trigger_deliveries_due ON agent_trigger_deliveries (next_attempt_at) WHERE status = 'pending';
-- Prune by age.
CREATE INDEX agent_trigger_deliveries_created ON agent_trigger_deliveries (created_at);
