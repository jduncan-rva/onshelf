package importer

import (
	"context"
	"database/sql"
	"encoding/csv"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/library"
)

var goodreadsHeaders = []string{"Book Id", "Title", "Author", "Author l-f", "Additional Authors", "ISBN", "ISBN13",
	"My Rating", "Average Rating", "Publisher", "Binding", "Number of Pages", "Year Published", "Original Publication Year",
	"Date Read", "Date Added", "Bookshelves", "Bookshelves with positions", "Exclusive Shelf", "My Review", "Spoiler",
	"Private Notes", "Read Count", "Recommended For", "Recommended By", "Owned Copies", "Original Purchase Date",
	"Original Purchase Location", "Condition", "Condition Description", "BCID"}

// goodreadsCSV renders rows keyed by header name into a BOM-prefixed export.
func goodreadsCSV(t *testing.T, rows ...map[string]string) string {
	t.Helper()
	var b strings.Builder
	b.WriteString("\xEF\xBB\xBF")
	w := csv.NewWriter(&b)
	_ = w.Write(goodreadsHeaders)
	for _, row := range rows {
		record := make([]string, len(goodreadsHeaders))
		for i, h := range goodreadsHeaders {
			record[i] = row[h]
		}
		_ = w.Write(record)
	}
	w.Flush()
	if err := w.Error(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func duneRow(owned string) map[string]string {
	return map[string]string{
		"Title": "Dune", "Author": "Frank Herbert", "Additional Authors": "Brian Herbert, Frank Herbert",
		"ISBN": `="0441172717"`, "ISBN13": `="9780441172719"`, "My Rating": "5", "Publisher": "Ace",
		"Binding": "Hardcover", "Number of Pages": "896", "Year Published": "2005", "Original Publication Year": "1965",
		"Date Read": "2024/03/01", "Date Added": "2023/12/01", "Bookshelves": "sci-fi, read, favorites",
		"Exclusive Shelf": "read", "My Review": "Great<br/>book<br><BR />Yes", "Private Notes": "Signed<br>copy",
		"Read Count": "3", "Owned Copies": owned, "Original Purchase Date": "2020/05/06",
	}
}

func counts(t *testing.T, conn *sql.DB) [4]int {
	t.Helper()
	var c [4]int
	for i, table := range []string{"works", "editions", "copies", "read_runs"} {
		if err := conn.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&c[i]); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func findWork(t *testing.T, store *library.Store, userID, title string) *library.WorkDetail {
	t.Helper()
	works, _, err := store.ListWorks(context.Background(), userID, library.ListFilter{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range works {
		if w.Title == title {
			detail, err := store.GetWork(context.Background(), userID, w.ID)
			if err != nil {
				t.Fatal(err)
			}
			return detail
		}
	}
	t.Fatalf("work %q not found", title)
	return nil
}

func TestGoodreadsImport(t *testing.T) {
	t.Parallel()
	conn, store, userID := importFixture(t)
	ctx := context.Background()
	data := goodreadsCSV(t,
		duneRow("2"),
		map[string]string{"Title": "Fallback", "Author": "Writer", "ISBN": `="0306406152"`, "ISBN13": `=""`,
			"My Rating": "0", "Bookshelves": "to-read", "Exclusive Shelf": "to-read", "Read Count": "0"},
		map[string]string{"Title": "Abandoned", "Author": "Writer", "Binding": "Kindle Edition", "Year Published": "2010",
			"Bookshelves": "Did Not Finish", "Exclusive Shelf": "currently-reading", "Read Count": "1"},
		map[string]string{"Title": "Custom DNF", "Author": "Writer", "Bookshelves": "abandoned", "Exclusive Shelf": "DNF"},
		map[string]string{"Title": "Reading Now", "Author": "Writer", "Exclusive Shelf": "currently-reading"},
		map[string]string{"Title": "Huge", "Author": "Writer", "Exclusive Shelf": "read", "Read Count": "1000000"},
	)
	sum, err := ImportGoodreadsCSV(ctx, store, userID, strings.NewReader(data))
	if err != nil || sum.RowsProcessed != 6 || sum.WorksCreated != 6 || sum.CopiesAdded != 1 || sum.ReadRunsAdded != 4 ||
		len(sum.Errors) != 1 || !strings.Contains(sum.Errors[0], "row 7 (Huge) read run: read count 1000000 exceeds limit") {
		t.Fatalf("import = %+v, err=%v", sum, err)
	}

	dune := findWork(t, store, userID, "Dune")
	ed := dune.Editions[0]
	if len(dune.Editions) != 1 || ed.ISBN13 != "9780441172719" || ed.Format != "hardcover" || *ed.PageCount != 896 ||
		ed.Publisher != "Ace" || *ed.PublishedYear != 2005 || *dune.FirstPublishedYear != 1965 || dune.EnrichmentStatus != "pending" {
		t.Fatalf("Dune catalog = %+v editions=%+v", dune.WorkSummary, dune.Editions)
	}
	if len(dune.Authors) != 2 || dune.Authors[1].Name != "Brian Herbert" {
		t.Fatalf("Dune authors = %+v", dune.Authors)
	}
	ub := dune.UserBook
	if ub.Status != "read" || *ub.Rating != 5 || !reflect.DeepEqual(ub.Tags, []string{"sci-fi", "favorites"}) ||
		ub.Review != "Great\nbook\n\nYes" || ub.PrivateNotes != "Signed\ncopy" || ub.DateAdded != "2023-12-01" {
		t.Fatalf("Dune state = %+v", ub)
	}
	var finished []string
	for _, r := range dune.ReadRuns {
		if r.Status != "finished" || r.Source != "goodreads" || r.StartedAt != "" {
			t.Fatalf("Dune run = %+v", r)
		}
		finished = append(finished, r.FinishedAt)
	}
	slices.Sort(finished)
	if strings.Join(finished, ",") != ",,2024-03-01" {
		t.Fatalf("Dune runs finished_at = %q", finished)
	}
	if c := dune.Copies; len(c) != 1 || c[0].Quantity != 2 || c[0].Format != "hardcover" || c[0].AcquiredAt != "2020-05-06" || c[0].Source != "goodreads" || c[0].EditionID != ed.ID {
		t.Fatalf("Dune copies = %+v", c)
	}

	fallback := findWork(t, store, userID, "Fallback")
	if fallback.Editions[0].ISBN10 != "0306406152" || fallback.UserBook.Rating != nil || fallback.UserBook.Status != "tbr" || len(fallback.UserBook.Tags) != 0 {
		t.Fatalf("Fallback = %+v %+v", fallback.Editions, fallback.UserBook)
	}
	abandoned := findWork(t, store, userID, "Abandoned")
	if abandoned.UserBook.Status != "dnf" || len(abandoned.ReadRuns) != 1 || abandoned.ReadRuns[0].Status != "finished" ||
		abandoned.ReadRuns[0].FinishedAt != "" || len(abandoned.Editions) != 1 || abandoned.Editions[0].Format != "ebook" {
		t.Fatalf("Abandoned = %+v runs=%+v editions=%+v", abandoned.UserBook, abandoned.ReadRuns, abandoned.Editions)
	}
	for title, want := range map[string]string{"Custom DNF": "dnf", "Reading Now": "reading", "Huge": "read"} {
		if got := findWork(t, store, userID, title); got.UserBook.Status != want || len(got.ReadRuns) != 0 {
			t.Errorf("%s status=%q runs=%d, want %q and none", title, got.UserBook.Status, len(got.ReadRuns), want)
		}
	}

	// An OnShelf rating survives a CSV zero; an exact repeat adds nothing.
	four := 4.0
	if _, err := store.UpsertUserState(ctx, userID, fallback.ID, library.UserStateInput{Rating: &four}); err != nil {
		t.Fatal(err)
	}
	before := counts(t, conn)
	sum, err = ImportGoodreadsCSV(ctx, store, userID, strings.NewReader(data))
	if err != nil || sum.WorksCreated != 0 || sum.WorksUpdated != 6 || sum.CopiesAdded != 0 || sum.ReadRunsAdded != 0 || len(sum.Errors) != 1 {
		t.Fatalf("repeat = %+v, err=%v", sum, err)
	}
	if after := counts(t, conn); after != before {
		t.Fatalf("repeat changed works/editions/copies/runs %v -> %v", before, after)
	}
	if got := findWork(t, store, userID, "Fallback"); got.UserBook.Rating == nil || *got.UserBook.Rating != 4 {
		t.Fatalf("existing rating overwritten: %+v", got.UserBook)
	}
}

func TestGoodreadsImportHouseholdOwnership(t *testing.T) {
	t.Parallel()
	conn, store, alice := importFixture(t)
	ctx := context.Background()
	bob, err := auth.NewStore(conn).CreateUser(ctx, "bob@example.test", "Bob", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	year := 1999
	manual, err := store.CreateWork(ctx, alice, library.CreateWorkInput{
		Title: "Dune", Authors: []string{"Frank Herbert"}, ISBN: "9780441172719", Owned: true, Format: "paperback",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateWork(ctx, alice, manual.ID, library.UpdateWorkInput{FirstPublishedYear: &year}); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`CREATE TRIGGER fail_copy BEFORE INSERT ON copies WHEN NEW.source = 'goodreads'
	BEGIN SELECT RAISE(ABORT, 'copy blocked'); END`); err != nil {
		t.Fatal(err)
	}
	data := goodreadsCSV(t, duneRow("3"))
	sum, err := ImportGoodreadsCSV(ctx, store, alice, strings.NewReader(data))
	if err != nil || sum.WorksUpdated != 1 || sum.CopiesAdded != 0 || sum.ReadRunsAdded != 3 ||
		len(sum.Errors) != 1 || !strings.HasPrefix(sum.Errors[0], "row 2 (Dune) copy: ") {
		t.Fatalf("blocked copy import = %+v, err=%v", sum, err)
	}
	if _, err := conn.Exec(`DROP TRIGGER fail_copy`); err != nil {
		t.Fatal(err)
	}
	sum, err = ImportGoodreadsCSV(ctx, store, alice, strings.NewReader(data))
	if err != nil || sum.CopiesAdded != 1 || sum.ReadRunsAdded != 0 || len(sum.Errors) != 0 {
		t.Fatalf("retry = %+v, err=%v", sum, err)
	}
	sum, err = ImportGoodreadsCSV(ctx, store, bob.ID, strings.NewReader(goodreadsCSV(t, duneRow("2"))))
	if err != nil || sum.WorksCreated != 0 || sum.CopiesAdded != 0 || sum.ReadRunsAdded != 3 || len(sum.Errors) != 0 {
		t.Fatalf("second user = %+v, err=%v", sum, err)
	}

	detail, err := store.GetWork(ctx, alice, manual.ID)
	if err != nil || *detail.FirstPublishedYear != 1999 || len(detail.Editions) != 1 || detail.Editions[0].Publisher != "Ace" {
		t.Fatalf("catalog = %+v editions=%+v, err=%v", detail.WorkSummary, detail.Editions, err)
	}
	if c := detail.Copies; len(c) != 2 || householdQuantity(c) != 3 || c[0].Source != "manual" || c[0].Quantity != 1 || c[0].Format != "paperback" {
		t.Fatalf("copies = %+v", c)
	}
	if len(detail.ReadRuns) != 3 {
		t.Fatalf("alice runs = %d", len(detail.ReadRuns))
	}
	var bobRuns int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM read_runs WHERE user_id = ?`, bob.ID).Scan(&bobRuns); err != nil || bobRuns != 3 {
		t.Fatalf("bob runs = %d, err=%v", bobRuns, err)
	}
	bobDetail, err := store.GetWork(ctx, bob.ID, manual.ID)
	if err != nil || bobDetail.UserBook.Status != "read" || bobDetail.UserBook.PrivateNotes != "Signed\ncopy" {
		t.Fatalf("bob state = %+v, err=%v", bobDetail.UserBook, err)
	}
}

func TestGoodreadsCSVErrors(t *testing.T) {
	t.Parallel()
	conn, store, userID := importFixture(t)
	ctx := context.Background()
	for _, data := range []string{"", "Title,Author\nDune,Frank Herbert\n", "Title,Authors,Read Status\nDune,Frank,read\n"} {
		if sum, err := ImportGoodreadsCSV(ctx, store, userID, strings.NewReader(data)); err == nil {
			t.Errorf("CSV %q accepted: %+v", data, sum)
		}
	}
	header := strings.Join(goodreadsHeaders, ",") + "\n"
	if sum, err := ImportGoodreadsCSV(ctx, store, userID, strings.NewReader(header+strings.Repeat("\n", MaxCSVBytes))); !errors.Is(err, ErrCSVTooLarge) || sum != nil {
		t.Fatalf("oversized = %+v, err=%v", sum, err)
	}
	if c := counts(t, conn); c != [4]int{} {
		t.Fatalf("rejected CSVs wrote rows: %v", c)
	}
}

func TestGoodreadsHelpers(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]bool{"dnf": true, "Did-Not-Finish": true, "did not finish": true, "didn't finish": true,
		"ABANDONED": true, "d_n_f": true, "read": false, "to-read": false, "": false} {
		if got := isDNFLabel(raw); got != want {
			t.Errorf("isDNFLabel(%q) = %v", raw, got)
		}
	}
	if got := goodreadsISBN(`=""`, `="0306406152"`); got != "9780306406157" {
		t.Errorf("ISBN10 fallback = %q", got)
	}
	if got := goodreadsISBN(`="123"`, ""); got != "" {
		t.Errorf("invalid ISBN = %q", got)
	}
	runs, err := goodreadsRuns("", "2")
	if err != nil || !reflect.DeepEqual(runs, []parsedRun{{status: "finished", ordinal: 1}, {status: "finished", ordinal: 2}}) {
		t.Errorf("undated runs = %+v, err=%v", runs, err)
	}
	runs, err = goodreadsRuns("2024-01-02", "0")
	if err != nil || !reflect.DeepEqual(runs, []parsedRun{{finished: "2024-01-02", status: "finished"}}) {
		t.Errorf("dated run = %+v, err=%v", runs, err)
	}
	for _, raw := range []string{"1000000", "99999999999999999999999999999"} {
		runs, err = goodreadsRuns("2024-01-02", raw)
		if err == nil || !strings.Contains(err.Error(), "read count "+raw+" exceeds limit of 100") {
			t.Errorf("goodreadsRuns(%q) err = %v, want limit error", raw, err)
		}
		if !reflect.DeepEqual(runs, []parsedRun{{finished: "2024-01-02", status: "finished"}}) {
			t.Errorf("goodreadsRuns(%q) runs = %+v, want only dated run", raw, runs)
		}
	}
	runs, err = goodreadsRuns("", "-99999999999999999999999999999")
	if err != nil || len(runs) != 0 {
		t.Errorf("negative overflow runs = %+v, err=%v", runs, err)
	}
}

func TestGoodreadsImportUpNext(t *testing.T) {
	t.Parallel()
	_, store, userID := importFixture(t)
	ctx := context.Background()
	for _, title := range []string{"Later", "Done", "Now", "Quit"} {
		w, err := store.CreateWork(ctx, userID, library.CreateWorkInput{Title: title, Authors: []string{"Writer"}})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.AddToUpNext(ctx, userID, w.ID, nil); err != nil {
			t.Fatal(err)
		}
	}
	data := goodreadsCSV(t,
		map[string]string{"Title": "Later", "Author": "Writer", "Exclusive Shelf": "to-read", "Date Read": "2024/03/01", "Read Count": "2"},
		map[string]string{"Title": "Done", "Author": "Writer", "Exclusive Shelf": "read", "Date Read": "2024/03/01", "Read Count": "1"},
		map[string]string{"Title": "Now", "Author": "Writer", "Exclusive Shelf": "currently-reading", "Date Read": "2024/03/01", "Read Count": "1"},
		map[string]string{"Title": "Quit", "Author": "Writer", "Exclusive Shelf": "DNF", "Date Read": "2024/03/01", "Read Count": "1"},
	)
	if sum, err := ImportGoodreadsCSV(ctx, store, userID, strings.NewReader(data)); err != nil || len(sum.Errors) != 0 {
		t.Fatalf("import = %+v, err=%v", sum, err)
	}
	for title, want := range map[string]bool{"Later": true, "Done": false, "Now": false, "Quit": false} {
		d := findWork(t, store, userID, title)
		if (d.UpNextPosition != nil) != want {
			t.Errorf("%s queued=%v want %v", title, d.UpNextPosition != nil, want)
		}
		if len(d.ReadRuns) == 0 {
			t.Errorf("%s has no runs", title)
		}
	}
}
