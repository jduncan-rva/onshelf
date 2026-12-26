package db

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenAndFTSQuery(t *testing.T) {
	t.Parallel()
	if _, err := Open(":memory:"); err == nil {
		t.Fatal("expected :memory: to be rejected")
	}
	conn, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	var mode string
	if err := conn.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("expected wal mode, got %q (err=%v)", mode, err)
	}
	got := FTSQuery(`Dune: Messiah (Book #2)`)
	want := `"dune"* "messiah"* "book"* "2"*`
	if got != want {
		t.Fatalf("FTSQuery = %q, want %q", got, want)
	}
}

func TestMigration003DropsCopyShelfLocation(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "pre003.db")
	rawConn, err := sql.Open("sqlite", sqliteDSN(dbPath))
	if err != nil {
		t.Fatalf("open pre-003 sqlite: %v", err)
	}
	ctx := context.Background()
	if _, err := rawConn.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			name TEXT PRIMARY KEY,
			applied_at INTEGER NOT NULL
		)
	`); err != nil {
		_ = rawConn.Close()
		t.Fatalf("create schema_migrations: %v", err)
	}
	for _, name := range []string{"001_initial.sql", "002_audiobookshelf.sql", "002_sso_identities.sql"} {
		raw, err := migrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			_ = rawConn.Close()
			t.Fatalf("read %s: %v", name, err)
		}
		if err := applyMigration(ctx, rawConn, name, raw); err != nil {
			_ = rawConn.Close()
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	if _, err := rawConn.ExecContext(ctx, `
		INSERT INTO users (id, email, display_name, password_hash, role, created_at, updated_at)
		VALUES ('u1', 'reader@example.test', 'Reader', 'hash', 'admin', 1000, 1000)
	`); err != nil {
		_ = rawConn.Close()
		t.Fatalf("insert user: %v", err)
	}
	if _, err := rawConn.ExecContext(ctx, `
		INSERT INTO works (id, title, sort_title, normalized_key, created_at, updated_at)
		VALUES ('w1', 'Dune', 'dune', 'dune', 1000, 1000)
	`); err != nil {
		_ = rawConn.Close()
		t.Fatalf("insert work: %v", err)
	}
	if _, err := rawConn.ExecContext(ctx, `
		INSERT INTO copies (id, work_id, format, quantity, shelf_location, owner_user_id, lent_to, notes, acquired_at, source, created_at, updated_at)
		VALUES ('c1', 'w1', 'hardcover', 2, 'Study', 'u1', 'Alex', 'Signed edition', '2025-03-10', 'manual', 1000, 1000)
	`); err != nil {
		_ = rawConn.Close()
		t.Fatalf("insert copy: %v", err)
	}
	if err := rawConn.Close(); err != nil {
		t.Fatalf("close pre-003 db: %v", err)
	}

	conn, err := Open(dbPath)
	if err != nil {
		t.Fatalf("open upgraded db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	var format, lentTo, notes, acquiredAt string
	var qty int
	if err := conn.QueryRowContext(ctx, `
		SELECT format, quantity, lent_to, notes, acquired_at FROM copies WHERE id = 'c1'
	`).Scan(&format, &qty, &lentTo, &notes, &acquiredAt); err != nil {
		t.Fatalf("query survived copy: %v", err)
	}
	if format != "hardcover" || qty != 2 || lentTo != "Alex" || notes != "Signed edition" || acquiredAt != "2025-03-10" {
		t.Fatalf("unexpected copy row: format=%q qty=%d lent_to=%q notes=%q acquired_at=%q", format, qty, lentTo, notes, acquiredAt)
	}

	rows, err := conn.QueryContext(ctx, `PRAGMA table_info(copies)`)
	if err != nil {
		t.Fatalf("pragma table_info: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			t.Fatalf("scan table_info: %v", err)
		}
		if name == "shelf_location" {
			t.Fatal("copies table still has shelf_location column after migration 003")
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("table_info rows: %v", err)
	}
}

func TestMigration004MovesTagsOutOfSharedFTS(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "pre004.db")
	rawConn, err := sql.Open("sqlite", sqliteDSN(dbPath))
	if err != nil {
		t.Fatalf("open pre-004 sqlite: %v", err)
	}
	ctx := context.Background()
	if _, err := rawConn.ExecContext(ctx, `CREATE TABLE schema_migrations (name TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
		_ = rawConn.Close()
		t.Fatalf("create schema_migrations: %v", err)
	}
	for _, name := range []string{"001_initial.sql", "002_audiobookshelf.sql", "002_sso_identities.sql", "003_drop_copy_shelf_location.sql"} {
		raw, err := migrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			_ = rawConn.Close()
			t.Fatalf("read %s: %v", name, err)
		}
		if err := applyMigration(ctx, rawConn, name, raw); err != nil {
			_ = rawConn.Close()
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	// Legacy state: both users' tags were merged into the shared catalog index.
	if _, err := rawConn.ExecContext(ctx, `
		INSERT INTO users (id, email, display_name, password_hash, role, created_at, updated_at) VALUES
			('u1', 'alice@example.test', 'Alice', 'hash', 'admin', 1000, 1000),
			('u2', 'bob@example.test', 'Bob', 'hash', 'member', 1000, 1000);
		INSERT INTO works (id, title, sort_title, normalized_key, created_at, updated_at)
			VALUES ('w1', 'Dune', 'dune', 'dune', 1000, 1000);
		INSERT INTO user_books (user_id, work_id, status, tags_json, updated_at) VALUES
			('u1', 'w1', 'read', '["comfortread","sci-fi"]', 1000),
			('u2', 'w1', 'tbr', '["bobsecret"]', 1000);
		INSERT INTO works_fts (work_id, title, authors, series, isbns, tags)
			VALUES ('w1', 'Dune', 'Frank Herbert', 'Dune Chronicles', '9780441172719', 'comfortread sci-fi bobsecret');
	`); err != nil {
		_ = rawConn.Close()
		t.Fatalf("seed legacy rows: %v", err)
	}
	if err := rawConn.Close(); err != nil {
		t.Fatalf("close pre-004 db: %v", err)
	}

	conn, err := Open(dbPath)
	if err != nil {
		t.Fatalf("open upgraded db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := conn.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return n
	}
	for _, term := range []string{"dune", "herbert", "chronicles", "9780441172719"} {
		if n := count(`SELECT COUNT(1) FROM works_fts WHERE works_fts MATCH ?`, FTSQuery(term)); n != 1 {
			t.Fatalf("catalog term %q matched %d rows, want 1", term, n)
		}
	}
	for _, term := range []string{"comfortread", "bobsecret", "sci"} {
		if n := count(`SELECT COUNT(1) FROM works_fts WHERE works_fts MATCH ?`, FTSQuery(term)); n != 0 {
			t.Fatalf("private tag %q still in shared FTS (%d rows)", term, n)
		}
	}
	if _, err := conn.ExecContext(ctx, `SELECT tags FROM works_fts`); err == nil {
		t.Fatal("works_fts still has a tags column")
	}
	ownTag := `SELECT COUNT(1) FROM user_tags_fts WHERE user_tags_fts MATCH ? AND user_id = ? AND work_id = 'w1'`
	if n := count(ownTag, FTSQuery("comfort"), "u1"); n != 1 {
		t.Fatalf("alice migrated tag rows = %d, want 1", n)
	}
	if n := count(ownTag, FTSQuery("fi"), "u1"); n != 1 {
		t.Fatalf("alice tokenized tag rows = %d, want 1", n)
	}
	if n := count(ownTag, FTSQuery("bobsecret"), "u1"); n != 0 {
		t.Fatalf("bob's tag visible to alice: %d rows", n)
	}
	if n := count(ownTag, FTSQuery("bobsecret"), "u2"); n != 1 {
		t.Fatalf("bob migrated tag rows = %d, want 1", n)
	}

	// Triggers keep the personal index in sync after the upgrade.
	if _, err := conn.ExecContext(ctx, `UPDATE user_books SET tags_json = '[]' WHERE user_id = 'u2'`); err != nil {
		t.Fatalf("clear bob tags: %v", err)
	}
	if n := count(`SELECT COUNT(1) FROM user_tags_fts WHERE user_id = 'u2'`); n != 0 {
		t.Fatalf("bob tag rows after clear = %d, want 0", n)
	}
	if _, err := conn.ExecContext(ctx, `DELETE FROM users WHERE id = 'u1'`); err != nil {
		t.Fatalf("delete alice: %v", err)
	}
	if n := count(`SELECT COUNT(1) FROM user_tags_fts`); n != 0 {
		t.Fatalf("tag rows after user cascade = %d, want 0", n)
	}
}

func TestMigration005UpNext(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pre005.db")
	raw, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = raw.Close() })
	if _, err := raw.Exec(`CREATE TABLE schema_migrations(name TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == "005_up_next.sql" {
			continue
		}
		script, err := migrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if err := applyMigration(ctx, raw, name, script); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := raw.Exec(`
 INSERT INTO users(id,email,display_name,password_hash,role,created_at,updated_at) VALUES ('u','u@example.test','U','hash','admin',1,1);
 INSERT INTO works(id,title,sort_title,normalized_key,created_at,updated_at) VALUES ('a','A','a','a',1,1),('b','B','b','b',1,1);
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
	if _, err := conn.Exec(`INSERT INTO user_up_next VALUES ('u','a',1,1),('u','b',2,1)`); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`UPDATE user_up_next SET position=0 WHERE work_id='a'`,
		`UPDATE user_up_next SET position=2 WHERE work_id='a'`,
		`INSERT INTO user_up_next VALUES ('u','a',3,1)`,
		`INSERT INTO user_up_next VALUES ('missing','a',1,1)`,
	} {
		if _, err := conn.Exec(query); err == nil {
			t.Fatalf("constraint accepted %s", query)
		}
	}

	for i, query := range []string{`DELETE FROM works WHERE id='a'`, `DELETE FROM users WHERE id='u'`} {
		if _, err := conn.Exec(query); err != nil {
			t.Fatal(err)
		}
		var count int
		if err := conn.QueryRow(`SELECT COUNT(*) FROM user_up_next`).Scan(&count); err != nil || count != 1-i {
			t.Fatalf("cascade after %s: count=%d err=%v", query, count, err)
		}
	}
	rows, err := conn.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() || rows.Err() != nil {
		t.Fatalf("foreign key violation: %v", rows.Err())
	}
}

