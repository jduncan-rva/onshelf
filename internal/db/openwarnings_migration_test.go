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

func TestMigration023OpenWarningsOverrides(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pre023.db")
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
		if entry.Name() >= "023" {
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
	if _, err := raw.Exec(`INSERT INTO works(id,title,sort_title,normalized_key,created_at,updated_at)
 VALUES ('w1','Work One','work one','w1',1,2),
 ('w2','Work Two','work two','w2',1,2)`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO work_content_warnings(id,work_id,label,normalized_label,domain,severity,note,source,created_at,updated_at)
 VALUES ('cw1','w1','Manual A','manual a','Violence','minor','','manual',3,4),
 ('cw2','w1','Manual B','manual b','Grief','moderate','keep','manual',5,6)`); err != nil {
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

	if n := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM work_content_warnings WHERE work_id='w1' AND openwarnings_id=''`); n != 2 {
		t.Fatalf("preserved manual warnings with empty openwarnings_id=%d, want 2", n)
	}
	if n := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM pragma_foreign_key_check`); n != 0 {
		t.Fatalf("foreign key violations=%d", n)
	}

	// Partial unique index enforces uniqueness only for non-empty openwarnings_id per work.
	if _, err := conn.Exec(`INSERT INTO work_content_warnings(id,work_id,label,normalized_label,openwarnings_id,created_at,updated_at)
 VALUES ('cw3','w1','Dog death','dog death','animals.dog-death',7,8)`); err != nil {
		t.Fatalf("insert linked warning on w1: %v", err)
	}
	if _, err := conn.Exec(`INSERT INTO work_content_warnings(id,work_id,label,normalized_label,openwarnings_id,created_at,updated_at)
 VALUES ('cw4','w1','Puppy dies','puppy dies','animals.dog-death',9,10)`); err == nil {
		t.Fatal("expected duplicate (work_id, openwarnings_id) to fail")
	}
	if _, err := conn.Exec(`INSERT INTO work_content_warnings(id,work_id,label,normalized_label,openwarnings_id,created_at,updated_at)
 VALUES ('cw5','w2','Dog death','dog death','animals.dog-death',11,12)`); err != nil {
		t.Fatalf("insert same openwarnings_id on w2: %v", err)
	}

	// Dismissals enforce non-empty warning_id, PK uniqueness, FK validity, and cascade delete.
	if _, err := conn.Exec(`INSERT INTO work_content_warning_dismissals(work_id,warning_id,label,created_at) VALUES ('w1','   ','Blank',1)`); err == nil {
		t.Fatal("expected blank warning_id dismissal to fail")
	}
	if _, err := conn.Exec(`INSERT INTO work_content_warning_dismissals(work_id,warning_id,label,created_at) VALUES ('missing','animals.dog-death','Dog death',1)`); err == nil {
		t.Fatal("expected dismissal for missing work to fail FK check")
	}
	if _, err := conn.Exec(`INSERT INTO work_content_warning_dismissals(work_id,warning_id,label,created_at) VALUES ('w1','animals.dog-death','Dog death',1)`); err != nil {
		t.Fatalf("insert dismissal on w1: %v", err)
	}
	if _, err := conn.Exec(`INSERT INTO work_content_warning_dismissals(work_id,warning_id,label,created_at) VALUES ('w1','animals.dog-death','Dup',2)`); err == nil {
		t.Fatal("expected duplicate dismissal PK to fail")
	}
	if _, err := conn.Exec(`INSERT INTO work_content_warning_dismissals(work_id,warning_id,created_at) VALUES ('w2','animals.dog-death',2)`); err != nil {
		t.Fatalf("insert dismissal on w2 with default label: %v", err)
	}
	if _, err := conn.Exec(`DELETE FROM works WHERE id='w1'`); err != nil {
		t.Fatalf("delete w1: %v", err)
	}
	if n := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM work_content_warning_dismissals WHERE work_id='w1'`); n != 0 {
		t.Fatalf("w1 dismissals remaining after work delete=%d, want 0", n)
	}
	if n := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM work_content_warning_dismissals WHERE work_id='w2' AND label=''`); n != 1 {
		t.Fatalf("w2 dismissals remaining=%d, want 1", n)
	}
	if n := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM pragma_foreign_key_check`); n != 0 {
		t.Fatalf("foreign key violations after delete=%d", n)
	}
}
