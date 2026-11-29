-- 0001_meta: install-wide facts as key/value pairs. Never edit this file once merged; add a
-- new migration instead (rule 5). Every table is STRICT.
--
-- install_id: random, made once when the database is created; identifies this install in
-- backups and support bundles. It is never sent anywhere (D26: no telemetry).
-- created_at: when the database was created, UTC, RFC 3339.
CREATE TABLE meta (
    key   TEXT NOT NULL PRIMARY KEY CHECK (length(key) BETWEEN 1 AND 64),
    value TEXT NOT NULL
) STRICT, WITHOUT ROWID;

INSERT INTO meta (key, value) VALUES
    ('install_id', lower(hex(randomblob(16)))),
    ('created_at', strftime('%Y-%m-%dT%H:%M:%fZ', 'now'));
