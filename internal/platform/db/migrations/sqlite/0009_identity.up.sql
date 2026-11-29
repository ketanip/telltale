-- 0009_identity: users, server-side sessions, TOTP, recovery codes, sign-in throttling and branding images
-- (D24, D25, Phase 5 tasks 5.1, 5.8, 5.9). Never edit this file once merged; add a new migration instead
-- (rule 5). Every table is STRICT. Design: docs/specs/2026-11-29-schema-design.md section 9.
--
-- Same conventions as 0002: times are INTEGER Unix milliseconds UTC, booleans INTEGER 0/1 with a CHECK.
-- Organisation settings need no new columns: organisation already has require_2fa, slug_aliases, timezone,
-- retention, alert throttle and a settings JSON object that holds the branding text and colours.

-- People who sign in. Never hard-deleted: issues.assignee_user_id and activity_log.actor_id hold these ids
-- without a FOREIGN KEY, so a user is deactivated (disabled_at) instead. AUTOINCREMENT so an id is never
-- reused for a different person.
CREATE TABLE users (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    -- Stored lower case; letters, digits, dot, underscore, dash; starts with a letter or digit.
    username             TEXT    NOT NULL CHECK (length(username) BETWEEN 1 AND 64
                                                 AND username NOT GLOB '*[^a-z0-9._-]*'
                                                 AND username GLOB '[a-z0-9]*'),
    display_name         TEXT    NOT NULL CHECK (length(display_name) BETWEEN 1 AND 100),
    -- Optional (D24: no SMTP needed); stored lower case.
    email                TEXT    CHECK (email IS NULL OR (length(email) BETWEEN 3 AND 254 AND email GLOB '*?@?*')),
    role                 TEXT    NOT NULL CHECK (role IN ('admin', 'member')),
    -- Argon2id PHC string: $argon2id$v=19$m=...,t=...,p=...$salt$hash
    password_hash        TEXT    NOT NULL CHECK (password_hash GLOB '$argon2id$*'),
    -- Set for the first admin, new members and every reset: the next sign-in must choose a new password.
    must_change_password INTEGER NOT NULL DEFAULT 0 CHECK (must_change_password IN (0, 1)),
    password_changed_at  INTEGER NOT NULL,
    disabled_at          INTEGER,
    last_sign_in_at      INTEGER,
    created_at           INTEGER NOT NULL,
    updated_at           INTEGER NOT NULL
) STRICT;

-- Sign-in by username; uniqueness.
CREATE UNIQUE INDEX users_username ON users (username);
-- Optional e-mail is unique when present.
CREATE UNIQUE INDEX users_email ON users (email) WHERE email IS NOT NULL;

-- Server-side sessions (D24). The cookie holds a random 32-byte token; only its SHA-256 is stored, so a
-- database copy cannot be replayed as a cookie. last_seen_at is written at most once a minute.
CREATE TABLE sessions (
    id_hash      BLOB    PRIMARY KEY CHECK (length(id_hash) = 32),
    user_id      INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    created_at   INTEGER NOT NULL,
    last_seen_at INTEGER NOT NULL,
    -- Absolute end (created_at + auth.session_lifetime); idle end is last_seen_at + auth.idle_timeout.
    expires_at   INTEGER NOT NULL,
    -- Last re-authentication ("sudo", valid 10 minutes); NULL = never.
    reauth_at    INTEGER,
    ip           TEXT    CHECK (ip IS NULL OR length(ip) <= 45),
    user_agent   TEXT    CHECK (user_agent IS NULL OR length(user_agent) <= 512),
    CHECK (expires_at > created_at)
) STRICT, WITHOUT ROWID;

-- A user's sessions (list, revoke all on password change, deactivation, reset).
CREATE INDEX sessions_user ON sessions (user_id);
-- Cleanup of expired sessions.
CREATE INDEX sessions_expires ON sessions (expires_at);

-- The second sign-in step: issued after a correct password when the user has TOTP, single use, 5 minutes,
-- a few attempts. Only the token's SHA-256 is stored.
CREATE TABLE sign_in_challenges (
    id_hash    BLOB    PRIMARY KEY CHECK (length(id_hash) = 32),
    user_id    INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    attempts   INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL,
    CHECK (expires_at > created_at)
) STRICT, WITHOUT ROWID;

-- FK cascade from users and "drop a user's open challenges".
CREATE INDEX sign_in_challenges_user ON sign_in_challenges (user_id);
-- Cleanup.
CREATE INDEX sign_in_challenges_expires ON sign_in_challenges (expires_at);

-- TOTP (RFC 6238, D24). One row per user; confirmed_at NULL while setup waits for the first code.
-- The secret is AES-256-GCM encrypted with the key in auth.secret_key_file (nonce || ciphertext || tag).
-- last_used_step is the highest 30-second step accepted; a code at or below it is a replay and is refused.
CREATE TABLE user_totp (
    user_id          INTEGER PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    secret_encrypted BLOB    NOT NULL CHECK (length(secret_encrypted) BETWEEN 28 AND 128),
    created_at       INTEGER NOT NULL,
    confirmed_at     INTEGER,
    last_used_step   INTEGER NOT NULL DEFAULT 0 CHECK (last_used_step >= 0)
) STRICT, WITHOUT ROWID;

-- Recovery codes: 10 per user, shown once. Stored as HMAC-SHA-256 keyed with the secret key, so a database
-- copy alone cannot be brute-forced offline.
CREATE TABLE recovery_codes (
    user_id    INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    code_hash  BLOB    NOT NULL CHECK (length(code_hash) = 32),
    created_at INTEGER NOT NULL,
    used_at    INTEGER,
    PRIMARY KEY (user_id, code_hash)
) STRICT, WITHOUT ROWID;

-- Sign-in throttling and temporary lockout (D24), per lower-cased username and per client IP. A row holds
-- the failures in the current window; rows older than the window are reset or pruned.
CREATE TABLE sign_in_throttle (
    scope        TEXT    NOT NULL CHECK (scope IN ('user', 'ip')),
    subject      TEXT    NOT NULL CHECK (length(subject) BETWEEN 1 AND 64),
    failures     INTEGER NOT NULL CHECK (failures >= 0),
    window_start INTEGER NOT NULL,
    locked_until INTEGER,
    updated_at   INTEGER NOT NULL,
    PRIMARY KEY (scope, subject)
) STRICT, WITHOUT ROWID;

-- Pruning old rows.
CREATE INDEX sign_in_throttle_updated ON sign_in_throttle (updated_at);

-- Branding images (D25), stored in SQLite so they are backed up with the database. One row per kind.
-- A rowid table: BLOB rows do not belong in WITHOUT ROWID. ETag from sha256.
CREATE TABLE branding_assets (
    id           INTEGER PRIMARY KEY,
    kind         TEXT    NOT NULL CHECK (kind IN ('logo_light', 'logo_dark', 'favicon')),
    content_type TEXT    NOT NULL CHECK (content_type IN ('image/png', 'image/svg+xml', 'image/x-icon')),
    sha256       BLOB    NOT NULL CHECK (length(sha256) = 32),
    bytes        BLOB    NOT NULL CHECK (length(bytes) BETWEEN 1 AND 524288),
    updated_at   INTEGER NOT NULL
) STRICT;

CREATE UNIQUE INDEX branding_assets_kind ON branding_assets (kind);
