package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestMigration026SeriesBibliographyBackfill(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pre026.db")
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
		if entry.Name() >= "026" {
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
	if _, err := raw.Exec(`INSERT INTO works(id,title,sort_title,normalized_key,description,enrichment_status,enrichment_error,created_at,updated_at)
 VALUES ('w1','Old Book','old book','w1','','complete','',1,2);
 INSERT INTO series(id,name,normalized_name,created_at) VALUES ('s1','Old Series','old series',1);
 INSERT INTO work_series(work_id,series_id,position,position_label) VALUES ('w1','s1',1.0,'1')`); err != nil {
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
	if n := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM work_series ws JOIN series s ON s.id = ws.series_id
 WHERE ws.work_id = 'w1' AND ws.position = 1 AND s.bibliography_status = 'pending' AND s.bibliography_attempts = 0
 AND s.bibliography_next_at = 0`); n != 1 {
		t.Fatalf("backfilled pending series with preserved membership = %d", n)
	}
	if _, err := conn.Exec(`INSERT INTO series_volumes(series_id,position,title,source) VALUES ('s1',2,'Two','hardcover')`); err != nil {
		t.Fatalf("whole position rejected: %v", err)
	}
	for _, pos := range []any{2.5, 0, -1, "x"} {
		if _, err := conn.Exec(`INSERT INTO series_volumes(series_id,position,title,source) VALUES ('s1',?,'Bad','hardcover')`, pos); err == nil {
			t.Fatalf("position %v accepted", pos)
		}
	}
}
