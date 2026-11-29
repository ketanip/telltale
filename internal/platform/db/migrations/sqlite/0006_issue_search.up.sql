-- 0006_issue_search: full-text search over issues (task 4.4) with FTS5.
-- Never edit this file once merged; add a new migration instead (rule 5). FTS5 virtual tables cannot
-- be STRICT; the runner exempts them and their shadow tables.
--
-- External-content table over issues(title, culprit), kept in step by triggers. The trigram tokenizer
-- gives substring matching ("ypeErr" finds TypeError, "views.py" finds app/views.py) and also serves
-- LIKE/GLOB on these columns; queries need at least 3 characters to use the index.
--
-- The update trigger fires only when title or culprit is in the SET list, so the batch writer's counter
-- update (times_seen, last_seen, ...) never touches the FTS index. Never SET title or culprit to the
-- same value in the hot path.
CREATE VIRTUAL TABLE issues_fts USING fts5 (
    title,
    culprit,
    content = 'issues',
    content_rowid = 'id',
    tokenize = 'trigram'
);

CREATE TRIGGER issues_fts_insert AFTER INSERT ON issues BEGIN
    INSERT INTO issues_fts (rowid, title, culprit) VALUES (new.id, new.title, new.culprit);
END;

CREATE TRIGGER issues_fts_delete AFTER DELETE ON issues BEGIN
    INSERT INTO issues_fts (issues_fts, rowid, title, culprit) VALUES ('delete', old.id, old.title, old.culprit);
END;

CREATE TRIGGER issues_fts_update AFTER UPDATE OF title, culprit ON issues BEGIN
    INSERT INTO issues_fts (issues_fts, rowid, title, culprit) VALUES ('delete', old.id, old.title, old.culprit);
    INSERT INTO issues_fts (rowid, title, culprit) VALUES (new.id, new.title, new.culprit);
END;
