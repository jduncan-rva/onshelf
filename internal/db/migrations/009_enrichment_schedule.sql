-- Self-healing enrichment schedule. enrichment_next_at = 0 means "not scheduled":
-- legacy pending rows stay immediately due, legacy complete/failed rows are never
-- revisited (no upgrade backfill storm).
ALTER TABLE works ADD COLUMN enrichment_attempts INTEGER NOT NULL DEFAULT 0;
ALTER TABLE works ADD COLUMN enrichment_revisits INTEGER NOT NULL DEFAULT 0;
ALTER TABLE works ADD COLUMN enrichment_next_at INTEGER NOT NULL DEFAULT 0;
CREATE INDEX idx_works_enrichment_next_at ON works(enrichment_next_at) WHERE enrichment_next_at > 0;
