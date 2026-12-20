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
