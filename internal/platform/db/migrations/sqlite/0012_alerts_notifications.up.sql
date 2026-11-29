-- 0012_alerts_notifications: notification channels, the delivery log, personal notification preferences,
-- alert rules, alert state (throttling, escalation) and per-issue alert mutes (Phase 8; D13, D15, D25).
-- Never edit this file once merged; add a new migration instead (rule 5). Every table is STRICT.
-- Every user-caused change to these tables writes an activity_log entry in the same transaction (D18). The
-- delivery log is itself a log and does not.

-- Channels: org-wide delivery targets (one org, D3). kind names the adapter in the notifications channel
-- registry (email, slack, webhook, telegram; new adapters need no migration). config holds the non-secret
-- fields of the adapter's schema as a JSON object; secrets holds the secret fields as a JSON object sealed with
-- AES-256-GCM (nonce || ciphertext || tag, bound to the channel id), NULL when the channel has none. Secrets
-- are write-only: the API answers "set": true, never the value (rule 10).
CREATE TABLE notification_channels (
    id          INTEGER PRIMARY KEY,
    kind        TEXT    NOT NULL CHECK (length(kind) BETWEEN 1 AND 32 AND kind NOT GLOB '*[^a-z0-9_]*'),
    name        TEXT    NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    config      TEXT    NOT NULL DEFAULT '{}' CHECK (json_valid(config) AND json_type(config) = 'object'),
    secrets     BLOB    CHECK (secrets IS NULL OR length(secrets) BETWEEN 28 AND 65536),
    is_enabled  INTEGER NOT NULL DEFAULT 1 CHECK (is_enabled IN (0, 1)),
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL
) STRICT;

-- Names are unique (case as typed) so rules and the UI can refer to a channel by name.
CREATE UNIQUE INDEX notification_channels_name ON notification_channels (name);

-- Delivery log: one row per message per target, written when the message is queued and updated by the
-- in-process delivery worker. A target is a channel (channel_id) or a person's e-mail (user_id: users.id, no
-- FOREIGN KEY as for every user reference; users are never hard-deleted). message is the rendered-neutral
-- message (JSON object) so a retry after a restart sends the same thing. rule_id / subject point back at what
-- caused it, for the UI; they carry no FOREIGN KEY so the log outlives rules and issues.
CREATE TABLE notification_deliveries (
    id              INTEGER PRIMARY KEY,
    channel_id      INTEGER REFERENCES notification_channels (id) ON DELETE CASCADE,
    user_id         INTEGER,
    kind            TEXT    NOT NULL CHECK (length(kind) BETWEEN 1 AND 32),
    source          TEXT    NOT NULL CHECK (source IN ('alert', 'escalation', 'test', 'digest')),
    rule_id         INTEGER,
    subject_type    TEXT    CHECK (subject_type IN ('issue', 'monitor')),
    subject_id      INTEGER,
    message         TEXT    NOT NULL CHECK (json_valid(message) AND json_type(message) = 'object'),
    status          TEXT    NOT NULL DEFAULT 'pending'
                            CHECK (status IN ('pending', 'delivered', 'failed', 'skipped')),
    attempts        INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at INTEGER,
    response_code   INTEGER,
    last_error      TEXT    CHECK (last_error IS NULL OR length(last_error) <= 1000),
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL,
    delivered_at    INTEGER,
    CHECK ((channel_id IS NULL) <> (user_id IS NULL)),
    CHECK ((subject_type IS NULL) = (subject_id IS NULL)),
    CHECK ((status = 'pending') = (next_attempt_at IS NOT NULL)),
    CHECK ((status = 'delivered') = (delivered_at IS NOT NULL))
) STRICT;

-- The worker's queue: due pending rows in order. Partial, so it holds only what is still to send.
CREATE INDEX notification_deliveries_due ON notification_deliveries (next_attempt_at) WHERE status = 'pending';
-- Deliveries of a channel, newest first (channel page) and the FK cascade from notification_channels.
CREATE INDEX notification_deliveries_channel ON notification_deliveries (channel_id, created_at)
    WHERE channel_id IS NOT NULL;
-- Org-wide delivery log, newest first, and pruning by age.
CREATE INDEX notification_deliveries_created ON notification_deliveries (created_at);
-- Deliveries of one alert rule (rule page).
CREATE INDEX notification_deliveries_rule ON notification_deliveries (rule_id, created_at) WHERE rule_id IS NOT NULL;

-- Personal notification preferences (D15). No row = the defaults (both on). user_id is users.id (no FOREIGN
-- KEY). last_digest_at is the scheduled time of the last weekly digest sent, so a restart never sends twice.
CREATE TABLE notification_preferences (
    user_id        INTEGER PRIMARY KEY,
    email_alerts   INTEGER NOT NULL DEFAULT 1 CHECK (email_alerts IN (0, 1)),
    weekly_digest  INTEGER NOT NULL DEFAULT 1 CHECK (weekly_digest IN (0, 1)),
    last_digest_at INTEGER,
    updated_at     INTEGER NOT NULL
) STRICT;

