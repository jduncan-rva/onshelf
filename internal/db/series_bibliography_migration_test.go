package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func openMigratedBefore(t *testing.T, ctx context.Context, stopPrefix string) (string, *sql.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pre"+stopPrefix+".db")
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
		if entry.Name() >= stopPrefix {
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
	return path, raw
}

func TestMigration026SeriesBibliographyBackfill(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path, raw := openMigratedBefore(t, ctx, "026")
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
	if _, err := conn.Exec(`INSERT INTO series_volumes(series_id,position,title) VALUES ('s1',2,'Two')`); err != nil {
		t.Fatalf("whole position rejected: %v", err)
	}
	for _, pos := range []any{2.5, 0, -1, "x"} {
		if _, err := conn.Exec(`INSERT INTO series_volumes(series_id,position,title) VALUES ('s1',?,'Bad')`, pos); err == nil {
			t.Fatalf("position %v accepted", pos)
		}
	}
}

func TestMigration027DropSeriesBibliographyProvenance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path, raw := openMigratedBefore(t, ctx, "027")
	if _, err := raw.Exec(`
		INSERT INTO works(id,title,sort_title,normalized_key,description,enrichment_status,enrichment_error,created_at,updated_at)
		VALUES ('w1','Book One','book one','w1','','complete','',1,2);
		INSERT INTO series(id,name,normalized_name,created_at) VALUES ('s1','Chronicle','chronicle',1);
		INSERT INTO work_series(work_id,series_id,position,position_label) VALUES ('w1','s1',1.0,'1');
		UPDATE series
		SET bibliography_status = 'ready', bibliography_attempts = 2, bibliography_next_at = 12345,
		    bibliography_checked_at = 99999, bibliography_error = 'prev', bibliography_source = 'hardcover',
		    bibliography_generation = 4
		WHERE id = 's1';
		INSERT INTO series_volumes(series_id,position,title,authors_json,isbn10,isbn13,cover_url,first_published_year,source,hardcover_book_id,openlibrary_work_key)
		VALUES
			('s1',2,'Book Two','["Ada"]','0316229261','9780316229265','https://covers.example.com/2.jpg',2020,'hardcover','42',''),
			('s1',3,'Book Three','["Ada"]','','',NULL,2021,'openlibrary','','/works/OL3W');
	`); err != nil {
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

	if n := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM pragma_foreign_key_check`); n != 0 {
		t.Fatalf("foreign_key_check violations after 027 = %d", n)
	}
	if n := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM pragma_table_info('series') WHERE name IN ('bibliography_checked_at','bibliography_source')`); n != 0 {
		t.Fatalf("dropped series columns still present: %d", n)
	}
	if n := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM pragma_table_info('series_volumes') WHERE name = 'source'`); n != 0 {
		t.Fatalf("dropped series_volumes.source still present: %d", n)
	}
	if n := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM work_series ws JOIN series s ON s.id = ws.series_id
		WHERE ws.work_id = 'w1' AND ws.series_id = 's1' AND ws.position = 1 AND s.name = 'Chronicle'
		  AND s.bibliography_status = 'ready' AND s.bibliography_attempts = 2 AND s.bibliography_next_at = 12345
		  AND s.bibliography_error = 'prev' AND s.bibliography_generation = 4`); n != 1 {
		t.Fatalf("preserved series + membership count = %d, want 1", n)
	}
	if n := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM series_volumes
		WHERE series_id = 's1' AND position = 2 AND title = 'Book Two' AND authors_json = '["Ada"]'
		  AND isbn10 = '0316229261' AND isbn13 = '9780316229265' AND cover_url = 'https://covers.example.com/2.jpg'
		  AND first_published_year = 2020 AND hardcover_book_id = '42' AND openlibrary_work_key = ''`); n != 1 {
		t.Fatalf("preserved Hardcover volume count = %d, want 1", n)
	}
	if n := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM series_volumes
		WHERE series_id = 's1' AND position = 3 AND title = 'Book Three' AND authors_json = '["Ada"]'
		  AND cover_url IS NULL AND first_published_year = 2021
		  AND hardcover_book_id = '' AND openlibrary_work_key = '/works/OL3W'`); n != 1 {
		t.Fatalf("preserved OpenLibrary volume count = %d, want 1", n)
	}

	for _, tc := range []struct {
		name, query string
	}{
		{"invalid status", `UPDATE series SET bibliography_status = 'bogus' WHERE id = 's1'`},
		{"zero position", `INSERT INTO series_volumes(series_id,position,title) VALUES ('s1',0,'Zero')`},
		{"fractional position", `INSERT INTO series_volumes(series_id,position,title) VALUES ('s1',1.5,'Frac')`},
		{"blank title", `INSERT INTO series_volumes(series_id,position,title) VALUES ('s1',4,'')`},
		{"http cover", `INSERT INTO series_volumes(series_id,position,title,cover_url) VALUES ('s1',4,'HTTP','http://example.com/c.jpg')`},
		{"missing series fk", `INSERT INTO series_volumes(series_id,position,title) VALUES ('missing',1,'Orphan')`},
	} {
		if _, err := conn.Exec(tc.query); err == nil {
			t.Fatalf("%s unexpectedly accepted", tc.name)
		}
	}

	if _, err := conn.Exec(`DELETE FROM work_series WHERE work_id = 'w1' AND series_id = 's1'`); err != nil {
		t.Fatal(err)
	}
	if n := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM series
		WHERE id = 's1' AND bibliography_status = 'ready' AND bibliography_attempts = 2
		  AND bibliography_next_at = 12345 AND bibliography_error = 'prev' AND bibliography_generation = 4`); n != 1 {
		t.Fatalf("work_series delete trigger modified ready series: %d", n)
	}
	if _, err := conn.Exec(`DELETE FROM series WHERE id = 's1'`); err != nil {
		t.Fatal(err)
	}
	if n := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM series_volumes WHERE series_id = 's1'`); n != 0 {
		t.Fatalf("series delete did not cascade to series_volumes: %d", n)
	}
	if n := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM pragma_foreign_key_check`); n != 0 {
		t.Fatalf("foreign_key_check violations after cleanup = %d", n)
	}
}

func TestMigration028SeriesBibliographyReadyGuard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path, raw := openMigratedBefore(t, ctx, "028")
	if _, err := raw.Exec(`
		INSERT INTO works(id,title,sort_title,normalized_key,description,enrichment_status,enrichment_error,created_at,updated_at) VALUES
			('w1','One','one','w1','','complete','',1,2),
			('w2','Two','two','w2','','complete','',1,2),
			('w3','Three','three','w3','','complete','',1,2);
		INSERT INTO series(id,name,normalized_name,created_at,bibliography_status,bibliography_attempts,bibliography_next_at,bibliography_error,bibliography_generation) VALUES
			('s_ready','Ready','ready',1,'pending',0,0,'',0),
			('s_pending','Pending','pending',1,'pending',1,500,'retry',1),
			('s_empty','Empty','empty',1,'empty',0,0,'',2),
			('s_failed','Failed','failed',1,'failed',3,99999,'boom',3);
		INSERT INTO work_series(work_id,series_id,position,position_label) VALUES ('w1','s_ready',1.0,'1');
		UPDATE series SET bibliography_status = 'ready', bibliography_attempts = 2,
			bibliography_next_at = 12345, bibliography_error = 'prev', bibliography_generation = 4
		WHERE id = 's_ready';
		INSERT INTO series_volumes(series_id,position,title) VALUES ('s_ready',2,'Cached Vol');
	`); err != nil {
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
	if n := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM pragma_foreign_key_check`); n != 0 {
		t.Fatalf("foreign_key_check violations after 028 = %d", n)
	}

	assertReadyUntouched := func(step string) {
		t.Helper()
		if n := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM series
			WHERE id = 's_ready' AND bibliography_status = 'ready' AND bibliography_attempts = 2
			  AND bibliography_next_at = 12345 AND bibliography_error = 'prev' AND bibliography_generation = 4`); n != 1 {
			t.Fatalf("%s modified ready series", step)
		}
		if n := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM series_volumes
			WHERE series_id = 's_ready' AND position = 2 AND title = 'Cached Vol'`); n != 1 {
			t.Fatalf("%s modified ready series_volumes", step)
		}
	}

	// INSERT, UPDATE (position, work_id, and move to non-ready series), and DELETE on ready series.
	for _, tc := range []struct {
		step, query string
	}{
		{"insert", `INSERT INTO work_series(work_id,series_id,position,position_label) VALUES ('w2','s_ready',2.0,'2')`},
		{"update position", `UPDATE work_series SET position = 2.5, position_label = '2.5' WHERE work_id = 'w2' AND series_id = 's_ready'`},
		{"update work_id", `UPDATE work_series SET work_id = 'w3' WHERE work_id = 'w2' AND series_id = 's_ready'`},
		{"delete", `DELETE FROM work_series WHERE work_id = 'w3' AND series_id = 's_ready'`},
	} {
		if _, err := conn.Exec(tc.query); err != nil {
			t.Fatalf("%s: %v", tc.step, err)
		}
		assertReadyUntouched(tc.step)
	}

	// Moving a member from ready -> pending leaves ready untouched and requeues pending.
	if _, err := conn.Exec(`UPDATE work_series SET series_id = 's_pending' WHERE work_id = 'w1' AND series_id = 's_ready'`); err != nil {
		t.Fatal(err)
	}
	assertReadyUntouched("move ready->pending")
	if n := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM series
		WHERE id = 's_pending' AND bibliography_status = 'pending' AND bibliography_attempts = 0
		  AND bibliography_next_at = 0 AND bibliography_error = '' AND bibliography_generation = 2`); n != 1 {
		t.Fatalf("move into pending series did not requeue it")
	}

	// Non-ready series (pending, empty, failed) still requeue on insert, update, and delete.
	for _, tc := range []struct {
		id  string
		gen int
	}{
		{"s_pending", 2},
		{"s_empty", 2},
		{"s_failed", 3},
	} {
		if _, err := conn.Exec(`INSERT INTO work_series(work_id,series_id,position,position_label) VALUES ('w2',?,2.0,'2')`, tc.id); err != nil {
			t.Fatalf("insert %s: %v", tc.id, err)
		}
		if n := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM series
			WHERE id = ? AND bibliography_status = 'pending' AND bibliography_attempts = 0
			  AND bibliography_next_at = 0 AND bibliography_error = '' AND bibliography_generation = ?`, tc.id, tc.gen+1); n != 1 {
			t.Fatalf("insert did not requeue %s", tc.id)
		}
		if _, err := conn.Exec(`UPDATE work_series SET position = 3.0 WHERE work_id = 'w2' AND series_id = ?`, tc.id); err != nil {
			t.Fatalf("update %s: %v", tc.id, err)
		}
		if n := queryScalarInt(t, ctx, conn, `SELECT bibliography_generation FROM series WHERE id = ?`, tc.id); n != tc.gen+2 {
			t.Fatalf("update %s generation = %d, want %d", tc.id, n, tc.gen+2)
		}
		if _, err := conn.Exec(`DELETE FROM work_series WHERE work_id = 'w2' AND series_id = ?`, tc.id); err != nil {
			t.Fatalf("delete %s: %v", tc.id, err)
		}
		if n := queryScalarInt(t, ctx, conn, `SELECT bibliography_generation FROM series WHERE id = ?`, tc.id); n != tc.gen+3 {
			t.Fatalf("delete %s generation = %d, want %d", tc.id, n, tc.gen+3)
		}
	}
}
