package library

import (
	"context"
	"errors"
	"net/netip"
	"path/filepath"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
)

func TestPublicCoverAddr(t *testing.T) {
	t.Parallel()
	for addr, want := range map[string]bool{
		"93.184.216.34":          true,
		"2606:4700::1":           true,
		"127.0.0.1":              false,
		"::1":                    false,
		"10.0.0.1":               false,
		"172.16.5.4":             false,
		"192.168.0.1":            false,
		"169.254.169.254":        false,
		"fe80::1":                false,
		"fd00::1":                false,
		"0.0.0.0":                false,
		"::":                     false,
		"224.0.0.1":              false,
		"ff02::1":                false,
		"100.64.0.1":             false,
		"100.127.255.254":        false,
		"255.255.255.255":        false,
		"::ffff:127.0.0.1":       false,
		"::ffff:169.254.169.254": false,
		"64:ff9b::7f00:1":        false,
		"64:ff9b:1::7f00:1":      false,
		"2002:7f00:1::":          false,
	} {
		if got := PublicCoverAddr(netip.MustParseAddr(addr)); got != want {
			t.Errorf("PublicCoverAddr(%s) = %v, want %v", addr, got, want)
		}
	}
}

func TestCreateWorkRejectsDisallowedCoverSourceURL(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	user, err := auth.NewStore(conn).SetupAdmin(ctx, "reader@example.test", "Reader", "password123")
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(conn, filepath.Join(dir, "covers"))
	for _, u := range []string{
		"file:///etc/passwd",
		"javascript:alert(1)",
		"ftp://example.com/c.jpg",
		"http://localhost:8080/c.jpg",
		"http://LOCALHOST./c.jpg",
		"http://api.localhost/c.jpg",
		"http://127.0.0.1/c.jpg",
		"http://[::ffff:10.0.0.1]/c.jpg",
		"http://169.254.169.254/latest",
		"http://100.64.1.1/c.jpg",
		"https://user:pass@example.com/c.jpg",
		"https:///c.jpg",
	} {
		if _, err := store.CreateWork(ctx, user.ID, CreateWorkInput{Title: "T", CoverSourceURL: u}); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: err = %v, want ErrInvalidInput", u, err)
		}
	}
	w, err := store.CreateWork(ctx, user.ID, CreateWorkInput{Title: "Dune", CoverSourceURL: "https://covers.openlibrary.org/b/id/1-L.jpg"})
	if err != nil {
		t.Fatalf("legitimate cover URL rejected: %v", err)
	}
	var stored string
	if err := conn.QueryRowContext(ctx, `SELECT cover_source_url FROM works WHERE id = ?`, w.ID).Scan(&stored); err != nil || stored != "https://covers.openlibrary.org/b/id/1-L.jpg" {
		t.Fatalf("stored=%q err=%v", stored, err)
	}
}
