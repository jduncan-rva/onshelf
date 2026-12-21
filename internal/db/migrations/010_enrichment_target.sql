-- Edition whose ISBN triggered the latest enrichment requeue. '' (legacy rows and
-- works never retargeted) means enrichment uses the oldest ISBN edition.
ALTER TABLE works ADD COLUMN enrichment_edition_id TEXT NOT NULL DEFAULT '';