func TestMigration006GoodreadsReadRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pre006.db")
	raw, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = raw.Close() })
	if _, err := raw.Exec(`CREATE TABLE schema_migrations(name TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if name := entry.Name(); name < "006" {
			script, err := migrationsFS.ReadFile("migrations/" + name)
			if err != nil {
				t.Fatal(err)
			}
			if err := applyMigration(ctx, raw, name, script); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := raw.Exec(`
 INSERT INTO users(id,email,display_name,password_hash,role,created_at,updated_at) VALUES ('u','u@example.test','U','h','admin',1,1),('v','v@example.test','V','h','member',1,1);
 INSERT INTO works(id,title,sort_title,normalized_key,created_at,updated_at) VALUES ('w','W','w','w',1,1);
 INSERT INTO editions(id,work_id,created_at) VALUES ('e','w',1);
 INSERT INTO read_runs(id,user_id,work_id,edition_id,format,status,started_at,finished_at,pages_read,duration_seconds,source,source_key,created_at) VALUES
  ('r1','u','w','e','hardcover','finished','2024-01-01','2024-01-09',300,NULL,'storygraph','sk',5),
  ('r2','u','w',NULL,'audiobook','reading','2024-02-01','',NULL,60,'audiobookshelf','abs',6),
  ('r3','v','w',NULL,'','dnf','','',NULL,NULL,'manual','',7);
 `); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO read_runs(id,user_id,work_id,source,created_at) VALUES ('x','u','w','goodreads',1)`); err == nil {
		t.Fatal("pre-006 schema accepted goodreads source")
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	conn, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	var got string
	if err := conn.QueryRow(`SELECT group_concat(id||':'||user_id||':'||COALESCE(edition_id,'-')||':'||format||':'||status||':'||started_at||':'||finished_at||':'||
		COALESCE(pages_read,'-')||':'||COALESCE(duration_seconds,'-')||':'||source||':'||source_key||':'||created_at, ' ') FROM (SELECT * FROM read_runs ORDER BY id)`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	want := "r1:u:e:hardcover:finished:2024-01-01:2024-01-09:300:-:storygraph:sk:5 r2:u:-:audiobook:reading:2024-02-01::-:60:audiobookshelf:abs:6 r3:v:-::dnf:::-:-:manual::7"
	if got != want {
		t.Fatalf("migrated rows = %q\nwant %q", got, want)
	}
	var indexes int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND tbl_name='read_runs' AND name IN
		('idx_read_runs_user_work','idx_read_runs_user_finished','idx_read_runs_source_key')`).Scan(&indexes); err != nil || indexes != 3 {
		t.Fatalf("indexes = %d, err=%v", indexes, err)
	}
	for _, tc := range []struct {
		query string
		ok    bool
	}{
		{`INSERT INTO read_runs(id,user_id,work_id,source,source_key,created_at) VALUES ('g','u','w','goodreads','sk',1)`, true},
		{`INSERT INTO read_runs(id,user_id,work_id,source,source_key,created_at) VALUES ('g2','v','w','goodreads','sk',1)`, true},
		{`INSERT INTO read_runs(id,user_id,work_id,source,source_key,created_at) VALUES ('d','u','w','goodreads','sk',1)`, false},
		{`INSERT INTO read_runs(id,user_id,work_id,source,created_at) VALUES ('b','u','w','bogus',1)`, false},
		{`INSERT INTO read_runs(id,user_id,work_id,status,created_at) VALUES ('s','u','w','paused',1)`, false},
		{`INSERT INTO read_runs(id,user_id,work_id,created_at) VALUES ('f','missing','w',1)`, false},
	} {
		if _, err := conn.Exec(tc.query); (err == nil) != tc.ok {
			t.Fatalf("%s: err=%v, want success=%v", tc.query, err, tc.ok)
		}
	}
	if _, err := conn.Exec(`DELETE FROM editions WHERE id='e'`); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(`SELECT COALESCE(edition_id,'null') FROM read_runs WHERE id='r1'`).Scan(&got); err != nil || got != "null" {
		t.Fatalf("edition FK set null = %q, err=%v", got, err)
	}
	if _, err := conn.Exec(`DELETE FROM users WHERE id='u'`); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM read_runs`).Scan(&left); err != nil || left != 2 {
		t.Fatalf("runs after user cascade = %d, err=%v", left, err)
	}
	rows, err := conn.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() || rows.Err() != nil {
		t.Fatalf("foreign key violation: %v", rows.Err())
	}
}

