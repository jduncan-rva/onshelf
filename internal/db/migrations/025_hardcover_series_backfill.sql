-- Per-work marker for the one-shot Hardcover series backfill: set when a
-- completed work without series is requeued so each work is backfilled at most once.
ALTER TABLE works ADD COLUMN hardcover_series_checked INTEGER NOT NULL DEFAULT 0;
