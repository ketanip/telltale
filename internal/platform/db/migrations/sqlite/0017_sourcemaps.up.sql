-- 0017_sourcemaps: uploaded JavaScript source maps and minified sources (Phase 12, tasks 12.1-12.2).
-- Never edit this file once merged; add a new migration instead (rule 5). Every table is STRICT.
-- Design and the queries each index serves: docs/specs/2026-11-29-schema-design.md section 17; code:
-- internal/modules/sourcemaps.
--
-- File contents are never stored here: they live in the sourcemaps BlobStore (v1: content-addressed files
-- under data_dir/blobs, keyed by the SHA-1 of the uncompressed content). These tables only index them.
-- Releases are referenced by version string, not by releases.id, as Sentry does: an upload may name a
-- release no event has reported yet, and events carry the string. Times are Unix milliseconds.

-- One assembled artifact bundle (sentry-cli sourcemaps upload): the zip sentry-cli built, identified by the
-- SHA-1 of its bytes. The same zip uploaded for another release or dist is another row (its files rows are
-- small; the blobs are shared). release / dist '' = none (debug-ID only bundles).
CREATE TABLE artifact_bundles (
    id         INTEGER PRIMARY KEY,
    checksum   BLOB    NOT NULL CHECK (length(checksum) = 20),
    release    TEXT    NOT NULL DEFAULT '' CHECK (length(release) <= 200),
    dist       TEXT    NOT NULL DEFAULT '' CHECK (length(dist) <= 64),
    file_count INTEGER NOT NULL CHECK (file_count >= 0),
    size       INTEGER NOT NULL CHECK (size >= 0),
    created_at INTEGER NOT NULL
) STRICT;

-- assemble: "is this bundle already there" (state ok on a re-upload or a poll).
CREATE UNIQUE INDEX artifact_bundles_checksum ON artifact_bundles (checksum, release, dist);
-- Retention by age.
CREATE INDEX artifact_bundles_created ON artifact_bundles (created_at);

-- The projects a bundle was uploaded for (assemble "projects"). Lookups for an event are limited to the
-- bundles of its project.
CREATE TABLE artifact_bundle_projects (
    project_id INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    bundle_id  INTEGER NOT NULL REFERENCES artifact_bundles (id) ON DELETE CASCADE,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (project_id, bundle_id)
) STRICT, WITHOUT ROWID;

-- FK cascade from artifact_bundles.
CREATE INDEX artifact_bundle_projects_bundle ON artifact_bundle_projects (bundle_id);

-- One file: a file of an artifact bundle (bundle_id set; release / dist copied from the bundle so one index
-- serves both kinds) or a legacy release file (bundle_id NULL; sentry-cli 1.x `releases files upload`,
-- organisation-wide like Sentry's). url is the file's URL as uploaded: "~/static/app.min.js" or a full URL.
-- debug_id is the 16-byte debug ID of a bundle file (manifest header debug-id), NULL when it has none.
-- headers: the file's headers as a JSON object (Sourcemap, debug-id, content-type).
CREATE TABLE sourcemap_files (
    id         INTEGER PRIMARY KEY,
    bundle_id  INTEGER REFERENCES artifact_bundles (id) ON DELETE CASCADE,
    release    TEXT    NOT NULL DEFAULT '' CHECK (length(release) <= 200),
    dist       TEXT    NOT NULL DEFAULT '' CHECK (length(dist) <= 64),
    url        TEXT    NOT NULL CHECK (length(url) BETWEEN 1 AND 2048),
    kind       TEXT    NOT NULL CHECK (kind IN ('minified_source', 'source_map', 'index_source_map', 'source', 'other')),
    debug_id   BLOB    CHECK (debug_id IS NULL OR length(debug_id) = 16),
    sha1       BLOB    NOT NULL CHECK (length(sha1) = 20),
    size       INTEGER NOT NULL CHECK (size >= 0),
    headers    TEXT    NOT NULL DEFAULT '{}' CHECK (json_valid(headers) AND json_type(headers) = 'object'),
    created_at INTEGER NOT NULL,
    CHECK (bundle_id IS NOT NULL OR release <> '')
) STRICT;

-- Symbolication by debug ID (debug_meta.images[].debug_id): the source map of a debug ID.
CREATE INDEX sourcemap_files_debug_id ON sourcemap_files (debug_id, kind) WHERE debug_id IS NOT NULL;
-- Symbolication by release: (release, dist, url) of the minified file and of its map.
CREATE INDEX sourcemap_files_release_url ON sourcemap_files (release, dist, url) WHERE release <> '';
-- A legacy release file name is unique in its release and dist (Sentry answers 409 otherwise).
CREATE UNIQUE INDEX sourcemap_files_release_name ON sourcemap_files (release, dist, url) WHERE bundle_id IS NULL;
-- FK cascade from artifact_bundles; "any legacy files at all" (bundle_id IS NULL).
CREATE INDEX sourcemap_files_bundle ON sourcemap_files (bundle_id);
-- Blob clean-up: is a blob still referenced.
CREATE INDEX sourcemap_files_sha1 ON sourcemap_files (sha1);
