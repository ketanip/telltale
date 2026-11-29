-- 0014_release_health: deploys and hourly release health from session items (Phase 10).
-- Never edit this file once merged; add a new migration instead (rule 5). Every table is STRICT.
-- Design and the queries each index serves: docs/specs/2026-11-29-schema-design.md section 15.

-- Deploys of a release to an environment (sentry-cli releases deploys VERSION new -e ENV). Releases and
-- environments are never deleted in v1, so the cascades only matter for tests and future clean-ups.
CREATE TABLE deploys (
    id             INTEGER PRIMARY KEY,
    release_id     INTEGER NOT NULL REFERENCES releases (id) ON DELETE CASCADE,
    environment_id INTEGER NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
    name           TEXT    CHECK (length(name) BETWEEN 1 AND 200),
    url            TEXT    CHECK (length(url) BETWEEN 1 AND 2048),
    date_started   INTEGER,
    date_finished  INTEGER NOT NULL,
    created_at     INTEGER NOT NULL,
    CHECK (date_started IS NULL OR date_started <= date_finished)
) STRICT;

-- Deploys of a release, newest first (release page, lastDeploy, deployCount); FK cascade from releases.
CREATE INDEX deploys_release_finished ON deploys (release_id, date_finished);
-- FK cascade from environments.
CREATE INDEX deploys_environment ON deploys (environment_id);

-- Sessions are never stored one per row (schema spec section 10): the session handler adds each batch
-- to one row per (project, release, environment, hour the session started).
--
-- environment_id 0 = no environment (no FOREIGN KEY on it for that reason; environments are never
-- deleted). Counts: sessions started; sessions that ended healthy (exited); sessions with at least one
-- error (errored); crashed; abnormal (killed, app hang); unhandled (an uncaught error that did not end
-- the session, ingest Q20: its own count, not a crash).
--
-- users_hll / crashed_users_hll are HyperLogLog sketches (256 one-byte registers, about 6.5 % standard
-- error) of the distinct ids (did) seen and of those that crashed: the "distinct-user approximation".
-- Sketches of several hours merge by taking the maximum per register, so crash-free users over any range
-- is computed from the rows of that range. Empty sketch = zero-length BLOB.
CREATE TABLE release_health_hourly (
    project_id        INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    release_id        INTEGER NOT NULL REFERENCES releases (id) ON DELETE CASCADE,
    environment_id    INTEGER NOT NULL CHECK (environment_id >= 0),
    bucket_start      INTEGER NOT NULL CHECK (bucket_start % 3600000 = 0),
    sessions          INTEGER NOT NULL DEFAULT 0 CHECK (sessions >= 0),
    exited            INTEGER NOT NULL DEFAULT 0 CHECK (exited >= 0),
    errored           INTEGER NOT NULL DEFAULT 0 CHECK (errored >= 0),
    crashed           INTEGER NOT NULL DEFAULT 0 CHECK (crashed >= 0),
    abnormal          INTEGER NOT NULL DEFAULT 0 CHECK (abnormal >= 0),
    unhandled         INTEGER NOT NULL DEFAULT 0 CHECK (unhandled >= 0),
    users_hll         BLOB    NOT NULL DEFAULT X'' CHECK (length(users_hll) IN (0, 256)),
    crashed_users_hll BLOB    NOT NULL DEFAULT X'' CHECK (length(crashed_users_hll) IN (0, 256)),
    PRIMARY KEY (project_id, release_id, environment_id, bucket_start)
) STRICT, WITHOUT ROWID;

-- Project-wide health over a time range (all releases): the PK serves one release; this one the range.
CREATE INDEX release_health_hourly_project_bucket ON release_health_hourly (project_id, bucket_start);
-- FK cascade from releases.
CREATE INDEX release_health_hourly_release ON release_health_hourly (release_id);
