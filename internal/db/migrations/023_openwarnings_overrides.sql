ALTER TABLE work_content_warnings
    ADD COLUMN openwarnings_id TEXT NOT NULL DEFAULT '';

CREATE UNIQUE INDEX idx_work_content_warnings_openwarnings_id
    ON work_content_warnings (work_id, openwarnings_id)
    WHERE openwarnings_id != '';

CREATE TABLE work_content_warning_dismissals (
    work_id TEXT NOT NULL REFERENCES works(id) ON DELETE CASCADE,
    warning_id TEXT NOT NULL CHECK (length(trim(warning_id)) > 0),
    label TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    PRIMARY KEY (work_id, warning_id)
);
