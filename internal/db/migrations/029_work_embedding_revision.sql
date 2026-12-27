-- Older embeddings have an unknown revision; compare their hash once on upgrade.
ALTER TABLE works ADD COLUMN embedding_rev INTEGER NOT NULL DEFAULT 1;
ALTER TABLE work_embeddings ADD COLUMN embedding_rev INTEGER NOT NULL DEFAULT 0;
CREATE INDEX idx_works_created_id ON works(created_at, id);

CREATE TRIGGER works_embedding_catalog_update
AFTER UPDATE OF title, genres_json, index_tags_json, description ON works
WHEN OLD.title IS NOT NEW.title OR OLD.genres_json IS NOT NEW.genres_json
    OR OLD.index_tags_json IS NOT NEW.index_tags_json OR OLD.description IS NOT NEW.description
BEGIN
    UPDATE works SET embedding_rev = embedding_rev + 1 WHERE id = NEW.id;
END;

CREATE TRIGGER work_authors_embedding_insert AFTER INSERT ON work_authors
BEGIN
    UPDATE works SET embedding_rev = embedding_rev + 1 WHERE id = NEW.work_id;
END;

CREATE TRIGGER work_authors_embedding_delete AFTER DELETE ON work_authors
BEGIN
    UPDATE works SET embedding_rev = embedding_rev + 1 WHERE id = OLD.work_id;
END;

CREATE TRIGGER work_authors_embedding_update
AFTER UPDATE OF work_id, author_id, position ON work_authors
WHEN OLD.work_id IS NOT NEW.work_id OR OLD.author_id IS NOT NEW.author_id OR OLD.position IS NOT NEW.position
BEGIN
    UPDATE works SET embedding_rev = embedding_rev + 1 WHERE id IN (OLD.work_id, NEW.work_id);
END;

CREATE TRIGGER authors_embedding_name_update AFTER UPDATE OF name ON authors
WHEN OLD.name IS NOT NEW.name
BEGIN
    UPDATE works SET embedding_rev = embedding_rev + 1
    WHERE id IN (SELECT work_id FROM work_authors WHERE author_id = NEW.id);
END;

CREATE TRIGGER work_series_embedding_insert AFTER INSERT ON work_series
BEGIN
    UPDATE works SET embedding_rev = embedding_rev + 1 WHERE id = NEW.work_id;
END;

CREATE TRIGGER work_series_embedding_delete AFTER DELETE ON work_series
BEGIN
    UPDATE works SET embedding_rev = embedding_rev + 1 WHERE id = OLD.work_id;
END;

CREATE TRIGGER work_series_embedding_update AFTER UPDATE OF work_id, series_id ON work_series
WHEN OLD.work_id IS NOT NEW.work_id OR OLD.series_id IS NOT NEW.series_id
BEGIN
    UPDATE works SET embedding_rev = embedding_rev + 1 WHERE id IN (OLD.work_id, NEW.work_id);
END;

CREATE TRIGGER series_embedding_name_update AFTER UPDATE OF name ON series
WHEN OLD.name IS NOT NEW.name
BEGIN
    UPDATE works SET embedding_rev = embedding_rev + 1
    WHERE id IN (SELECT work_id FROM work_series WHERE series_id = NEW.id);
END;
