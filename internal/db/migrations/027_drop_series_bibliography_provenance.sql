-- Drop unused series bibliography provenance columns introduced in 026.
ALTER TABLE series DROP COLUMN bibliography_checked_at;
ALTER TABLE series DROP COLUMN bibliography_source;
ALTER TABLE series_volumes DROP COLUMN source;
