-- Series bibliography enrichment: per-series lookup state plus the shared list of
-- verified main-line volumes. Existing series default to pending so they backfill.
ALTER TABLE series ADD COLUMN bibliography_status TEXT NOT NULL DEFAULT 'pending'
    CHECK (bibliography_status IN ('pending', 'ready', 'empty', 'failed'));
ALTER TABLE series ADD COLUMN bibliography_attempts INTEGER NOT NULL DEFAULT 0;
ALTER TABLE series ADD COLUMN bibliography_next_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE series ADD COLUMN bibliography_checked_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE series ADD COLUMN bibliography_error TEXT NOT NULL DEFAULT '';
ALTER TABLE series ADD COLUMN bibliography_source TEXT NOT NULL DEFAULT '';
-- Bumped on every requeue so an in-flight lookup cannot overwrite a newer request.
ALTER TABLE series ADD COLUMN bibliography_generation INTEGER NOT NULL DEFAULT 0;

CREATE INDEX idx_series_bibliography_pending ON series(created_at, id)
    WHERE bibliography_status = 'pending';

CREATE TABLE series_volumes (
    series_id TEXT NOT NULL REFERENCES series(id) ON DELETE CASCADE,
    position INTEGER NOT NULL CHECK (typeof(position) = 'integer' AND position > 0),
    title TEXT NOT NULL CHECK (title != ''),
    authors_json TEXT NOT NULL DEFAULT '[]',
    isbn10 TEXT NOT NULL DEFAULT '',
    isbn13 TEXT NOT NULL DEFAULT '',
    cover_url TEXT CHECK (cover_url IS NULL OR cover_url LIKE 'https://%'),
    first_published_year INTEGER,
    source TEXT NOT NULL,
    hardcover_book_id TEXT NOT NULL DEFAULT '',
    openlibrary_work_key TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (series_id, position)
);

-- Membership changes requeue the series lookup with fresh retry counters.
CREATE TRIGGER work_series_bibliography_insert AFTER INSERT ON work_series
BEGIN
    UPDATE series SET bibliography_status = 'pending', bibliography_attempts = 0,
        bibliography_next_at = 0, bibliography_error = '',
        bibliography_generation = bibliography_generation + 1
    WHERE id = NEW.series_id;
END;

CREATE TRIGGER work_series_bibliography_update AFTER UPDATE ON work_series
WHEN OLD.series_id IS NOT NEW.series_id OR OLD.work_id IS NOT NEW.work_id OR OLD.position IS NOT NEW.position
BEGIN
    UPDATE series SET bibliography_status = 'pending', bibliography_attempts = 0,
        bibliography_next_at = 0, bibliography_error = '',
        bibliography_generation = bibliography_generation + 1
    WHERE id IN (OLD.series_id, NEW.series_id);
END;

CREATE TRIGGER work_series_bibliography_delete AFTER DELETE ON work_series
BEGIN
    UPDATE series SET bibliography_status = 'pending', bibliography_attempts = 0,
        bibliography_next_at = 0, bibliography_error = '',
        bibliography_generation = bibliography_generation + 1
    WHERE id = OLD.series_id;
END;
