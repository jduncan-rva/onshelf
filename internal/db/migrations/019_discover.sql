-- Per-user cached Open Library-verified Discover recommendations, dismissal memory,
-- and async refresh state. Every row is strictly scoped to user_id and cascades on delete.
CREATE TABLE discover_state (
    user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'ready', 'insufficient_history', 'unavailable')),
    requested_at INTEGER,
    generated_at INTEGER,
    evaluated_at INTEGER,
    last_error TEXT NOT NULL DEFAULT '',
    history_count INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL
);

CREATE TABLE discover_candidates (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    position INTEGER NOT NULL CHECK (position >= 0),
    title TEXT NOT NULL,
    authors_json TEXT NOT NULL DEFAULT '[]',
    openlibrary_work_key TEXT NOT NULL DEFAULT '',
    isbn10 TEXT NOT NULL DEFAULT '',
    isbn13 TEXT NOT NULL DEFAULT '',
    cover_url TEXT NOT NULL DEFAULT '',
    first_published_year INTEGER,
    reason TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX idx_discover_candidates_user_pos ON discover_candidates(user_id, position);

CREATE TABLE discover_dismissals (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    openlibrary_work_key TEXT NOT NULL DEFAULT '',
    normalized_key TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL
);
CREATE INDEX idx_discover_dismissals_user_ol
    ON discover_dismissals(user_id, openlibrary_work_key) WHERE openlibrary_work_key != '';
CREATE INDEX idx_discover_dismissals_user_norm
    ON discover_dismissals(user_id, normalized_key) WHERE normalized_key != '';
