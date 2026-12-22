ALTER TABLE works ADD COLUMN index_tags_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE works ADD COLUMN index_tags_status TEXT NOT NULL DEFAULT '';
ALTER TABLE works ADD COLUMN index_tags_error TEXT NOT NULL DEFAULT '';
ALTER TABLE works ADD COLUMN index_tags_attempts INTEGER NOT NULL DEFAULT 0;
ALTER TABLE works ADD COLUMN index_tags_next_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE works ADD COLUMN index_tags_updated_at INTEGER NOT NULL DEFAULT 0;

CREATE INDEX idx_works_index_tags_status ON works(index_tags_status) WHERE index_tags_status = 'pending';

-- Expand the shared catalog FTS5 index with genres, LLM-indexed catalog tags
-- (index_tags, distinct from per-user user_tags_fts), and description/synopsis.
-- Keep existing title/authors/series/isbns text when relational rows are absent.
ALTER TABLE works_fts RENAME TO works_fts_old;
CREATE VIRTUAL TABLE works_fts USING fts5(
    work_id UNINDEXED,
    title,
    authors,
    series,
    isbns,
    genres,
    index_tags,
    description
);

INSERT INTO works_fts (work_id, title, authors, series, isbns, genres, index_tags, description)
SELECT w.id,
       COALESCE(NULLIF(w.title, ''), old.title, ''),
       COALESCE(NULLIF((SELECT group_concat(name, ' ') FROM (
           SELECT a.name FROM work_authors wa JOIN authors a ON a.id = wa.author_id
           WHERE wa.work_id = w.id ORDER BY wa.position
       )), ''), old.authors, ''),
       COALESCE(NULLIF((SELECT group_concat(se.name, ' ') FROM work_series ws
           JOIN series se ON se.id = ws.series_id WHERE ws.work_id = w.id), ''), old.series, ''),
       COALESCE(NULLIF((SELECT group_concat(trim(isbn10 || ' ' || isbn13 || ' ' || asin), ' ')
           FROM editions WHERE work_id = w.id), ''), old.isbns, ''),
       COALESCE((SELECT group_concat(g.value, ' ') FROM json_each(w.genres_json) g
           WHERE trim(g.value) != ''), ''),
       COALESCE((SELECT group_concat(t.value, ' ') FROM json_each(w.index_tags_json) t
           WHERE trim(t.value) != ''), ''),
       COALESCE(w.description, '')
FROM works w
LEFT JOIN works_fts_old old ON old.work_id = w.id;

DROP TABLE works_fts_old;
