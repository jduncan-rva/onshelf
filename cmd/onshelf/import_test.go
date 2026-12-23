package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/importer"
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

func TestImportISBNFile(t *testing.T) {
	t.Parallel()
	as, store, user := newCLITestStores(t)
	path := filepath.Join(t.TempDir(), "isbns.csv")
	if err := os.WriteFile(path, []byte("\xEF\xBB\xBFISBN,=\"9780441172719\",not-an-isbn\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := importISBNFile(context.Background(), as, store, user.Email, "", path, &out); err != nil {
		t.Fatal(err)
	}
	var sum importer.ISBNSummary
	if err := json.Unmarshal(out.Bytes(), &sum); err != nil {
		t.Fatalf("decode output %q: %v", out.String(), err)
	}
	if sum.Added != 1 || sum.Matched != 0 || !reflect.DeepEqual(sum.Invalid, []string{"ISBN", "not-an-isbn"}) {
		t.Fatalf("first summary = %+v", sum)
	}

	out.Reset()
	if err := importISBNFile(context.Background(), as, store, user.Email, "hardcover", path, &out); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out.Bytes(), &sum); err != nil {
		t.Fatalf("decode retry %q: %v", out.String(), err)
	}
	if sum.Added != 0 || sum.Matched != 1 || !reflect.DeepEqual(sum.Invalid, []string{"ISBN", "not-an-isbn"}) {
		t.Fatalf("retry summary = %+v", sum)
	}

	if err := importISBNFile(context.Background(), as, store, user.Email, "ebook", path, &out); !errors.Is(err, importer.ErrInvalidFormat) {
		t.Fatalf("invalid format err=%v, want ErrInvalidFormat", err)
	}
	for _, tc := range []struct{ email, path string }{{"missing@example.test", path}, {user.Email, path + "missing"}} {
		if err := importISBNFile(context.Background(), as, store, tc.email, "paperback", tc.path, &out); err == nil {
			t.Fatalf("expected error: %+v", tc)
		}
	}
}

func TestImportISBNFileMemberTopUp(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	as, store, admin := newCLITestStores(t)
	member, err := as.CreateUser(ctx, "member@example.test", "Member", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	work, err := store.CreateWork(ctx, admin.ID, library.CreateWorkInput{Title: "Dune", ISBN: "9780441172719", Owned: true, Format: "hardcover"})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "isbns.txt")
	if err := os.WriteFile(path, []byte("9780441172719\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		var out bytes.Buffer
		if err := importISBNFile(ctx, as, store, member.Email, "paperback", path, &out); err != nil {
			t.Fatal(err)
		}
		var sum importer.ISBNSummary
		if err := json.Unmarshal(out.Bytes(), &sum); err != nil || sum.Added != 1-i || sum.Matched != i {
			t.Fatalf("member import %d %+v %v", i, sum, err)
		}
	}
	got, err := store.GetWork(ctx, member.ID, work.ID)
	if err != nil || len(got.Copies) != 1 || got.Copies[0].OwnerUserID != member.ID || got.Copies[0].Format != "paperback" || got.UserBook.Status != "tbr" {
		t.Fatalf("member detail %+v %v", got, err)
	}
	got, err = store.GetWork(ctx, admin.ID, work.ID)
	if err != nil || len(got.Copies) != 1 || got.Copies[0].OwnerUserID != admin.ID || got.Copies[0].Format != "hardcover" {
		t.Fatalf("admin detail %+v %v", got, err)
	}
}