func TestApplyMigrationRollbackAndRetry(t *testing.T) {
	t.Parallel()
	const migrationName = "999_rollback_retry.sql"
	migrationSQL := []byte(`
		ALTER TABLE items ADD COLUMN note TEXT NOT NULL DEFAULT '';
		CREATE TABLE item_tags (item_id TEXT NOT NULL, tag TEXT NOT NULL);
		UPDATE items SET title = 'Updated' WHERE id = 'i1';
	`)

	cases := []struct {
		name           string
		createTrigger  string
		dropTrigger    string
		wantErrContext string
		wantErrCause   string
	}{
		{
			name:           "failing script",
			createTrigger:  `CREATE TRIGGER block_item_update BEFORE UPDATE ON items WHEN NEW.title = 'Updated' BEGIN SELECT RAISE(ABORT, 'script blocked'); END`,
			dropTrigger:    `DROP TRIGGER block_item_update`,
			wantErrContext: "apply migration " + migrationName,
			wantErrCause:   "script blocked",
		},
		{
			name:           "failing schema_migrations insert",
			createTrigger:  `CREATE TRIGGER block_migration_record BEFORE INSERT ON schema_migrations WHEN NEW.name = '` + migrationName + `' BEGIN SELECT RAISE(ABORT, 'record blocked'); END`,
			dropTrigger:    `DROP TRIGGER block_migration_record`,
			wantErrContext: "record migration " + migrationName,
			wantErrCause:   "record blocked",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			dbPath := filepath.Join(t.TempDir(), "rollback.db")
			conn, err := sql.Open("sqlite", sqliteDSN(dbPath))
			if err != nil {
				t.Fatalf("open sqlite: %v", err)
			}
			conn.SetMaxOpenConns(1)
			t.Cleanup(func() { _ = conn.Close() })

			if _, err := conn.ExecContext(ctx, `
				CREATE TABLE schema_migrations (name TEXT PRIMARY KEY, applied_at INTEGER NOT NULL);
				CREATE TABLE items (id TEXT PRIMARY KEY, title TEXT NOT NULL);
				INSERT INTO items (id, title) VALUES ('i1', 'Original');
			`); err != nil {
				t.Fatalf("seed fixture: %v", err)
			}
			if _, err := conn.ExecContext(ctx, tc.createTrigger); err != nil {
				t.Fatalf("create obstruction trigger: %v", err)
			}

			err = applyMigration(ctx, conn, migrationName, migrationSQL)
			if err == nil {
				t.Fatalf("expected %s to fail", tc.name)
			}
			if !strings.Contains(err.Error(), tc.wantErrContext) || !strings.Contains(err.Error(), tc.wantErrCause) {
				t.Fatalf("applyMigration err = %q, want context %q and cause %q", err.Error(), tc.wantErrContext, tc.wantErrCause)
			}

			assertForeignKeysEnabled(t, ctx, conn)
			if got := queryScalarInt(t, ctx, conn, `SELECT COUNT(1) FROM schema_migrations WHERE name = ?`, migrationName); got != 0 {
				t.Fatalf("schema_migrations count after rollback = %d, want 0", got)
			}
			if got := queryScalarInt(t, ctx, conn, `SELECT COUNT(1) FROM pragma_table_info('items') WHERE name = 'note'`); got != 0 {
				t.Fatalf("items.note column survived rollback (count=%d)", got)
			}
			if got := queryScalarInt(t, ctx, conn, `SELECT COUNT(1) FROM sqlite_master WHERE type = 'table' AND name = 'item_tags'`); got != 0 {
				t.Fatalf("item_tags table survived rollback (count=%d)", got)
			}
			var title string
			if err := conn.QueryRowContext(ctx, `SELECT title FROM items WHERE id = 'i1'`).Scan(&title); err != nil {
				t.Fatalf("query item title after rollback: %v", err)
			}
			if title != "Original" {
				t.Fatalf("item title after rollback = %q, want %q", title, "Original")
			}

			if _, err := conn.ExecContext(ctx, tc.dropTrigger); err != nil {
				t.Fatalf("drop obstruction trigger: %v", err)
			}
			if err := applyMigration(ctx, conn, migrationName, migrationSQL); err != nil {
				t.Fatalf("retry applyMigration after removing obstruction: %v", err)
			}

			assertForeignKeysEnabled(t, ctx, conn)
			if got := queryScalarInt(t, ctx, conn, `SELECT COUNT(1) FROM schema_migrations WHERE name = ?`, migrationName); got != 1 {
				t.Fatalf("schema_migrations count after retry = %d, want 1", got)
			}
			if got := queryScalarInt(t, ctx, conn, `SELECT COUNT(1) FROM pragma_table_info('items') WHERE name = 'note'`); got != 1 {
				t.Fatalf("items.note column missing after retry (count=%d)", got)
			}
			if got := queryScalarInt(t, ctx, conn, `SELECT COUNT(1) FROM sqlite_master WHERE type = 'table' AND name = 'item_tags'`); got != 1 {
				t.Fatalf("item_tags table missing after retry (count=%d)", got)
			}
			if err := conn.QueryRowContext(ctx, `SELECT title FROM items WHERE id = 'i1'`).Scan(&title); err != nil {
				t.Fatalf("query item title after retry: %v", err)
			}
			if title != "Updated" {
				t.Fatalf("item title after retry = %q, want %q", title, "Updated")
			}
		})
	}
}

