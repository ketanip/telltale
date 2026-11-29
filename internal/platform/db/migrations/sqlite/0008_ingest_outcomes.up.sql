-- 0008_ingest_outcomes: hourly rollup of ingest outcomes for the usage view (D15) and client reports.
-- Never edit this file once merged; add a new migration instead (rule 5). Every table is STRICT.
--
-- One row per (project, hour, key, category, outcome, reason) with a running quantity. The writer
-- aggregates a batch in memory and upserts; a row is inserted once per hour per combination and then
-- only updated in place.
--
-- outcome uses the ingest OutcomeKind names (kept, dropped, filtered, rate_limited, sampled, invalid,
-- too_large) plus client_discarded for SDK client reports (ingest spec 7.6), whose reason is the SDK's.
-- reason is the filter, rate-limit reason or invalid reason; '' when there is none.
CREATE TABLE ingest_outcomes (
    project_id   INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    bucket_start INTEGER NOT NULL CHECK (bucket_start % 3600000 = 0),
    key_id       INTEGER NOT NULL REFERENCES project_keys (id) ON DELETE CASCADE,
    category     TEXT    NOT NULL CHECK (length(category) BETWEEN 1 AND 64),
    outcome      TEXT    NOT NULL CHECK (outcome IN ('kept', 'dropped', 'filtered', 'rate_limited', 'sampled',
                                                     'invalid', 'too_large', 'client_discarded')),
    reason       TEXT    NOT NULL DEFAULT '' CHECK (length(reason) <= 64),
    quantity     INTEGER NOT NULL CHECK (quantity > 0),
    PRIMARY KEY (project_id, bucket_start, key_id, category, outcome, reason)
) STRICT, WITHOUT ROWID;

-- Org-wide usage over a time range, and pruning.
CREATE INDEX ingest_outcomes_bucket ON ingest_outcomes (bucket_start);
-- FK cascade from project_keys (keys are only deleted with their project).
CREATE INDEX ingest_outcomes_key ON ingest_outcomes (key_id);
