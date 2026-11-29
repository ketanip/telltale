-- 0011_issue_workflow: issue comments, watchers and ownership rules (D15, tasks 4.3 and 4.5).
-- Never edit this file once merged; add a new migration instead (rule 5). Every table is STRICT.
-- Every change to these tables writes an activity_log entry in the same transaction (D18).

-- Comments on an issue. The author is a person or an agent (D16, D18); the name is a snapshot so the
-- thread still reads after a token is renamed. Delete is soft (deleted_at): the thread keeps its order
-- and the activity log keeps pointing at a row that exists; readers hide deleted comments.
CREATE TABLE issue_comments (
    id          INTEGER PRIMARY KEY,
    issue_id    INTEGER NOT NULL REFERENCES issues (id) ON DELETE CASCADE,
    author_type TEXT    NOT NULL CHECK (author_type IN ('user', 'agent')),
    -- users.id for user, tokens.id for agent. No FOREIGN KEY, as for issues.assignee_user_id.
    author_id   INTEGER NOT NULL,
    author_name TEXT    NOT NULL CHECK (length(author_name) BETWEEN 1 AND 100),
    body        TEXT    NOT NULL CHECK (length(body) BETWEEN 1 AND 20000),
    created_at  INTEGER NOT NULL,
    edited_at   INTEGER,
    deleted_at  INTEGER
) STRICT;

-- The thread of an issue in order; FK cascade from issues.
CREATE INDEX issue_comments_issue ON issue_comments (issue_id, created_at);

-- Who watches an issue (notified on changes, D15). Only people watch; user_id is users.id.
CREATE TABLE issue_watchers (
    issue_id   INTEGER NOT NULL REFERENCES issues (id) ON DELETE CASCADE,
    user_id    INTEGER NOT NULL,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (issue_id, user_id)
) STRICT, WITHOUT ROWID;

-- "Issues I watch".
CREATE INDEX issue_watchers_user ON issue_watchers (user_id);

-- Ownership rules (D15): a path or URL glob assigns new issues of the project to a user. Rules are
-- tried in (position, id) order and the first match wins. path matches a stack frame file name,
-- url matches the request URL of the issue's first event; both use * (any run) and ? (one character).
CREATE TABLE ownership_rules (
    id               INTEGER PRIMARY KEY,
    project_id       INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    kind             TEXT    NOT NULL CHECK (kind IN ('path', 'url')),
    pattern          TEXT    NOT NULL CHECK (length(pattern) BETWEEN 1 AND 512),
    assignee_user_id INTEGER NOT NULL,
    position         INTEGER NOT NULL DEFAULT 0 CHECK (position >= 0),
    created_at       INTEGER NOT NULL,
    updated_at       INTEGER NOT NULL
) STRICT;

-- Rules of a project in evaluation order; FK cascade from projects.
CREATE INDEX ownership_rules_project ON ownership_rules (project_id, position, id);
