-- 0003_releases_environments: light releases and environments (full release features: Phase 10).
-- Never edit this file once merged; add a new migration instead (rule 5). Every table is STRICT.
--
-- Events and issues store release_id / environment_id instead of the strings: a version string such as
-- "web-shop@1.4.2+9f8e7d6" repeated on millions of events costs far more than an integer. The batch
-- writer resolves names to ids through an in-memory cache and inserts unknown names with
-- INSERT ... ON CONFLICT DO NOTHING.
--
-- Releases and environments are never deleted in v1 (environments can be hidden): events reference them
-- without an index on those columns, so a delete would have to scan every event.

-- Releases are organisation-wide, as in Sentry (sentry-cli creates them once for several projects).
CREATE TABLE releases (
    id            INTEGER PRIMARY KEY,
    version       TEXT    NOT NULL CHECK (length(version) BETWEEN 1 AND 200),
    ref           TEXT,
    url           TEXT,
    date_released INTEGER,
    created_at    INTEGER NOT NULL
) STRICT;

CREATE UNIQUE INDEX releases_version ON releases (version);

-- Which projects have seen a release (from events, or sentry-cli releases new -p).
CREATE TABLE release_projects (
    project_id INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    release_id INTEGER NOT NULL REFERENCES releases (id) ON DELETE CASCADE,
    first_seen INTEGER NOT NULL,
    last_seen  INTEGER NOT NULL,
    new_issues INTEGER NOT NULL DEFAULT 0 CHECK (new_issues >= 0),
    PRIMARY KEY (project_id, release_id)
) STRICT, WITHOUT ROWID;

-- Projects of a release (release page) and the FK cascade from releases.
CREATE INDEX release_projects_release ON release_projects (release_id);

CREATE TABLE environments (
    id         INTEGER PRIMARY KEY,
    name       TEXT    NOT NULL CHECK (length(name) BETWEEN 1 AND 64),
    created_at INTEGER NOT NULL
) STRICT;

CREATE UNIQUE INDEX environments_name ON environments (name);

CREATE TABLE environment_projects (
    project_id     INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    environment_id INTEGER NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    first_seen     INTEGER NOT NULL,
    is_hidden      INTEGER NOT NULL DEFAULT 0 CHECK (is_hidden IN (0, 1)),
    PRIMARY KEY (project_id, environment_id)
) STRICT, WITHOUT ROWID;

CREATE INDEX environment_projects_environment ON environment_projects (environment_id);
