-- 0007_activity_log: the append-only activity log (D18).
-- Never edit this file once merged; add a new migration instead (rule 5). Every table is STRICT.
-- Design and the queries each index serves: docs/specs/2026-11-29-schema-design.md.
--
-- One row per state change, written in the same transaction as the change. The app never updates or
-- deletes a row; only the activity retention job (organisation.activity_retention_days, default keep
-- forever) deletes by created_at. For that reason no column has a FOREIGN KEY: deleting a project,
-- issue or token must not edit or remove its history. Names are snapshots taken at write time.
--
-- Every list is ordered newest first by (created_at, id); each index ends in created_at and carries the
-- rowid, so "ORDER BY created_at DESC, id DESC" with a keyset cursor needs no sort step.
CREATE TABLE activity_log (
    id          INTEGER PRIMARY KEY,
    created_at  INTEGER NOT NULL,
    actor_type  TEXT    NOT NULL CHECK (actor_type IN ('user', 'agent', 'system')),
    -- users.id for user, tokens.id for agent; NULL for system.
    actor_id    INTEGER,
    -- Display name at the time ("ketan", "claude-fixer", "retention").
    actor_name  TEXT    NOT NULL CHECK (length(actor_name) BETWEEN 1 AND 100),
    via         TEXT    CHECK (via IN ('ui', 'api', 'cli', 'mcp')),
    -- Agent token trust level at the time (D16).
    trust_level TEXT    CHECK (trust_level IN ('read_only', 'approval', 'full')),
    -- Dotted, lower case: issue.resolve, issue.assign, key.disable, token.create, org.update, ...
    action      TEXT    NOT NULL CHECK (length(action) BETWEEN 3 AND 64
                                        AND action NOT GLOB '*[^a-z0-9_.]*'),
    -- What it was done to. Issue-scoped actions (comments, notes, claims) always use target issue.
    target_type TEXT    NOT NULL CHECK (length(target_type) BETWEEN 1 AND 32),
    target_id   INTEGER,
    -- Copied in for the project filter; NULL for org-wide actions.
    project_id  INTEGER,
    -- Before/after values, proposal links, reasons. JSON object.
    details     TEXT    NOT NULL DEFAULT '{}'
                        CHECK (json_valid(details) AND json_type(details) = 'object'),
    CHECK ((actor_type = 'system') = (actor_id IS NULL)),
    CHECK ((actor_type = 'system') = (via IS NULL)),
    CHECK ((actor_type = 'agent') = (trust_level IS NOT NULL))
) STRICT;

-- Org-wide log, unfiltered or by date; retention by age.
CREATE INDEX activity_log_created ON activity_log (created_at);
-- Filter people / agents / system.
CREATE INDEX activity_log_actor_type ON activity_log (actor_type, created_at);
-- One actor (per-agent activity view, agent daily budgets).
CREATE INDEX activity_log_actor ON activity_log (actor_type, actor_id, created_at);
-- Filter by action.
CREATE INDEX activity_log_action ON activity_log (action, created_at);
-- Filter by project.
CREATE INDEX activity_log_project ON activity_log (project_id, created_at) WHERE project_id IS NOT NULL;
-- An issue's timeline (and any other target's history).
CREATE INDEX activity_log_target ON activity_log (target_type, target_id, created_at);
