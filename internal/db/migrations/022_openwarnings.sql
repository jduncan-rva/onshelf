-- Household-wide OpenWarnings dataset sync state (single row, admin-managed).
-- active_dir names the verified release directory under <data_dir>/openwarnings/releases/.
-- sqlite_sha256 / taxonomy_sha256 / notice_sha256 are the manifest SHA-256 values of the
-- installed openwarnings.sqlite.gz, taxonomy.json and NOTICE.md artifacts.
-- Timestamps are Unix milliseconds (0 = never). work_content_warnings is untouched.
CREATE TABLE household_openwarnings_settings (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    active_dir TEXT NOT NULL DEFAULT '',
    installed_version TEXT NOT NULL DEFAULT '',
    schema_version TEXT NOT NULL DEFAULT '',
    taxonomy_version TEXT NOT NULL DEFAULT '',
    generated_at TEXT NOT NULL DEFAULT '',
    contribute_url TEXT NOT NULL DEFAULT '',
    sqlite_sha256 TEXT NOT NULL DEFAULT '',
    taxonomy_sha256 TEXT NOT NULL DEFAULT '',
    notice_sha256 TEXT NOT NULL DEFAULT '',
    counts_json TEXT NOT NULL DEFAULT '{}',
    last_checked_at INTEGER NOT NULL DEFAULT 0,
    last_synced_at INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    updated_at INTEGER NOT NULL
);

INSERT INTO household_openwarnings_settings (id, updated_at)
VALUES (1, CAST(strftime('%s', 'now') AS INTEGER) * 1000);
