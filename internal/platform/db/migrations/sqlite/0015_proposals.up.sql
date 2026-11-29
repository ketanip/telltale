-- 0015_proposals: approval-mode agent changes waiting for a person (D16, D18; task 5.6).
-- Never edit this file once merged; add a new migration instead (rule 5). Every table is STRICT.
-- Design: docs/specs/2026-11-29-schema-design.md section 9; code: internal/modules/identity/proposals.
--
-- An agent token with trust level 'approval' that asks for a state change (resolve, ignore, assign, ...)
-- does not change anything: the management API stores the request here and answers 202 with the
-- proposal id. A signed-in person approves it (the API replays the stored operation as the agent, with
-- details.approved_by on the resulting activity entry) or rejects it. Pending proposals expire after
-- 7 days. Creating, approving, rejecting and expiring each write their own activity_log entry.
--
-- token_id holds tokens.id and decided_by_user_id holds users.id by value, with no FOREIGN KEY: tokens
-- and users are never hard-deleted and the history must survive whatever happens to them (same rule as
-- activity_log). agent_name snapshots the token's name for display.
--
-- Times are Unix milliseconds, like activity_log.
CREATE TABLE proposals (
    id                 INTEGER PRIMARY KEY,
    token_id           INTEGER NOT NULL,
    agent_name         TEXT    NOT NULL CHECK (length(agent_name) BETWEEN 1 AND 100),
    -- How the agent asked: api, cli or mcp. The replay records the same via.
    via                TEXT    NOT NULL CHECK (via IN ('api', 'cli', 'mcp')),
    -- Dotted activity action of the change, e.g. issue.resolve.
    action             TEXT    NOT NULL CHECK (length(action) BETWEEN 1 AND 100),
    -- What the change is about (issue 42); NULL target_id when the operation has no single target (bulk).
    target_type        TEXT    NOT NULL CHECK (length(target_type) BETWEEN 1 AND 50),
    target_id          INTEGER,
    -- Copied for the project filter, like activity_log.project_id; NULL = org-wide or unknown.
    project_id         INTEGER,
    -- The management API operation to replay: operationId, method, path template parameters, body.
    operation_id       TEXT    NOT NULL CHECK (length(operation_id) BETWEEN 1 AND 100),
    method             TEXT    NOT NULL CHECK (method IN ('POST', 'PUT', 'PATCH', 'DELETE')),
    path_params        TEXT    NOT NULL DEFAULT '{}'
                               CHECK (json_valid(path_params) AND json_type(path_params) = 'object'),
    -- The request body as sent (JSON), NULL when the request had none.
    payload            TEXT    CHECK (payload IS NULL OR json_valid(payload)),
    status             TEXT    NOT NULL DEFAULT 'pending'
                               CHECK (status IN ('pending', 'approved', 'rejected', 'expired', 'failed')),
    decided_by_user_id INTEGER,
    decided_by_name    TEXT    CHECK (length(decided_by_name) BETWEEN 1 AND 100),
    decision_note      TEXT    CHECK (length(decision_note) <= 2000),
    created_at         INTEGER NOT NULL,
    expires_at         INTEGER NOT NULL CHECK (expires_at > created_at),
    decided_at         INTEGER,
    -- Outcome of the replay or the reason it failed: {"status":200} or {"status":403,"code":"read_only",
    -- "detail":"..."}. JSON object, NULL until decided.
    result             TEXT    CHECK (result IS NULL OR (json_valid(result) AND json_type(result) = 'object')),
    -- A person decides approve and reject; expiry is the system (no person).
    CHECK ((status IN ('approved', 'rejected', 'failed')) = (decided_by_user_id IS NOT NULL AND decided_by_name IS NOT NULL)),
    CHECK ((status = 'pending') = (decided_at IS NULL))
) STRICT;

-- The approvals inbox (status = 'pending' newest first) and the expiry sweep (oldest pending first); the
-- rowid ends the key, so ORDER BY created_at DESC, id DESC with a keyset cursor never sorts.
CREATE INDEX proposals_status ON proposals (status, created_at);
-- An agent's own proposals (list-proposals with an agent token).
CREATE INDEX proposals_token ON proposals (token_id, created_at);