-- Alert rules, per project. trigger names what fires the rule: issue_created, issue_regressed,
-- issue_unsnoozed, frequency (threshold events within window_seconds), user_count (threshold affected users),
-- and monitor triggers plugged in by Phase 9 (monitor_missed, monitor_failed, monitor_recovered); new triggers
-- need no migration. trigger_config (threshold, window_seconds) and filters (environments, levels, tags,
-- releases) are JSON read whole with the rule; nothing filters inside them. throttle_seconds NULL =
-- organisation.alert_throttle_seconds. Escalation: when escalate_after_seconds is set, a fired alert whose
-- subject is still unresolved that long after is sent once more to the rule's escalation channels.
CREATE TABLE alert_rules (
    id                     INTEGER PRIMARY KEY,
    project_id             INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    name                   TEXT    NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    trigger                TEXT    NOT NULL CHECK (length(trigger) BETWEEN 1 AND 64
                                                   AND trigger NOT GLOB '*[^a-z0-9_]*'),
    trigger_config         TEXT    NOT NULL DEFAULT '{}'
                                   CHECK (json_valid(trigger_config) AND json_type(trigger_config) = 'object'),
    filters                TEXT    NOT NULL DEFAULT '{}'
                                   CHECK (json_valid(filters) AND json_type(filters) = 'object'),
    notify_assignee        INTEGER NOT NULL DEFAULT 0 CHECK (notify_assignee IN (0, 1)),
    notify_watchers        INTEGER NOT NULL DEFAULT 0 CHECK (notify_watchers IN (0, 1)),
    notify_owners          INTEGER NOT NULL DEFAULT 0 CHECK (notify_owners IN (0, 1)),
    throttle_seconds       INTEGER CHECK (throttle_seconds BETWEEN 0 AND 2592000),
    escalate_after_seconds INTEGER CHECK (escalate_after_seconds BETWEEN 60 AND 2592000),
    is_enabled             INTEGER NOT NULL DEFAULT 1 CHECK (is_enabled IN (0, 1)),
    created_at             INTEGER NOT NULL,
    updated_at             INTEGER NOT NULL
) STRICT;

-- Rules of a project for one trigger (the engine's cache load and the project's rule list); FK cascade.
CREATE INDEX alert_rules_project_trigger ON alert_rules (project_id, trigger);

-- Channels of a rule: purpose notify (when it fires) or escalate (escalation). Real FKs both ways, so
-- deleting a channel removes it from every rule.
CREATE TABLE alert_rule_channels (
    rule_id    INTEGER NOT NULL REFERENCES alert_rules (id) ON DELETE CASCADE,
    purpose    TEXT    NOT NULL CHECK (purpose IN ('notify', 'escalate')),
    channel_id INTEGER NOT NULL REFERENCES notification_channels (id) ON DELETE CASCADE,
    PRIMARY KEY (rule_id, purpose, channel_id)
) STRICT, WITHOUT ROWID;

-- FK cascade from notification_channels, and "rules using this channel".
CREATE INDEX alert_rule_channels_channel ON alert_rule_channels (channel_id);

-- Per rule and subject (an issue, or a monitor in Phase 9): when it last fired (throttling), how often, and
-- the pending escalation. subject_id has no FOREIGN KEY (it points at issues or monitors); rows of deleted
-- subjects are harmless and go with their rule.
CREATE TABLE alert_state (
    rule_id         INTEGER NOT NULL REFERENCES alert_rules (id) ON DELETE CASCADE,
    subject_type    TEXT    NOT NULL CHECK (subject_type IN ('issue', 'monitor')),
    subject_id      INTEGER NOT NULL,
    last_fired_at   INTEGER NOT NULL,
    fire_count      INTEGER NOT NULL DEFAULT 1 CHECK (fire_count >= 1),
    suppressed      INTEGER NOT NULL DEFAULT 0 CHECK (suppressed >= 0),
    escalate_at     INTEGER,
    escalated_at    INTEGER,
    PRIMARY KEY (rule_id, subject_type, subject_id)
) STRICT, WITHOUT ROWID;

-- The escalation sweep: due escalations only.
CREATE INDEX alert_state_escalate ON alert_state (escalate_at) WHERE escalate_at IS NOT NULL;

-- Issues whose alerts are muted (until muted_until, or for good when NULL). One row per issue; deleting the
-- issue removes it.
CREATE TABLE issue_alert_mutes (
    issue_id    INTEGER PRIMARY KEY REFERENCES issues (id) ON DELETE CASCADE,
    muted_until INTEGER,
    created_at  INTEGER NOT NULL
) STRICT;
