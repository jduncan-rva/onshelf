CREATE TABLE users (
    id TEXT PRIMARY KEY,
    email TEXT NOT NULL UNIQUE COLLATE NOCASE,
    display_name TEXT NOT NULL,
    password_hash TEXT NOT NULL,
    role TEXT NOT NULL CHECK (role IN ('admin', 'member')),
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);

CREATE TABLE sessions (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash TEXT NOT NULL UNIQUE,
    expires_at INTEGER NOT NULL,
    created_at INTEGER NOT NULL
);
CREATE INDEX idx_sessions_user ON sessions(user_id);

CREATE TABLE api_keys (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    prefix TEXT NOT NULL,
    key_hash TEXT NOT NULL UNIQUE,
    last_used_at INTEGER,
    created_at INTEGER NOT NULL
);
CREATE INDEX idx_api_keys_user ON api_keys(user_id);

CREATE TABLE works (
    id TEXT PRIMARY KEY,
    title TEXT NOT NULL,
    sort_title TEXT NOT NULL,
    normalized_key TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    first_published_year INTEGER,
    openlibrary_work_key TEXT NOT NULL DEFAULT '',
    hardcover_book_id INTEGER,
    cover_path TEXT NOT NULL DEFAULT '',
    cover_source_url TEXT NOT NULL DEFAULT '',
    metadata_overrides_json TEXT NOT NULL DEFAULT '[]',
    enrichment_status TEXT NOT NULL DEFAULT 'pending' CHECK (enrichment_status IN ('pending', 'complete', 'failed', 'manual')),
    enrichment_error TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE INDEX idx_works_normalized_key ON works(normalized_key);
CREATE INDEX idx_works_sort_title ON works(sort_title);
CREATE INDEX idx_works_ol_key ON works(openlibrary_work_key) WHERE openlibrary_work_key != '';
CREATE INDEX idx_works_enrichment ON works(enrichment_status) WHERE enrichment_status = 'pending';

CREATE TABLE authors (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    normalized_name TEXT NOT NULL UNIQUE,
    openlibrary_author_key TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL
);
CREATE INDEX idx_authors_name ON authors(name COLLATE NOCASE);

CREATE TABLE work_authors (
    work_id TEXT NOT NULL REFERENCES works(id) ON DELETE CASCADE,
    author_id TEXT NOT NULL REFERENCES authors(id) ON DELETE CASCADE,
    role TEXT NOT NULL DEFAULT 'author',
    position INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (work_id, author_id, role)
);
CREATE INDEX idx_work_authors_author ON work_authors(author_id);

CREATE TABLE series (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    normalized_name TEXT NOT NULL UNIQUE,
    created_at INTEGER NOT NULL
);

CREATE TABLE work_series (
    work_id TEXT NOT NULL REFERENCES works(id) ON DELETE CASCADE,
    series_id TEXT NOT NULL REFERENCES series(id) ON DELETE CASCADE,
    position REAL,
    position_label TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (work_id, series_id)
);
CREATE INDEX idx_work_series_series ON work_series(series_id, position);

CREATE TABLE editions (
    id TEXT PRIMARY KEY,
    work_id TEXT NOT NULL REFERENCES works(id) ON DELETE CASCADE,
    isbn10 TEXT NOT NULL DEFAULT '',
    isbn13 TEXT NOT NULL DEFAULT '',
    asin TEXT NOT NULL DEFAULT '',
    format TEXT NOT NULL DEFAULT 'unknown',
    title TEXT NOT NULL DEFAULT '',
    publisher TEXT NOT NULL DEFAULT '',
    published_year INTEGER,
    page_count INTEGER,
    duration_seconds INTEGER,
    language TEXT NOT NULL DEFAULT '',
    cover_path TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL
);
CREATE INDEX idx_editions_work ON editions(work_id);
CREATE UNIQUE INDEX idx_editions_isbn13 ON editions(isbn13) WHERE isbn13 != '';
CREATE UNIQUE INDEX idx_editions_isbn10 ON editions(isbn10) WHERE isbn10 != '';
CREATE UNIQUE INDEX idx_editions_asin ON editions(asin) WHERE asin != '';

CREATE TABLE copies (
    id TEXT PRIMARY KEY,
    work_id TEXT NOT NULL REFERENCES works(id) ON DELETE CASCADE,
    edition_id TEXT REFERENCES editions(id) ON DELETE SET NULL,
    format TEXT NOT NULL DEFAULT 'paperback',
    quantity INTEGER NOT NULL DEFAULT 1 CHECK (quantity > 0),
    shelf_location TEXT NOT NULL DEFAULT '',
    owner_user_id TEXT REFERENCES users(id) ON DELETE SET NULL,
    lent_to TEXT NOT NULL DEFAULT '',
    notes TEXT NOT NULL DEFAULT '',
    acquired_at TEXT NOT NULL DEFAULT '',
    source TEXT NOT NULL DEFAULT 'manual',
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE INDEX idx_copies_work ON copies(work_id);

CREATE TABLE user_books (
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    work_id TEXT NOT NULL REFERENCES works(id) ON DELETE CASCADE,
    status TEXT NOT NULL DEFAULT 'none' CHECK (status IN ('none', 'tbr', 'reading', 'read', 'dnf')),
    rating REAL CHECK (rating IS NULL OR (rating >= 0.25 AND rating <= 5.0)),
    review TEXT NOT NULL DEFAULT '',
    private_notes TEXT NOT NULL DEFAULT '',
    tags_json TEXT NOT NULL DEFAULT '[]',
    moods_json TEXT NOT NULL DEFAULT '[]',
    pace TEXT NOT NULL DEFAULT '',
    date_added TEXT NOT NULL DEFAULT '',
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (user_id, work_id)
);
CREATE INDEX idx_user_books_user_status ON user_books(user_id, status);
CREATE INDEX idx_user_books_work ON user_books(work_id);

CREATE TABLE read_runs (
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
    source TEXT NOT NULL DEFAULT 'manual' CHECK (source IN ('manual', 'storygraph', 'audiobookshelf')),
    source_key TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL
);
CREATE INDEX idx_read_runs_user_work ON read_runs(user_id, work_id);
CREATE INDEX idx_read_runs_user_finished ON read_runs(user_id, finished_at);
CREATE UNIQUE INDEX idx_read_runs_source_key ON read_runs(user_id, source, source_key) WHERE source_key != '';

CREATE VIRTUAL TABLE works_fts USING fts5(
    work_id UNINDEXED,
    title,
    authors,
    series,
    isbns,
    tags
);
