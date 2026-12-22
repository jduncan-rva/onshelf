ALTER TABLE authors ADD COLUMN bio TEXT NOT NULL DEFAULT '';
ALTER TABLE authors ADD COLUMN short_description TEXT NOT NULL DEFAULT '';
ALTER TABLE authors ADD COLUMN birth_date TEXT NOT NULL DEFAULT '';
ALTER TABLE authors ADD COLUMN death_date TEXT NOT NULL DEFAULT '';
ALTER TABLE authors ADD COLUMN photo_path TEXT NOT NULL DEFAULT '';
ALTER TABLE authors ADD COLUMN wikidata_id TEXT NOT NULL DEFAULT '';
ALTER TABLE authors ADD COLUMN wikipedia_url TEXT NOT NULL DEFAULT '';
ALTER TABLE authors ADD COLUMN website_url TEXT NOT NULL DEFAULT '';
ALTER TABLE authors ADD COLUMN enrichment_status TEXT NOT NULL DEFAULT 'pending';
ALTER TABLE authors ADD COLUMN enrichment_error TEXT NOT NULL DEFAULT '';
ALTER TABLE authors ADD COLUMN enrichment_attempts INTEGER NOT NULL DEFAULT 0;
ALTER TABLE authors ADD COLUMN enrichment_next_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE authors ADD COLUMN updated_at INTEGER NOT NULL DEFAULT 0;

CREATE INDEX idx_authors_enrichment ON authors(enrichment_status) WHERE enrichment_status = 'pending';
