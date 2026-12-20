package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
)

func TestImportFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	as := auth.NewStore(conn)
	user, err := as.CreateUser(context.Background(), "test@example.test", "Test", "password123", "admin")
	if err != nil {
		t.Fatal(err)
	}
	store := library.NewStore(conn, dir)
	path := filepath.Join(dir, "books.csv")
	if err := os.WriteFile(path, []byte("Title,Author,Exclusive Shelf\nBook,Writer,read\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := importFile(context.Background(), "goodreads", as, store, user.Email, path, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"works_created": 1`) {
		t.Fatal(out.String())
	}
	if err := os.WriteFile(path, []byte("Title,Authors\nAnother,Writer\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := importFile(context.Background(), "storygraph", as, store, user.Email, path, &out); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ kind, email, path string }{{"invalid", user.Email, path}, {"goodreads", "missing@example.test", path}, {"goodreads", user.Email, path + "missing"}} {
		if err := importFile(context.Background(), tc.kind, as, store, tc.email, tc.path, &out); err == nil {
			t.Fatalf("expected error: %+v", tc)
		}
	}
}
