-- Rebuild read_runs so the source CHECK accepts 'goodreads'. Columns, FKs,
-- checks and indexes are otherwise unchanged from 001_initial.sql.
CREATE TABLE read_runs_new (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    work_id TEXT NOT NULL REFERENCES works(id) ON DELETE CASCADE,
    edition_id TEXT REFERENCES editions(id) ON DELETE SET NULL,
    format TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'finished' CHECK (status IN ('reading', 'finished', 'dnf')),
    started_at TEXT NOT NULL DEFAULT '',
    finished_at TEXT NOT NULL DEFAULT '',
    pages_read INTEGER,
    duration_seconds INTEGER,
    source TEXT NOT NULL DEFAULT 'manual' CHECK (source IN ('manual', 'storygraph', 'audiobookshelf', 'goodreads')),
    source_key TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL
);
INSERT INTO read_runs_new (id, user_id, work_id, edition_id, format, status, started_at, finished_at, pages_read, duration_seconds, source, source_key, created_at)
SELECT id, user_id, work_id, edition_id, format, status, started_at, finished_at, pages_read, duration_seconds, source, source_key, created_at
FROM read_runs;
DROP TABLE read_runs;
ALTER TABLE read_runs_new RENAME TO read_runs;
CREATE INDEX idx_read_runs_user_work ON read_runs(user_id, work_id);
CREATE INDEX idx_read_runs_user_finished ON read_runs(user_id, finished_at);
CREATE UNIQUE INDEX idx_read_runs_source_key ON read_runs(user_id, source, source_key) WHERE source_key != '';
