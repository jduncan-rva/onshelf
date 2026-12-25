package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestMigration022OpenWarningsPreservesContentWarnings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pre022.db")
	raw, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = raw.Close() })
	if _, err := raw.Exec("CREATE TABLE schema_migrations(name TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() >= "022" {
			break
		}
		script, err := migrationsFS.ReadFile("migrations/" + entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		if err := applyMigration(ctx, raw, entry.Name(), script); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := raw.Exec(`INSERT INTO works(id,title,sort_title,normalized_key,created_at,updated_at) VALUES ('w','Work','work','w',1,2)`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO work_content_warnings(id,work_id,label,normalized_label,domain,severity,note,source,created_at,updated_at)
 VALUES ('cw','w','Custom label','custom label','Violence','moderate','kept','manual',3,4)`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	conn, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if n := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM work_content_warnings WHERE id='cw' AND label='Custom label'
 AND domain='Violence' AND severity='moderate' AND note='kept' AND updated_at=4`); n != 1 {
		t.Fatalf("preserved content warnings=%d", n)
	}
	if n := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM household_openwarnings_settings WHERE id=1 AND enabled=1
 AND active_dir='' AND installed_version='' AND counts_json='{}' AND last_checked_at=0 AND last_error='' AND updated_at>0`); n != 1 {
		t.Fatalf("default settings rows=%d", n)
	}
	if _, err := conn.Exec(`INSERT INTO household_openwarnings_settings(id, updated_at) VALUES (2, 1)`); err == nil {
		t.Fatal("expected single-row settings table")
	}
	if n := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM pragma_foreign_key_check`); n != 0 {
		t.Fatalf("foreign key violations=%d", n)
	}
}
