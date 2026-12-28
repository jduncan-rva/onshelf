package importer

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
)

func isbnFixture(t *testing.T) (*auth.Store, *library.Store, *auth.User, *auth.User) {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	as := auth.NewStore(conn)
	admin, err := as.CreateUser(context.Background(), "admin@example.test", "Admin", "password123", "admin")
	if err != nil {
		t.Fatal(err)
	}
	member, err := as.CreateUser(context.Background(), "member@example.test", "Member", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	return as, library.NewStore(conn, dir), admin, member
}

func TestNormalizeISBNImportFormat(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw, want string
		wantErr   bool
	}{
		{"", "paperback", false},
		{"   ", "paperback", false},
		{"paperback", "paperback", false},
		{"HARDCOVER", "hardcover", false},
		{"ebook", "", true},
		{"audiobook", "", true},
		{"unknown", "", true},
	} {
		got, err := NormalizeISBNImportFormat(tc.raw)
		if tc.wantErr {
			if !errors.Is(err, ErrInvalidFormat) {
				t.Fatalf("format %q: err=%v, want ErrInvalidFormat", tc.raw, err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Fatalf("format %q: got=%q err=%v, want %q", tc.raw, got, err, tc.want)
		}
	}
}

func TestISBNListStreamParsing(t *testing.T) {
	t.Parallel()
	raw := append([]byte{0xEF, 0xBB, 0xBF}, []byte("\"ISBN\";\"Title\"\r\n=\"978-0-441-17271-9\", 0441172717\n'9780553293357'  \"\" =\"\" ISBN\tnot-an-isbn; bad\nbad\n")...)
	valid, invalid, omitted, err := parseISBNListStream(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	wantValid := []string{"9780441172719", "9780553293357"}
	wantInvalid := []string{"ISBN", "Title", "not-an-isbn", "bad"}
	if !reflect.DeepEqual(valid, wantValid) {
		t.Fatalf("valid = %v, want %v", valid, wantValid)
	}
	if !reflect.DeepEqual(invalid, wantInvalid) || omitted != 0 {
		t.Fatalf("invalid = %v omitted=%d, want %v", invalid, omitted, wantInvalid)
	}

	validEmpty, invalidEmpty, _, err := parseISBNListStream(strings.NewReader("  ,;\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(validEmpty) != 0 || invalidEmpty == nil || len(invalidEmpty) != 0 {
		t.Fatalf("empty input: valid=%v invalid=%#v", validEmpty, invalidEmpty)
	}

	if _, _, _, err := parseISBNListStream(strings.NewReader(strings.Repeat("x ", MaxISBNTokens+1))); !errors.Is(err, ErrTooManyISBNs) {
		t.Fatalf("token overflow err=%v, want ErrTooManyISBNs", err)
	}
}

func TestImportISBNsIdempotencyAndWorkLevel(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, store, admin, member := isbnFixture(t)

	// Invalid format fails before reading or writing.
	if _, err := ImportISBNs(ctx, store, admin.ID, "ebook", strings.NewReader("9780441172719\n")); !errors.Is(err, ErrInvalidFormat) {
		t.Fatalf("invalid format err=%v, want ErrInvalidFormat", err)
	}

	// Oversized payload is rejected.
	if _, err := ImportISBNs(ctx, store, admin.ID, "paperback", strings.NewReader(strings.Repeat("\n", MaxCSVBytes+1))); !errors.Is(err, ErrCSVTooLarge) {
		t.Fatalf("oversize err=%v, want ErrCSVTooLarge", err)
	}

	// Seed an existing hardcover work owned by the household and a personal-TBR-only work with zero copies.
	hc, err := store.CreateWork(ctx, admin.ID, library.CreateWorkInput{
		Title: "Dune", Authors: []string{"Frank Herbert"}, ISBN: "9780441172719", Format: "hardcover", Owned: true, Status: "read",
	})
	if err != nil {
		t.Fatal(err)
	}
	tbr, err := store.CreateWork(ctx, member.ID, library.CreateWorkInput{
		Title: "Foundation", Authors: []string{"Isaac Asimov"}, ISBN: "9780553293357", Format: "paperback", Owned: false, Status: "tbr",
	})
	if err != nil {
		t.Fatal(err)
	}
	note := "Keep private"
	if _, err := store.UpsertUserState(ctx, member.ID, tbr.ID, library.UserStateInput{Reflection: &note}); err != nil {
		t.Fatal(err)
	}

	// Import mixes: existing hardcover (matched), zero-copy TBR (added), brand-new ISBN (added), header & invalid tokens.
	input := "\xEF\xBB\xBFISBN,=\"9780441172719\", 0553293354; \"978-0-316-76948-8\" nope\n"
	sum, err := ImportISBNs(ctx, store, admin.ID, "paperback", strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	if sum.Added != 2 || sum.Matched != 1 || !reflect.DeepEqual(sum.Invalid, []string{"ISBN", "nope"}) || len(sum.Errors) != 0 || !sum.EnrichmentPending {
		t.Fatalf("first import summary = %+v", sum)
	}

	// Existing hardcover is not duplicated under paperback.
	hcAfter, err := store.GetWork(ctx, admin.ID, hc.ID)
	if err != nil || len(hcAfter.Copies) != 1 || hcAfter.Copies[0].Format != "hardcover" || hcAfter.Title != "Dune" {
		t.Fatalf("hardcover altered: %+v err=%v", hcAfter, err)
	}

	// The admin gained a copy without touching the member’s reading state or inventory.
	tbrAfter, err := store.GetWork(ctx, member.ID, tbr.ID)
	if err != nil || len(tbrAfter.Copies) != 0 {
		t.Fatalf("tbr copies = %+v err=%v", tbrAfter, err)
	}
	if tbrAfter.UserBook.Status != "tbr" || tbrAfter.UserBook.Reflection != note {
		t.Fatalf("member state changed: %+v", tbrAfter.UserBook)
	}
	tbrAdmin, err := store.GetWork(ctx, admin.ID, tbr.ID)
	// The new print copy puts the admin's unset status on TBR without other personal fields.
	if err != nil || tbrAdmin.UserBook.Status != "tbr" || tbrAdmin.UserBook.Reflection != "" || len(tbrAdmin.Copies) != 1 || tbrAdmin.Copies[0].OwnerUserID != admin.ID || tbrAdmin.Copies[0].Source != "isbn_import" {
		t.Fatalf("admin acquisition state for existing work: %+v err=%v", tbrAdmin.UserBook, err)
	}
	dnf := "dnf"
	if _, err := store.UpsertUserState(ctx, member.ID, hc.ID, library.UserStateInput{Status: &dnf}); err != nil {
		t.Fatal(err)
	}

	memberSum, err := ImportISBNs(ctx, store, member.ID, "paperback", strings.NewReader("9780553293357\n9780441172719"))
	if err != nil || memberSum.Added != 2 || memberSum.Matched != 0 {
		t.Fatalf("member import %+v %v", memberSum, err)
	}
	tbrAfter, err = store.GetWork(ctx, member.ID, tbr.ID)
	if err != nil || tbrAfter.OwnedCopies != 1 || tbrAfter.UserStatus != "tbr" || tbrAfter.UserBook.Reflection != note {
		t.Fatalf("member detail %+v %v", tbrAfter, err)
	}
	if duneMember, err := store.GetWork(ctx, member.ID, hc.ID); err != nil || duneMember.OwnedCopies != 1 || duneMember.UserStatus != "dnf" {
		t.Fatalf("member active status not preserved: %+v %v", duneMember, err)
	}
	// New bare ISBN created a work with placeholder title, 1 copy, pending enrichment, and an acquisition TBR.
	newWorks, total, err := store.ListWorks(ctx, admin.ID, library.ListFilter{Query: "9780316769488"})
	if err != nil || total != 1 {
		t.Fatalf("lookup new work total=%d err=%v", total, err)
	}
	nw, err := store.GetWork(ctx, admin.ID, newWorks[0].ID)
	if err != nil || nw.Title != library.ISBNPlaceholderTitle("9780316769488") || nw.EnrichmentStatus != "pending" {
		t.Fatalf("new work = %+v err=%v", nw, err)
	}
	if len(nw.Copies) != 1 || nw.Copies[0].Format != "paperback" || nw.UserBook.Status != "tbr" {
		t.Fatalf("new work copies/state = %+v %+v", nw.Copies, nw.UserBook)
	}

	// Second run with hardcover is strictly idempotent: all matched, no duplicates.
	again, err := ImportISBNs(ctx, store, admin.ID, "hardcover", strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	if again.Added != 0 || again.Matched != 3 || !reflect.DeepEqual(again.Invalid, []string{"ISBN", "nope"}) {
		t.Fatalf("second import summary = %+v", again)
	}
	_, allTotal, err := store.ListWorks(ctx, admin.ID, library.ListFilter{})
	if err != nil || allTotal != 3 {
		t.Fatalf("total works = %d err=%v, want 3", allTotal, err)
	}
}

func TestImportISBNsFailureBranches(t *testing.T) {
	t.Parallel()
	const (
		existingISBN = "9780441172719"
		failingISBN  = "9780553293357"
		otherISBN    = "9780316769488"
	)
	input := existingISBN + "\n" + failingISBN + "\n" + otherISBN + "\n"

	t.Run("commit_work_failure", func(t *testing.T) {
		t.Parallel()
		conn, store, userID := importFixture(t)
		ctx := context.Background()
		exec := func(q string) {
			t.Helper()
			if _, err := conn.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
		existing, err := store.CommitWork(ctx, "", library.CreateWorkInput{
			Title: "Dune", Authors: []string{"Frank Herbert"}, ISBN: existingISBN, Format: "hardcover",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := store.EnsureOwnedCopies(ctx, userID, existing.WorkID, 1, library.CopyInput{
			EditionID: existing.EditionID, Format: "hardcover", Source: "manual",
		}); err != nil {
			t.Fatal(err)
		}
		exec(`CREATE TRIGGER fail_isbn_work BEFORE INSERT ON works WHEN NEW.title = '` + library.ISBNPlaceholderTitle(failingISBN) + `'
		BEGIN SELECT RAISE(ABORT, 'work blocked'); END`)

		sum, err := ImportISBNs(ctx, store, userID, "paperback", strings.NewReader(input))
		if err != nil {
			t.Fatalf("unexpected top-level error: %v", err)
		}
		if sum.Added != 1 || sum.Matched != 1 || len(sum.Errors) != 1 || !strings.HasPrefix(sum.Errors[0], failingISBN+": ") {
			t.Fatalf("summary = %+v", sum)
		}
		if c := counts(t, conn); c[0] != 2 || c[2] != 2 {
			t.Fatalf("counts (works,editions,copies,runs) = %v, want works=2 copies=2", c)
		}
		var userBooks int
		if err := conn.QueryRow(`SELECT COUNT(*) FROM user_books WHERE status = 'tbr'`).Scan(&userBooks); err != nil || userBooks != 2 {
			t.Fatalf("tbr user_books = %d, err=%v, want one per acquired copy", userBooks, err)
		}

		exec(`DROP TRIGGER fail_isbn_work`)
		retry, err := ImportISBNs(ctx, store, userID, "paperback", strings.NewReader(input))
		if err != nil || retry.Added != 1 || retry.Matched != 2 || len(retry.Errors) != 0 {
			t.Fatalf("retry = %+v, err=%v", retry, err)
		}
		if c := counts(t, conn); c[0] != 3 || c[2] != 3 {
			t.Fatalf("retry counts (works,editions,copies,runs) = %v, want works=3 copies=3", c)
		}
		if err := conn.QueryRow(`SELECT COUNT(*) FROM user_books WHERE status = 'tbr'`).Scan(&userBooks); err != nil || userBooks != 3 {
			t.Fatalf("retry tbr user_books = %d, err=%v, want 3", userBooks, err)
		}
	})

	t.Run("ensure_copy_failure", func(t *testing.T) {
		t.Parallel()
		conn, store, userID := importFixture(t)
		ctx := context.Background()
		exec := func(q string) {
			t.Helper()
			if _, err := conn.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
		existing, err := store.CommitWork(ctx, "", library.CreateWorkInput{
			Title: "Dune", Authors: []string{"Frank Herbert"}, ISBN: existingISBN, Format: "hardcover",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := store.EnsureOwnedCopies(ctx, userID, existing.WorkID, 1, library.CopyInput{
			EditionID: existing.EditionID, Format: "hardcover", Source: "manual",
		}); err != nil {
			t.Fatal(err)
		}
		exec(`CREATE TRIGGER fail_isbn_copy BEFORE INSERT ON copies
		WHEN NEW.source = 'isbn_import' AND NEW.edition_id IN (SELECT id FROM editions WHERE isbn13 = '` + failingISBN + `')
		BEGIN SELECT RAISE(ABORT, 'copy blocked'); END`)

		sum, err := ImportISBNs(ctx, store, userID, "paperback", strings.NewReader(input))
		if err != nil {
			t.Fatalf("unexpected top-level error: %v", err)
		}
		if sum.Added != 1 || sum.Matched != 1 || len(sum.Errors) != 1 || !strings.HasPrefix(sum.Errors[0], failingISBN+": ") || !sum.EnrichmentPending {
			t.Fatalf("summary = %+v", sum)
		}
		if c := counts(t, conn); c[0] != 3 || c[2] != 2 {
			t.Fatalf("counts (works,editions,copies,runs) = %v, want works=3 copies=2", c)
		}
		// The failed copy rolled back its TBR default with it.
		var userBooks int
		if err := conn.QueryRow(`SELECT COUNT(*) FROM user_books WHERE status = 'tbr'`).Scan(&userBooks); err != nil || userBooks != 2 {
			t.Fatalf("tbr user_books = %d, err=%v, want 2", userBooks, err)
		}

		exec(`DROP TRIGGER fail_isbn_copy`)
		retry, err := ImportISBNs(ctx, store, userID, "paperback", strings.NewReader(input))
		if err != nil || retry.Added != 1 || retry.Matched != 2 || len(retry.Errors) != 0 {
			t.Fatalf("retry = %+v, err=%v", retry, err)
		}
		if c := counts(t, conn); c[0] != 3 || c[2] != 3 {
			t.Fatalf("retry counts (works,editions,copies,runs) = %v, want works=3 copies=3", c)
		}
		if err := conn.QueryRow(`SELECT COUNT(*) FROM user_books WHERE status = 'tbr'`).Scan(&userBooks); err != nil || userBooks != 3 {
			t.Fatalf("retry tbr user_books = %d, err=%v, want 3", userBooks, err)
		}
	})
}

func TestImportISBNsCanceled(t *testing.T) {
	t.Parallel()
	const totalISBNs = 150
	conn, store, userID := importFixture(t)
	var b strings.Builder
	for i := range totalISBNs {
		b.WriteString(validISBN13(i))
		b.WriteByte('\n')
	}
	input := b.String()

	// Pre-canceled context writes nothing and returns context.Canceled.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if sum, err := ImportISBNs(canceled, store, userID, "paperback", strings.NewReader(input)); !errors.Is(err, context.Canceled) || sum != nil {
		t.Fatalf("pre-canceled import = %+v, err=%v, want nil summary and context.Canceled", sum, err)
	}
	if c := counts(t, conn); c != [4]int{} {
		t.Fatalf("pre-canceled import wrote rows: %v", c)
	}

	// Canceling mid-import keeps already-committed works/copies and stops before remaining ISBNs.
	midCtx, midCancel, stopWatch := cancelAfterCount(t, conn, "copies", 1)
	defer midCancel()
	sum, err := ImportISBNs(midCtx, store, userID, "paperback", strings.NewReader(input))
	stopWatch()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("mid-import cancel err = %v, want context.Canceled", err)
	}
	c := counts(t, conn)
	if sum == nil || sum.Added < 1 || sum.Added >= totalISBNs || sum.Matched != 0 ||
		sum.Added != c[2] || len(sum.Errors) != 0 || !sum.EnrichmentPending {
		t.Fatalf("mid-import cancel summary = %+v, db counts = %v", sum, c)
	}
}
