-- Keep ready series bibliographies cached across membership edits; non-ready
-- series still requeue on membership changes, and QueueSeriesEnrichment still
-- forces a manual refresh regardless of status.
DROP TRIGGER IF EXISTS work_series_bibliography_insert;
DROP TRIGGER IF EXISTS work_series_bibliography_update;
DROP TRIGGER IF EXISTS work_series_bibliography_delete;

CREATE TRIGGER work_series_bibliography_insert AFTER INSERT ON work_series
BEGIN
    UPDATE series SET bibliography_status = 'pending', bibliography_attempts = 0,
        bibliography_next_at = 0, bibliography_error = '',
        bibliography_generation = bibliography_generation + 1
    WHERE id = NEW.series_id AND bibliography_status <> 'ready';
END;

CREATE TRIGGER work_series_bibliography_update AFTER UPDATE ON work_series
WHEN OLD.series_id IS NOT NEW.series_id OR OLD.work_id IS NOT NEW.work_id OR OLD.position IS NOT NEW.position
BEGIN
    UPDATE series SET bibliography_status = 'pending', bibliography_attempts = 0,
        bibliography_next_at = 0, bibliography_error = '',
        bibliography_generation = bibliography_generation + 1
    WHERE id IN (OLD.series_id, NEW.series_id) AND bibliography_status <> 'ready';
END;

CREATE TRIGGER work_series_bibliography_delete AFTER DELETE ON work_series
BEGIN
    UPDATE series SET bibliography_status = 'pending', bibliography_attempts = 0,
        bibliography_next_at = 0, bibliography_error = '',
        bibliography_generation = bibliography_generation + 1
    WHERE id = OLD.series_id AND bibliography_status <> 'ready';
END;