func assertForeignKeysEnabled(t *testing.T, ctx context.Context, conn *sql.DB) {
	t.Helper()
	if got := queryScalarInt(t, ctx, conn, `PRAGMA foreign_keys`); got != 1 {
		t.Fatalf("PRAGMA foreign_keys = %d, want 1", got)
	}
}

func TestMigration007AudiobookshelfInventory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pre007.db")
	raw, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = raw.Close() })
	if _, err := raw.Exec(`CREATE TABLE schema_migrations(name TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if name := entry.Name(); name < "007" {
			script, err := migrationsFS.ReadFile("migrations/" + name)
			if err != nil {
				t.Fatal(err)
			}
			if err := applyMigration(ctx, raw, name, script); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := raw.Exec(`
		INSERT INTO users(id,email,display_name,password_hash,role,created_at,updated_at) VALUES
			('u1','a@example.test','A','h','admin',1,1),
			('u2','b@example.test','B','h','member',1,1);
		INSERT INTO works(id,title,sort_title,normalized_key,created_at,updated_at) VALUES
			('w1','Dune','dune','dune',1,1),
			('w2','Foundation','foundation','foundation',1,1);
		INSERT INTO copies(id,work_id,format,quantity,owner_user_id,notes,source,created_at,updated_at) VALUES
			('c_manual','w1','hardcover',1,'u1','shelf','manual',1,1),
			('c_manual_abs','w1','audiobook',1,'u1','manual audio','audiobookshelf',2,2);
		INSERT INTO read_runs(id,user_id,work_id,format,status,source,source_key,created_at) VALUES
			('r1','u1','w1','audiobook','finished','audiobookshelf','k1',3);
		INSERT INTO audiobookshelf_connections(user_id,server_url,encrypted_token,created_at,updated_at) VALUES
			('u1','https://abs1.example',X'0102',1,1),
			('u2','https://abs1.example',X'0304',1,1);
	`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	conn, err := Open(path)
	if err != nil {
		t.Fatalf("open upgraded db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	// Manual copies and runs survive upgrade with empty audiobookshelf_url.
	if got := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM copies WHERE id IN ('c_manual','c_manual_abs') AND audiobookshelf_url = ''`); got != 2 {
		t.Fatalf("preserved manual copies = %d, want 2", got)
	}
	if got := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM read_runs WHERE id = 'r1'`); got != 1 {
		t.Fatalf("preserved read_runs = %d, want 1", got)
	}

	// Managed copies enforce unique non-empty audiobookshelf_url while manual empty URLs remain unrestricted.
	if _, err := conn.ExecContext(ctx, `
		INSERT INTO copies(id,work_id,format,quantity,owner_user_id,source,audiobookshelf_url,created_at,updated_at) VALUES
			('c_shared','w1','audiobook',1,NULL,'audiobookshelf','https://abs1.example/item/1',10,10),
			('c_u1_only','w2','audiobook',1,NULL,'audiobookshelf','https://abs1.example/item/2',11,11);
		INSERT INTO audiobookshelf_copy_observations(user_id,copy_id) VALUES
			('u1','c_shared'),('u2','c_shared'),('u1','c_u1_only');
	`); err != nil {
		t.Fatalf("seed managed copies: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `
		INSERT INTO copies(id,work_id,format,quantity,source,audiobookshelf_url,created_at,updated_at)
		VALUES ('c_dup','w1','audiobook',1,'audiobookshelf','https://abs1.example/item/1',12,12)
	`); err == nil {
		t.Fatal("duplicate audiobookshelf_url was accepted")
	}
	if _, err := conn.ExecContext(ctx, `
		INSERT INTO audiobookshelf_copy_observations(user_id,copy_id) VALUES ('unlinked','c_shared')
	`); err == nil {
		t.Fatal("observation for unlinked user was accepted")
	}

	// Same-server token rotation (UPSERT keeping server_url identical) preserves observations and copies.
	if _, err := conn.ExecContext(ctx, `
		INSERT INTO audiobookshelf_connections(user_id,server_url,encrypted_token,last_sync_at,last_error,created_at,updated_at)
		VALUES ('u1','https://abs1.example',X'0909',NULL,'',1,20)
		ON CONFLICT(user_id) DO UPDATE SET
			server_url = excluded.server_url,
			encrypted_token = excluded.encrypted_token,
			last_sync_at = NULL,
			last_error = '',
			updated_at = excluded.updated_at
	`); err != nil {
		t.Fatalf("same-server token rotation: %v", err)
	}
	if got := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM audiobookshelf_copy_observations WHERE user_id = 'u1'`); got != 2 {
		t.Fatalf("u1 observations after same-server token rotation = %d, want 2", got)
	}
	if got := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM copies WHERE id IN ('c_shared','c_u1_only')`); got != 2 {
		t.Fatalf("managed copies after token rotation = %d, want 2", got)
	}

	// Changing canonical server_url retires u1's claims: c_u1_only is pruned, c_shared stays for u2.
	if _, err := conn.ExecContext(ctx, `
		INSERT INTO audiobookshelf_connections(user_id,server_url,encrypted_token,last_sync_at,last_error,created_at,updated_at)
		VALUES ('u1','https://abs2.example',X'0808',NULL,'',1,30)
		ON CONFLICT(user_id) DO UPDATE SET
			server_url = excluded.server_url,
			encrypted_token = excluded.encrypted_token,
			last_sync_at = NULL,
			last_error = '',
			updated_at = excluded.updated_at
	`); err != nil {
		t.Fatalf("server switch: %v", err)
	}
	if got := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM audiobookshelf_copy_observations WHERE user_id = 'u1'`); got != 0 {
		t.Fatalf("u1 observations after server switch = %d, want 0", got)
	}
	if got := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM copies WHERE id = 'c_u1_only'`); got != 0 {
		t.Fatalf("c_u1_only survived server switch")
	}
	if got := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM copies WHERE id = 'c_shared'`); got != 1 {
		t.Fatalf("c_shared should remain for u2")
	}

	// User deletion cascades through audiobookshelf_connections -> observations -> prunes last-claim managed copy.
	if _, err := conn.ExecContext(ctx, `DELETE FROM users WHERE id = 'u2'`); err != nil {
		t.Fatalf("delete u2: %v", err)
	}
	if got := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM copies WHERE id = 'c_shared'`); got != 0 {
		t.Fatalf("c_shared survived u2 cascade delete")
	}
	// Works, manual copies (including source='audiobookshelf'), and read_runs survive.
	if got := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM works WHERE id IN ('w1','w2')`); got != 2 {
		t.Fatalf("works after pruning = %d, want 2", got)
	}
	if got := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM copies WHERE id IN ('c_manual','c_manual_abs')`); got != 2 {
		t.Fatalf("manual copies after pruning = %d, want 2", got)
	}
	if got := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM read_runs WHERE id = 'r1'`); got != 1 {
		t.Fatalf("read_runs after pruning = %d, want 1", got)
	}

	// Deleting a work with an observed managed copy cascades cleanly.
	if _, err := conn.ExecContext(ctx, `
		INSERT INTO copies(id,work_id,format,quantity,owner_user_id,source,audiobookshelf_url,created_at,updated_at)
		VALUES ('c_abs2','w2','audiobook',1,NULL,'audiobookshelf','https://abs2.example/item/9',40,40);
		INSERT INTO audiobookshelf_copy_observations(user_id,copy_id) VALUES ('u1','c_abs2');
		DELETE FROM works WHERE id = 'w2';
	`); err != nil {
		t.Fatalf("work cascade delete: %v", err)
	}
	if got := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM audiobookshelf_copy_observations`); got != 0 {
		t.Fatalf("observations after work delete = %d, want 0", got)
	}

	rows, err := conn.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() || rows.Err() != nil {
		t.Fatalf("foreign key violation: %v", rows.Err())
	}
}

func queryScalarInt(t *testing.T, ctx context.Context, conn *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := conn.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func TestMigration010EnrichmentTarget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pre010.db")
	raw, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = raw.Close() })
	if _, err := raw.Exec(`CREATE TABLE schema_migrations(name TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if name := entry.Name(); name < "010" {
			script, err := migrationsFS.ReadFile("migrations/" + name)
			if err != nil {
				t.Fatal(err)
			}
			if err := applyMigration(ctx, raw, name, script); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := raw.Exec(`
		INSERT INTO works(id,title,sort_title,normalized_key,enrichment_status,enrichment_generation,enrichment_attempts,enrichment_next_at,created_at,updated_at)
			VALUES ('w1','Dune','dune','dune','failed',4,2,99,1,1);
		INSERT INTO editions(id,work_id,isbn13,created_at) VALUES ('e1','w1','9780441172719',1);
	`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	conn, err := Open(path)
	if err != nil {
		t.Fatalf("open upgraded db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if got := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM works w JOIN editions e ON e.work_id = w.id
		WHERE w.id = 'w1' AND w.enrichment_status = 'failed' AND w.enrichment_generation = 4 AND w.enrichment_attempts = 2
		AND w.enrichment_next_at = 99 AND w.enrichment_edition_id = '' AND e.isbn13 = '9780441172719'`); got != 1 {
		t.Fatal("legacy work/edition not preserved with empty enrichment target")
	}
}

func TestMigration012PersonalReflection(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "pre012.db")
	conn, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err = conn.Exec("CREATE TABLE schema_migrations(name TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, "012_") {
			break
		}
		raw, err := migrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if err = applyMigration(ctx, conn, name, raw); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = conn.Exec(`
 INSERT INTO users(id,email,display_name,password_hash,role,created_at,updated_at) VALUES('u','u@test','U','hash','admin',0,0);
 INSERT INTO works(id,title,sort_title,normalized_key,created_at,updated_at) VALUES
 ('a','A','a','a',0,0),('b','B','b','b',0,0),('c','C','c','c',0,0),('d','D','d','d',0,0);
 INSERT INTO user_books(user_id,work_id,review,private_notes,moods_json,pace,updated_at) VALUES
 ('u','a','review','notes','[" SAD ","Dark","sad","Hopeful","Funny","Custom"]','Custom Pace',0),
 ('u','b','only review','','[]',' MEDIUM ',0),
 ('u','c','','only notes','[]','',0),
 ('u','d','same','same','[]','',0);`); err != nil {
		t.Fatal(err)
	}
	if err = conn.Close(); err != nil {
		t.Fatal(err)
	}
	conn, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	for _, tc := range []struct {
		id, reflection, moods, pace, overflow, overflowPace string
		locked                                              bool
	}{
		{"a", "review\n\nnotes", `["sad","dark","hopeful"]`, "", `["Funny","Custom"]`, "Custom Pace", true},
		{"b", "only review", "[]", "medium", "", "", true},
		{"c", "only notes", "", "", "", "", false},
		{"d", "same", "", "", "", "", false},
	} {
		var reflection, moods, pace, overflow, overflowPace string
		var locked bool
		err = conn.QueryRow(`SELECT reflection,coalesce(json_extract(impression_json,'$.moods'),''),coalesce(json_extract(impression_json,'$.pace'),''),coalesce(json_extract(impression_overflow_json,'$.moods'),''),coalesce(json_extract(impression_overflow_json,'$.pace'),''),impression_locked FROM user_books WHERE work_id=?`, tc.id).Scan(&reflection, &moods, &pace, &overflow, &overflowPace, &locked)
		if err != nil || reflection != tc.reflection || moods != tc.moods || pace != tc.pace || overflow != tc.overflow || overflowPace != tc.overflowPace || locked != tc.locked {
			t.Fatalf("%s: %q %q %q %q %q %v: %v", tc.id, reflection, moods, pace, overflow, overflowPace, locked, err)
		}
	}
	rows, err := conn.Query("PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() {
		t.Fatal("foreign key violation after migration")
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestOpenCreatesPrivateDir(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "data")
	conn, err := Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("dir mode: %v %v", info, err)
	}
}

func TestSQLiteDSNLeadingSlashes(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/var/lib/onshelf/onshelf.db", "//srv/onshelf/onshelf.db"} {
		dsn := sqliteDSN(path)
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatalf("parse sqliteDSN(%q) = %q: %v", path, dsn, err)
		}
		if u.Path != path {
			t.Fatalf("sqliteDSN(%q) = %q, URI path %q, want %q", path, dsn, u.Path, path)
		}
	}
	if dsn := sqliteDSN("//srv/onshelf/onshelf.db"); !strings.HasPrefix(dsn, "file:////srv/") {
		t.Fatalf("leading double slash dropped from DSN: %q", dsn)
	}
}

func TestOpenURISpecialPath(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "shelf ?#%", "onshelf#1?%.db")
	conn, err := Open(dbPath)
	if err != nil {
		t.Fatalf("open special path %q: %v", dbPath, err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	if _, err := conn.Exec(`CREATE TABLE probe (id INTEGER)`); err != nil {
		t.Fatalf("write probe: %v", err)
	}
	for _, p := range []string{dbPath, dbPath + "-wal"} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected %q on disk: %v", p, err)
		}
	}

	var mode string
	var foreignKeys, busyTimeout int
	if err := conn.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal_mode = %q (err=%v), want wal", mode, err)
	}
	if err := conn.QueryRow(`PRAGMA foreign_keys`).Scan(&foreignKeys); err != nil || foreignKeys != 1 {
		t.Fatalf("foreign_keys = %d (err=%v), want 1", foreignKeys, err)
	}
	if err := conn.QueryRow(`PRAGMA busy_timeout`).Scan(&busyTimeout); err != nil || busyTimeout != 5000 {
		t.Fatalf("busy_timeout = %d (err=%v), want 5000", busyTimeout, err)
	}
}

func TestOpenStartupFailures(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("regular file"), 0o600); err != nil {
		t.Fatal(err)
	}
	dirAsDB := filepath.Join(dir, "dir-as-db")
	if err := os.Mkdir(dirAsDB, 0o700); err != nil {
		t.Fatal(err)
	}
	garbage := filepath.Join(dir, "garbage.db")
	if err := os.WriteFile(garbage, []byte(strings.Repeat("not sqlite ", 512)), 0o600); err != nil {
		t.Fatal(err)
	}
	incompatible := filepath.Join(dir, "incompatible.db")
	raw, err := sql.Open("sqlite", sqliteDSN(incompatible))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE schema_migrations (name TEXT PRIMARY KEY)`); err != nil {
		_ = raw.Close()
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, path, wantErr string
	}{
		{"parent is a regular file", filepath.Join(blocker, "onshelf.db"), "create db dir:"},
		{"path is a directory", dirAsDB, "ping sqlite:"},
		{"non-sqlite bytes", garbage, "ping sqlite:"},
		{"incompatible migration ledger", incompatible, "record migration 001_initial.sql:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, err := Open(tc.path)
			if err == nil {
				_ = conn.Close()
				t.Fatalf("Open(%q) succeeded, want error containing %q", tc.path, tc.wantErr)
			}
			if conn != nil {
				t.Fatalf("Open(%q) returned non-nil handle with error %v", tc.path, err)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Open(%q) error = %v, want substring %q", tc.path, err, tc.wantErr)
			}
		})
	}
}
