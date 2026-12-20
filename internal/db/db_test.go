package db

import (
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
