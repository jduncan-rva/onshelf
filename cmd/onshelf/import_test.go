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

// newCLITestStores opens a file-backed database with one user and returns the stores.
func newCLITestStores(t *testing.T) (*auth.Store, *library.Store, *auth.User) {
	t.Helper()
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
	return as, library.NewStore(conn, dir), user
}

func TestImportHandlerLookup(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"storygraph", "goodreads"} {
		if importHandler(kind) == nil {
			t.Fatalf("kind %q: expected handler", kind)
		}
	}
	for _, kind := range []string{"", "json", "Goodreads"} {
		if importHandler(kind) != nil {
			t.Fatalf("kind %q: expected no handler", kind)
		}
	}
}

func TestImportFile(t *testing.T) {
	t.Parallel()
	as, store, user := newCLITestStores(t)
	path := filepath.Join(t.TempDir(), "books.csv")
	if err := os.WriteFile(path, []byte("Title,Author,Exclusive Shelf\nBook,Writer,read\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := importFile(context.Background(), importHandler("goodreads"), as, store, user.Email, path, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"works_created": 1`) {
		t.Fatal(out.String())
	}
	if err := os.WriteFile(path, []byte("Title,Authors\nAnother,Writer\n"), 0600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := importFile(context.Background(), importHandler("storygraph"), as, store, user.Email, path, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"works_created": 1`) {
		t.Fatal(out.String())
	}
	for _, tc := range []struct{ email, path string }{{"missing@example.test", path}, {user.Email, path + "missing"}} {
		if err := importFile(context.Background(), importHandler("goodreads"), as, store, tc.email, tc.path, &out); err == nil {
			t.Fatalf("expected error: %+v", tc)
		}
	}
}
