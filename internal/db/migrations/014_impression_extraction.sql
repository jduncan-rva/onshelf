-- One persistent LLM impression-extraction job per personal user_books row.
-- generation increments on every enqueue so a stale worker result is discarded.
-- error is redacted (never contains the API key or upstream bodies).
CREATE TABLE impression_extractions (
    user_id TEXT NOT NULL,
    work_id TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('pending', 'succeeded', 'failed', 'skipped')),
    error TEXT NOT NULL DEFAULT '',
    generation INTEGER NOT NULL DEFAULT 1,
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (user_id, work_id),
    FOREIGN KEY (user_id, work_id) REFERENCES user_books(user_id, work_id) ON DELETE CASCADE
);
CREATE INDEX idx_impression_extractions_pending ON impression_extractions(status, updated_at);
