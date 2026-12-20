package db

import (
	"context"
	"database/sql"
	"path/filepath"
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
