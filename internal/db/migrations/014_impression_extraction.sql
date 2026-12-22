-- One persistent LLM impression-extraction job per personal user_books row.
-- job_id is a fresh db.NewID() on every (re)queue and never reused, so a stale
-- worker result can never complete a newer job.
-- error is redacted (never contains the API key or upstream bodies).
CREATE TABLE impression_extractions (
    user_id TEXT NOT NULL,
    work_id TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('pending', 'succeeded', 'failed', 'skipped')),
    error TEXT NOT NULL DEFAULT '',
    job_id TEXT NOT NULL,
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (user_id, work_id),
    FOREIGN KEY (user_id, work_id) REFERENCES user_books(user_id, work_id) ON DELETE CASCADE
);
CREATE INDEX idx_impression_extractions_pending ON impression_extractions(status, updated_at);
