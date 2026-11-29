-- 0010_tokens: API and agent tokens (D16, D24; task 5.2).
-- Never edit this file once merged; add a new migration instead (rule 5). Every table is STRICT.
-- Design: docs/specs/2026-11-29-schema-design.md section 9; code: internal/modules/identity/tokens.
--
-- A token is revoked, never deleted: activity_log.actor_id (agents) and issues.claimed_by_id hold
-- tokens.id. created_by_user_id holds users.id (0009) by value with no FOREIGN KEY, the same rule as
-- issues.assignee_user_id: users are never hard-deleted, and the history must survive whatever happens
-- to the row it points at.
--
-- The plaintext secret is shown once at creation and never stored: secret_hash is SHA-256 of the whole
-- token string. A token carries 256 random bits, so a fast hash is enough (no password-style KDF); the
-- lookup by hash is one unique-index probe. prefix is a separate random public id, not part of the
-- secret, shown in the UI to tell tokens apart.
--
-- Times are Unix milliseconds, like activity_log.
CREATE TABLE tokens (
    id                    INTEGER PRIMARY KEY,
    kind                  TEXT    NOT NULL CHECK (kind IN ('api', 'agent')),
    name                  TEXT    NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    -- 'tt_api_' or 'tt_agent_' followed by 8 base62 characters.
    prefix                TEXT    NOT NULL CHECK (prefix GLOB 'tt_' || kind || '_*'
                                                  AND length(prefix) = length(kind) + 12),
    secret_hash           BLOB    NOT NULL CHECK (length(secret_hash) = 32),
    -- JSON array of scope names (projects:read, issues:write, ...); validated by the service.
    scopes                TEXT    NOT NULL DEFAULT '[]'
                                  CHECK (json_valid(scopes) AND json_type(scopes) = 'array'),
    -- Agent tokens only (D16). Default for new agents is 'approval'.
    trust_level           TEXT    CHECK (trust_level IN ('read_only', 'approval', 'full')),
    -- Requests per minute for this token (in-memory limiter).
    rate_limit_per_minute INTEGER NOT NULL CHECK (rate_limit_per_minute BETWEEN 1 AND 100000),
    -- State-changing actions per day, agent tokens only; counted from activity_log_actor.
    daily_action_budget   INTEGER CHECK (daily_action_budget BETWEEN 0 AND 1000000),
    created_by_user_id    INTEGER NOT NULL,
    -- Display-name snapshot of the creator: API-token actions are attributed to this user (D18).
    created_by_name       TEXT    NOT NULL CHECK (length(created_by_name) BETWEEN 1 AND 100),
    created_at            INTEGER NOT NULL,
    expires_at            INTEGER CHECK (expires_at IS NULL OR expires_at > created_at),
    -- Flushed from memory at most once a minute per token.
    last_used_at          INTEGER,
    revoked_at            INTEGER,
    CHECK ((kind = 'agent') = (trust_level IS NOT NULL)),
    CHECK ((kind = 'agent') = (daily_action_budget IS NOT NULL))
) STRICT;

-- Authenticate: one probe by the hash of the presented token.
CREATE UNIQUE INDEX tokens_secret_hash ON tokens (secret_hash);
-- The public id shown in the UI is unique so a token can be named by it (CLI revoke, logs).
CREATE UNIQUE INDEX tokens_prefix ON tokens (prefix);
