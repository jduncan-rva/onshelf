package importer

import (
	"context"
	"database/sql"
	"encoding/csv"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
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

func householdQuantity(copies []library.Copy) int {
	total := 0
	for _, c := range copies {
		total += c.Quantity
	}
	return total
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
		ub.Reflection != "Great\nbook\n\nYes\n\nSigned\ncopy" || ub.DateAdded != "2023-12-01" {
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
	if err != nil || sum.WorksCreated != 0 || sum.CopiesAdded != 1 || sum.ReadRunsAdded != 3 || len(sum.Errors) != 0 {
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
	if err != nil || bobDetail.OwnedCopies != 2 || len(bobDetail.Copies) != 1 || bobDetail.Copies[0].OwnerUserID != bob.ID || bobDetail.UserBook.Status != "read" || bobDetail.UserBook.Reflection != "Great\nbook\n\nYes\n\nSigned\ncopy" {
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

func TestConcurrentImportsHouseholdOwnership(t *testing.T) {
	t.Parallel()
	type importKind int
	const (
		kindGoodreads importKind = iota
		kindStoryGraph
	)
	for _, tc := range []struct {
		name      string
		aliceKind importKind
		bobKind   importKind
		hasManual bool
		grOwned   string
		wantTotal int
		maxRows   int
		wantExact int // if > 0, assert sum(CopiesAdded) == wantExact
	}{
		{name: "goodreads_no_existing", aliceKind: kindGoodreads, bobKind: kindGoodreads, hasManual: false, grOwned: "3", wantTotal: 3, maxRows: 1, wantExact: 2},
		{name: "goodreads_with_manual", aliceKind: kindGoodreads, bobKind: kindGoodreads, hasManual: true, grOwned: "3", wantTotal: 3, maxRows: 2, wantExact: 2},
		{name: "storygraph_no_existing", aliceKind: kindStoryGraph, bobKind: kindStoryGraph, hasManual: false, wantTotal: 1, maxRows: 1, wantExact: 2},
		{name: "goodreads_and_storygraph_no_existing", aliceKind: kindGoodreads, bobKind: kindStoryGraph, hasManual: false, grOwned: "3", wantTotal: 3, maxRows: 2, wantExact: 2},
		{name: "goodreads_and_storygraph_with_manual", aliceKind: kindGoodreads, bobKind: kindStoryGraph, hasManual: true, grOwned: "3", wantTotal: 3, maxRows: 2, wantExact: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			conn, store, alice := importFixture(t)
			ctx := context.Background()
			bob, err := auth.NewStore(conn).CreateUser(ctx, "bob@example.test", "Bob", "password123", "member")
			if err != nil {
				t.Fatal(err)
			}
			var manualID string
			if tc.hasManual {
				manual, err := store.CreateWork(ctx, alice, library.CreateWorkInput{
					Title: "Dune", Authors: []string{"Frank Herbert"}, ISBN: "9780441172719", Owned: true, Format: "paperback",
				})
				if err != nil {
					t.Fatal(err)
				}
				manualID = manual.ID
			}
			grCSV := goodreadsCSV(t, duneRow(tc.grOwned))
			sgCSV := "Title,Authors,ISBN/UID,Format,Read Status,Owned?\nDune,Frank Herbert,9780441172719,hardcover,read,Yes\n"
			runImport := func(userID string, kind importKind) (*Summary, error) {
				if kind == kindGoodreads {
					return ImportGoodreadsCSV(ctx, store, userID, strings.NewReader(grCSV))
				}
				return ImportStoryGraphCSV(ctx, store, userID, strings.NewReader(sgCSV))
			}

			start := make(chan struct{})
			var sums [2]*Summary
			var errs [2]error
			var wg sync.WaitGroup
			for i, job := range []struct {
				userID string
				kind   importKind
			}{{alice, tc.aliceKind}, {bob.ID, tc.bobKind}} {
				wg.Add(1)
				go func(idx int, userID string, kind importKind) {
					defer wg.Done()
					<-start
					sums[idx], errs[idx] = runImport(userID, kind)
				}(i, job.userID, job.kind)
			}
			close(start)
			wg.Wait()

			copiesAdded := 0
			for i := range 2 {
				if errs[i] != nil || len(sums[i].Errors) != 0 {
					t.Fatalf("import %d = %+v, err=%v", i, sums[i], errs[i])
				}
				copiesAdded += sums[i].CopiesAdded
			}
			if tc.wantExact > 0 && copiesAdded != tc.wantExact {
				t.Fatalf("copiesAdded=%d, want %d (sums=%+v %+v)", copiesAdded, tc.wantExact, sums[0], sums[1])
			}
			detail := findWork(t, store, alice, "Dune")
			bobDetail := findWork(t, store, bob.ID, "Dune")
			wantBob := 1
			if tc.bobKind == kindGoodreads {
				wantBob = 3
			}
			if bobDetail.ID != detail.ID || len(bobDetail.Copies) != 1 || bobDetail.OwnedCopies != wantBob || bobDetail.Copies[0].OwnerUserID != bob.ID {
				t.Fatalf("bob copy mismatch %+v", bobDetail)
			}
			if tc.hasManual && detail.ID != manualID {
				t.Fatalf("created duplicate work %s, want %s", detail.ID, manualID)
			}
			if total := householdQuantity(detail.Copies); total != tc.wantTotal || len(detail.Copies) > tc.maxRows {
				t.Fatalf("copies=%+v total=%d, want total=%d rows<=%d", detail.Copies, total, tc.wantTotal, tc.maxRows)
			}
			if tc.hasManual && (detail.Copies[0].Source != "manual" || detail.Copies[0].Quantity != 1 || detail.Copies[0].Format != "paperback") {
				t.Fatalf("manual copy modified: %+v", detail.Copies[0])
			}
		})
	}
}

func TestGoodreadsImportCopyEditionAttachment(t *testing.T) {
	t.Parallel()
	conn, store, userID := importFixture(t)
	ctx := context.Background()

	// Create work with older edition first, then a second edition with distinct ISBN.
	olderRes, err := store.CommitWork(ctx, userID, library.CreateWorkInput{
		Title: "Dune", Authors: []string{"Frank Herbert"}, ISBN: "9780441172719", Format: "hardcover",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Ensure strictly later created_at so detail.Editions[0] is deterministically olderRes.EditionID.
	if _, err := conn.ExecContext(ctx, `UPDATE editions SET created_at = created_at - 10000 WHERE id = ?`, olderRes.EditionID); err != nil {
		t.Fatal(err)
	}
	laterRes, err := store.CommitWork(ctx, userID, library.CreateWorkInput{
		Title: "Dune", Authors: []string{"Frank Herbert"}, ISBN: "9780441013593", Format: "paperback",
	})
	if err != nil || laterRes.WorkID != olderRes.WorkID || laterRes.EditionID == olderRes.EditionID {
		t.Fatalf("add second edition = %+v (older=%+v), err=%v", laterRes, olderRes, err)
	}
	// Ensure a second work has only an older edition before importing a new ISBN for it.
	oldOnlyRes, err := store.CommitWork(ctx, userID, library.CreateWorkInput{
		Title: "Foundation", Authors: []string{"Isaac Asimov"}, ISBN: "9780306406157", Format: "hardcover",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `UPDATE editions SET created_at = created_at - 10000 WHERE id = ?`, oldOnlyRes.EditionID); err != nil {
		t.Fatal(err)
	}

	data := goodreadsCSV(t,
		map[string]string{
			"Title": "Dune", "Author": "Frank Herbert", "ISBN13": `="9780441013593"`,
			"Binding": "Paperback", "Exclusive Shelf": "read", "Owned Copies": "1",
		},
		map[string]string{
			"Title": "Foundation", "Author": "Isaac Asimov", "ISBN13": `="9780140449136"`,
			"Binding": "Paperback", "Exclusive Shelf": "read", "Owned Copies": "1",
		},
	)
	sum, err := ImportGoodreadsCSV(ctx, store, userID, strings.NewReader(data))
	if err != nil || sum.WorksCreated != 0 || sum.WorksUpdated != 2 || sum.CopiesAdded != 2 || len(sum.Errors) != 0 {
		t.Fatalf("import = %+v, err=%v", sum, err)
	}

	dune, err := store.GetWork(ctx, userID, olderRes.WorkID)
	if err != nil || len(dune.Editions) != 2 || dune.Editions[0].ID != olderRes.EditionID || len(dune.Copies) != 1 {
		t.Fatalf("dune = %+v, err=%v", dune, err)
	}
	if dune.Copies[0].EditionID != laterRes.EditionID {
		t.Fatalf("dune copy EditionID=%q, want later edition %q (oldest=%q)", dune.Copies[0].EditionID, laterRes.EditionID, olderRes.EditionID)
	}

	foundation, err := store.GetWork(ctx, userID, oldOnlyRes.WorkID)
	if err != nil || len(foundation.Editions) != 2 || foundation.Editions[0].ID != oldOnlyRes.EditionID || len(foundation.Copies) != 1 {
		t.Fatalf("foundation = %+v, err=%v", foundation, err)
	}
	newEd := foundation.Editions[1]
	if newEd.ISBN13 != "9780140449136" || foundation.Copies[0].EditionID != newEd.ID {
		t.Fatalf("foundation copy EditionID=%q, want new edition %+v (oldest=%q)", foundation.Copies[0].EditionID, newEd, oldOnlyRes.EditionID)
	}
}

func goodreadsFinishedDates(runs []library.ReadRun) []string {
	var out []string
	for _, r := range runs {
		if r.Source == "goodreads" && r.Status == "finished" {
			out = append(out, r.FinishedAt)
		}
	}
	slices.Sort(out)
	return out
}

func importGoodreadsOK(t *testing.T, store *library.Store, userID string, wantAdded int, rows ...map[string]string) {
	t.Helper()
	sum, err := ImportGoodreadsCSV(context.Background(), store, userID, strings.NewReader(goodreadsCSV(t, rows...)))
	if err != nil || len(sum.Errors) != 0 || sum.ReadRunsAdded != wantAdded {
		t.Fatalf("import = %+v, err=%v (want ReadRunsAdded=%d, no errors)", sum, err, wantAdded)
	}
}

func assertGoodreadsDates(t *testing.T, store *library.Store, userID, title string, want ...string) *library.WorkDetail {
	t.Helper()
	w := findWork(t, store, userID, title)
	if got := goodreadsFinishedDates(w.ReadRuns); !reflect.DeepEqual(got, want) {
		t.Fatalf("%s goodreads dates = %v, want %v", title, got, want)
	}
	return w
}

func TestGoodreadsReconcileSingleReadLifecycle(t *testing.T) {
	t.Parallel()
	_, store, userID := importFixture(t)
	row := func(dateRead, readCount string) map[string]string {
		return map[string]string{
			"Title": "Dune", "Author": "Frank Herbert", "ISBN13": `="9780441172719"`,
			"Binding": "Hardcover", "Exclusive Shelf": "read", "Date Read": dateRead, "Read Count": readCount,
		}
	}

	// 1. Blank date, count 1 -> creates 1 undated run.
	importGoodreadsOK(t, store, userID, 1, row("", "1"))
	w := assertGoodreadsDates(t, store, userID, "Dune", "")
	orig := w.ReadRuns[0]
	if orig.Format != "hardcover" {
		t.Fatalf("initial run = %+v", orig)
	}

	// 2. Newly known date, count 1 -> enriches existing run in place, ReadRunsAdded=0, ID retained.
	importGoodreadsOK(t, store, userID, 0, row("2024/03/01", "1"))
	w = assertGoodreadsDates(t, store, userID, "Dune", "2024-03-01")
	wantKey := runSourceKey(w.ID, parsedRun{finished: "2024-03-01", status: "finished"})
	if got := w.ReadRuns[0]; got.ID != orig.ID || got.CreatedAt != orig.CreatedAt || got.SourceKey != wantKey || got.Format != "hardcover" {
		t.Fatalf("enriched run = %+v, want id=%s key=%s", got, orig.ID, wantKey)
	}

	// 3. Corrected date, count 1 -> updates existing run in place, ReadRunsAdded=0, ID retained.
	importGoodreadsOK(t, store, userID, 0, row("2024/03/05", "1"))
	w = assertGoodreadsDates(t, store, userID, "Dune", "2024-03-05")
	wantKey = runSourceKey(w.ID, parsedRun{finished: "2024-03-05", status: "finished"})
	if got := w.ReadRuns[0]; got.ID != orig.ID || got.SourceKey != wantKey {
		t.Fatalf("corrected run = %+v, want id=%s key=%s", got, orig.ID, wantKey)
	}

	// 4. Exact repeat and 5. blank-date repeat -> idempotent, known date & ID preserved.
	importGoodreadsOK(t, store, userID, 0, row("2024/03/05", "1"))
	importGoodreadsOK(t, store, userID, 0, row("", "1"))
	w = assertGoodreadsDates(t, store, userID, "Dune", "2024-03-05")
	if w.ReadRuns[0].ID != orig.ID {
		t.Fatalf("run ID changed after repeats: %+v", w.ReadRuns[0])
	}
}

func TestGoodreadsReconcileMultiReadSnapshots(t *testing.T) {
	t.Parallel()
	_, store, userID := importFixture(t)
	row := func(title, isbn, dateRead, readCount string) map[string]string {
		return map[string]string{
			"Title": title, "Author": "Frank Herbert", "ISBN13": `="` + isbn + `"`,
			"Exclusive Shelf": "read", "Date Read": dateRead, "Read Count": readCount,
		}
	}

	// Path A: dated count 1 -> count 2 new date -> count 2 corrected date -> count 4 same date -> blank -> smaller count.
	importGoodreadsOK(t, store, userID, 1, row("Dune", "9780441172719", "2023/05/01", "1"))
	firstID := findWork(t, store, userID, "Dune").ReadRuns[0].ID

	importGoodreadsOK(t, store, userID, 1, row("Dune", "9780441172719", "2024/03/01", "2"))
	w := assertGoodreadsDates(t, store, userID, "Dune", "2023-05-01", "2024-03-01")
	idByDate := map[string]string{}
	for _, r := range w.ReadRuns {
		idByDate[r.FinishedAt] = r.ID
	}

	// Correcting the most recent date with unchanged count updates only the 2024 run in place.
	importGoodreadsOK(t, store, userID, 0, row("Dune", "9780441172719", "2024/03/08", "2"))
	w = assertGoodreadsDates(t, store, userID, "Dune", "2023-05-01", "2024-03-08")
	afterIDByDate := map[string]string{}
	for _, r := range w.ReadRuns {
		afterIDByDate[r.FinishedAt] = r.ID
	}
	if afterIDByDate["2023-05-01"] != firstID || afterIDByDate["2024-03-08"] != idByDate["2024-03-01"] {
		t.Fatalf("run IDs after correction = %v, want 2023=%s 2024=%s", afterIDByDate, firstID, idByDate["2024-03-01"])
	}

	// Count growth with the SAME Date Read keeps known dates and fills only the deficit (2 undated runs).
	importGoodreadsOK(t, store, userID, 2, row("Dune", "9780441172719", "2024/03/08", "4"))
	assertGoodreadsDates(t, store, userID, "Dune", "", "", "2023-05-01", "2024-03-08")

	// Blank Date Read at count 4 and smaller-count snapshot with a different date are both non-destructive no-ops.
	importGoodreadsOK(t, store, userID, 0, row("Dune", "9780441172719", "", "4"))
	importGoodreadsOK(t, store, userID, 0, row("Dune", "9780441172719", "2022/01/01", "2"))
	assertGoodreadsDates(t, store, userID, "Dune", "", "", "2023-05-01", "2024-03-08")

	// Path B: multi-read starting undated -> dated enrichment -> corrected date -> count growth with same date.
	importGoodreadsOK(t, store, userID, 2, row("Dune Messiah", "9780441172696", "", "2"))
	importGoodreadsOK(t, store, userID, 0, row("Dune Messiah", "9780441172696", "2024/06/01", "2"))
	importGoodreadsOK(t, store, userID, 0, row("Dune Messiah", "9780441172696", "2024/06/02", "2"))
	assertGoodreadsDates(t, store, userID, "Dune Messiah", "", "2024-06-02")
	importGoodreadsOK(t, store, userID, 1, row("Dune Messiah", "9780441172696", "2024/06/02", "3"))
	assertGoodreadsDates(t, store, userID, "Dune Messiah", "", "", "2024-06-02")
}

func TestGoodreadsReconcileReplayPreservesEditedRun(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"dnf", "reading"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			_, store, userID := importFixture(t)
			row := func(date, count string) map[string]string {
				return map[string]string{
					"Title": "Dune", "Author": "Frank Herbert", "ISBN13": `="9780441172719"`,
					"Exclusive Shelf": "read", "Date Read": date, "Read Count": count,
				}
			}
			importGoodreadsOK(t, store, userID, 1, row("2023/05/01", "1"))
			first := assertGoodreadsDates(t, store, userID, "Dune", "2023-05-01").ReadRuns[0]
			secondSnapshot := row("2024/03/01", "2")
			importGoodreadsOK(t, store, userID, 1, secondSnapshot)
			before := assertGoodreadsDates(t, store, userID, "Dune", "2023-05-01", "2024-03-01").ReadRuns

			edited, err := store.UpdateReadRun(context.Background(), userID, first.ID, library.ReadRunPatch{Status: status})
			if err != nil {
				t.Fatalf("edit first run: %v", err)
			}
			want := make(map[string]library.ReadRun, len(before))
			for _, r := range before {
				want[r.ID] = r
			}
			want[first.ID] = *edited

			importGoodreadsOK(t, store, userID, 0, secondSnapshot)
			after := findWork(t, store, userID, "Dune").ReadRuns
			got := make(map[string]library.ReadRun, len(after))
			for _, r := range after {
				got[r.ID] = r
			}
			if len(after) != 2 || !reflect.DeepEqual(got, want) {
				t.Fatalf("replayed runs = %+v, want %+v", got, want)
			}

			// A higher count with the same date adds only the new read.
			importGoodreadsOK(t, store, userID, 1, row("2024/03/01", "3"))
			assertGoodreadsDates(t, store, userID, "Dune", "", "2024-03-01")
		})
	}
}

func TestGoodreadsReconcilePreexistingKeysAndIsolation(t *testing.T) {
	t.Parallel()
	conn, store, alice := importFixture(t)
	ctx := context.Background()
	bob, err := auth.NewStore(conn).CreateUser(ctx, "bob@example.test", "Bob", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}

	work, err := store.CreateWork(ctx, alice, library.CreateWorkInput{
		Title: "Dune", Authors: []string{"Frank Herbert"}, ISBN: "9780441172719", Format: "hardcover",
	})
	if err != nil {
		t.Fatal(err)
	}
	pages := 896
	legacyOrdKey := runSourceKey(work.ID, parsedRun{status: "finished", ordinal: 1})
	mustAddRun := func(uid, wid string, in library.ReadRunInput) *library.ReadRun {
		t.Helper()
		r, err := store.AddReadRun(ctx, uid, wid, in)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	preexistingGR := mustAddRun(alice, work.ID, library.ReadRunInput{
		Format: "hardcover", Status: "finished", PagesRead: &pages, Source: "goodreads", SourceKey: legacyOrdKey,
	})
	manualRun := mustAddRun(alice, work.ID, library.ReadRunInput{
		Format: "paperback", Status: "finished", FinishedAt: "2021-01-01", Source: "manual",
	})
	sgRun := mustAddRun(alice, work.ID, library.ReadRunInput{
		Format: "hardcover", Status: "finished", FinishedAt: "2022-02-02", Source: "storygraph", SourceKey: "sg-existing",
	})
	if _, err := conn.Exec(`INSERT INTO user_books (user_id, work_id, status, date_added, updated_at) VALUES (?, ?, 'none', '2025-01-01', 0)`, bob.ID, work.ID); err != nil {
		t.Fatal(err)
	}
	bobRun := mustAddRun(bob.ID, work.ID, library.ReadRunInput{
		Format: "hardcover", Status: "finished", Source: "goodreads", SourceKey: legacyOrdKey,
	})

	// Second work simulating pre-existing inflation (undated + dated despite count=1).
	inflated, err := store.CreateWork(ctx, alice, library.CreateWorkInput{
		Title: "Foundation", Authors: []string{"Isaac Asimov"}, ISBN: "9780306406157",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, rr := range []parsedRun{{status: "finished", ordinal: 1}, {finished: "2024-03-01", status: "finished"}} {
		mustAddRun(alice, inflated.ID, library.ReadRunInput{
			Status: "finished", FinishedAt: rr.finished, Source: "goodreads", SourceKey: runSourceKey(inflated.ID, rr),
		})
	}

	importGoodreadsOK(t, store, alice, 0,
		map[string]string{
			"Title": "Dune", "Author": "Frank Herbert", "ISBN13": `="9780441172719"`,
			"Binding": "Hardcover", "Exclusive Shelf": "read", "Date Read": "2024/07/01", "Read Count": "1",
		},
		map[string]string{
			"Title": "Foundation", "Author": "Isaac Asimov", "ISBN13": `="9780306406157"`,
			"Exclusive Shelf": "read", "Date Read": "2024/03/02", "Read Count": "1",
		},
	)

	duneDetail := findWork(t, store, alice, "Dune")
	byID := make(map[string]library.ReadRun, len(duneDetail.ReadRuns))
	for _, r := range duneDetail.ReadRuns {
		byID[r.ID] = r
	}
	wantDatedKey := runSourceKey(work.ID, parsedRun{finished: "2024-07-01", status: "finished"})
	if gr := byID[preexistingGR.ID]; len(duneDetail.ReadRuns) != 3 || gr.FinishedAt != "2024-07-01" ||
		gr.SourceKey != wantDatedKey || gr.PagesRead == nil || *gr.PagesRead != 896 {
		t.Fatalf("alice dune runs = %+v (gr=%+v, want key=%s)", duneDetail.ReadRuns, gr, wantDatedKey)
	}
	if m, sg := byID[manualRun.ID], byID[sgRun.ID]; m.FinishedAt != "2021-01-01" || m.Source != "manual" ||
		sg.FinishedAt != "2022-02-02" || sg.SourceKey != "sg-existing" {
		t.Fatalf("manual/storygraph runs modified: manual=%+v sg=%+v", m, sg)
	}
	if bobRuns := findWork(t, store, bob.ID, "Dune").ReadRuns; len(bobRuns) != 1 || bobRuns[0].ID != bobRun.ID ||
		bobRuns[0].FinishedAt != "" || bobRuns[0].SourceKey != legacyOrdKey {
		t.Fatalf("bob run modified: %+v", bobRuns)
	}
	// Pre-existing inflated work is neither pruned nor further inflated.
	assertGoodreadsDates(t, store, alice, "Foundation", "", "2024-03-01")
}

func TestGoodreadsReconcileFailureAtomicity(t *testing.T) {
	t.Parallel()
	conn, store, userID := importFixture(t)
	ctx := context.Background()
	mustExec := func(q string) {
		t.Helper()
		if _, err := conn.Exec(q); err != nil {
			t.Fatal(err)
		}
	}

	// Abort the second insert (undated) after the first (dated) insert executes inside the tx.
	mustExec(`CREATE TRIGGER fail_gr_undated BEFORE INSERT ON read_runs
		WHEN NEW.source = 'goodreads' AND NEW.finished_at = ''
		BEGIN SELECT RAISE(ABORT, 'undated blocked'); END`)
	multiCSV := goodreadsCSV(t, map[string]string{
		"Title": "Dune", "Author": "Frank Herbert", "ISBN13": `="9780441172719"`,
		"Exclusive Shelf": "read", "Date Read": "2024/03/01", "Read Count": "3",
	})
	sum, err := ImportGoodreadsCSV(ctx, store, userID, strings.NewReader(multiCSV))
	if err != nil || sum.ReadRunsAdded != 0 || len(sum.Errors) != 1 ||
		!strings.HasPrefix(sum.Errors[0], "row 2 (Dune) read run: ") {
		t.Fatalf("failed multi-insert = %+v, err=%v", sum, err)
	}
	if w := findWork(t, store, userID, "Dune"); len(w.ReadRuns) != 0 {
		t.Fatalf("partial runs committed on insert failure: %+v", w.ReadRuns)
	}
	mustExec(`DROP TRIGGER fail_gr_undated`)

	// Seed 1 undated run, then fail the in-place UPDATE on date enrichment.
	importGoodreadsOK(t, store, userID, 1, map[string]string{
		"Title": "Dune", "Author": "Frank Herbert", "ISBN13": `="9780441172719"`,
		"Exclusive Shelf": "read", "Read Count": "1",
	})
	orig := findWork(t, store, userID, "Dune").ReadRuns[0]

	mustExec(`CREATE TRIGGER fail_gr_update BEFORE UPDATE ON read_runs
		WHEN NEW.source = 'goodreads'
		BEGIN SELECT RAISE(ABORT, 'update blocked'); END`)
	datedRow := map[string]string{
		"Title": "Dune", "Author": "Frank Herbert", "ISBN13": `="9780441172719"`,
		"Exclusive Shelf": "read", "Date Read": "2024/03/01", "Read Count": "1",
	}
	sum, err = ImportGoodreadsCSV(ctx, store, userID, strings.NewReader(goodreadsCSV(t, datedRow)))
	if err != nil || sum.ReadRunsAdded != 0 || len(sum.Errors) != 1 ||
		!strings.HasPrefix(sum.Errors[0], "row 2 (Dune) read run: ") {
		t.Fatalf("failed update = %+v, err=%v", sum, err)
	}
	if after := findWork(t, store, userID, "Dune").ReadRuns; len(after) != 1 || after[0].ID != orig.ID ||
		after[0].FinishedAt != "" || after[0].SourceKey != orig.SourceKey {
		t.Fatalf("run changed on failed update: %+v (orig=%+v)", after, orig)
	}

	// Retry after clearing obstruction succeeds cleanly.
	mustExec(`DROP TRIGGER fail_gr_update`)
	importGoodreadsOK(t, store, userID, 0, datedRow)
	w := assertGoodreadsDates(t, store, userID, "Dune", "2024-03-01")
	if w.ReadRuns[0].ID != orig.ID {
		t.Fatalf("run ID changed on retry: %+v", w.ReadRuns[0])
	}
}

func TestGoodreadsInvalidReadCountKeepsExistingRuns(t *testing.T) {
	t.Parallel()
	_, store, userID := importFixture(t)
	ctx := context.Background()
	row := func(dateRead, readCount string) map[string]string {
		return map[string]string{
			"Title": "Dune", "Author": "Frank Herbert", "ISBN13": `="9780441172719"`,
			"Binding": "Hardcover", "Exclusive Shelf": "read", "Date Read": dateRead, "Read Count": readCount,
		}
	}
	importGoodreadsOK(t, store, userID, 1, row("2024/01/10", "1"))
	w := assertGoodreadsDates(t, store, userID, "Dune", "2024-01-10")
	orig := w.ReadRuns[0]
	wantKey := runSourceKey(w.ID, parsedRun{finished: "2024-01-10", status: "finished"})
	if orig.SourceKey != wantKey {
		t.Fatalf("initial source key = %q, want %q", orig.SourceKey, wantKey)
	}

	sum, err := ImportGoodreadsCSV(ctx, store, userID, strings.NewReader(goodreadsCSV(t, row("2024/02/01", "101"))))
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.Errors) != 1 || !strings.Contains(sum.Errors[0], "read run") {
		t.Fatalf("summary errors = %v, want one read run error", sum.Errors)
	}
	w = assertGoodreadsDates(t, store, userID, "Dune", "2024-01-10")
	if len(w.ReadRuns) != 1 || w.ReadRuns[0].ID != orig.ID || w.ReadRuns[0].SourceKey != wantKey {
		t.Fatalf("runs after invalid read count = %+v, want original run %+v", w.ReadRuns, orig)
	}
}

func TestGoodreadsImportCanceled(t *testing.T) {
	t.Parallel()
	const totalRows = 150
	conn, store, userID := importFixture(t)
	rows := make([]map[string]string, totalRows)
	for i := range totalRows {
		rows[i] = map[string]string{
			"Title": fmt.Sprintf("Book %d", i), "Author": "Writer",
			"ISBN13": `="` + validISBN13(i) + `"`, "Exclusive Shelf": "read",
			"Owned Copies": "1", "Read Count": "1",
		}
	}
	data := goodreadsCSV(t, rows...)

	// Pre-canceled context writes nothing and returns context.Canceled.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if sum, err := ImportGoodreadsCSV(canceled, store, userID, strings.NewReader(data)); !errors.Is(err, context.Canceled) || sum != nil {
		t.Fatalf("pre-canceled import = %+v, err=%v, want nil summary and context.Canceled", sum, err)
	}
	if c := counts(t, conn); c != [4]int{} {
		t.Fatalf("pre-canceled import wrote rows: %v", c)
	}

	// reconcileGoodreadsRuns with canceled context fails loudly without recording a read run error.
	if err := reconcileGoodreadsRuns(canceled, store, userID, "w1", "goodreads", importRow{
		runs: []parsedRun{{finished: "2024-01-01", status: "finished"}},
	}, &Summary{}, func(effect string, err error) {
		t.Fatalf("unexpected row error %s: %v", effect, err)
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("reconcileGoodreadsRuns canceled err = %v, want context.Canceled", err)
	}

	// Canceling mid-import stops before remaining rows, returns context.Canceled, and keeps committed summary honest.
	midCtx, midCancel, stopWatch := cancelAfterCount(t, conn, "works", 1)
	defer midCancel()
	sum, err := ImportGoodreadsCSV(midCtx, store, userID, strings.NewReader(data))
	stopWatch()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("mid-import cancel err = %v, want context.Canceled", err)
	}
	c := counts(t, conn)
	if sum == nil || sum.WorksCreated < 1 || sum.WorksCreated >= totalRows ||
		sum.RowsProcessed != sum.WorksCreated || sum.WorksCreated != c[0] ||
		sum.CopiesAdded != c[2] || sum.ReadRunsAdded != c[3] ||
		sum.Skipped != 0 || len(sum.Errors) != 0 || !sum.EnrichmentPending {
		t.Fatalf("mid-import cancel summary = %+v, db counts = %v", sum, c)
	}
}

func TestGoodreadsImportPrintTBRLifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, store, userID := importFixture(t)
	reading := "reading"
	active, err := store.CreateWork(ctx, userID, library.CreateWorkInput{Title: "Active", Authors: []string{"Writer"}, Status: reading})
	if err != nil {
		t.Fatal(err)
	}
	row := func(title, binding, shelf, owned string) map[string]string {
		return map[string]string{"Title": title, "Author": "Writer", "Binding": binding, "Exclusive Shelf": shelf, "Owned Copies": owned}
	}
	data := goodreadsCSV(t,
		row("Paperback", "Paperback", "owned-books", "1"),
		row("Hardcover", "Hardcover", "", "2"),
		row("Kindle", "Kindle Edition", "", "1"),
		row("Finished", "Hardcover", "read", "1"),
		row("Active", "Paperback", "", "1"),
	)
	want := map[string]string{"Paperback": "tbr", "Hardcover": "tbr", "Kindle": "none", "Finished": "read", "Active": reading}
	for i := range 2 {
		sum, err := ImportGoodreadsCSV(ctx, store, userID, strings.NewReader(data))
		if err != nil || len(sum.Errors) != 0 || sum.CopiesAdded != 5*(1-i) {
			t.Fatalf("import %d: %+v %v", i, sum, err)
		}
		for title, status := range want {
			if w := findWork(t, store, userID, title); w.UserBook.Status != status {
				t.Fatalf("import %d %s: status %q want %q", i, title, w.UserBook.Status, status)
			}
		}
	}
	if w := findWork(t, store, userID, "Active"); w.ID != active.ID {
		t.Fatalf("active work not matched: %s", w.ID)
	}
}

func TestParseGoodreadsTitleSeries(t *testing.T) {
	t.Parallel()
	pos := func(v float64) *float64 { return &v }
	for _, tc := range []struct {
		raw        string
		wantTitle  string
		wantSeries string
		wantPos    *float64
	}{
		{raw: "Dungeon Crawler Carl (Dungeon Crawler Carl, #1)", wantTitle: "Dungeon Crawler Carl", wantSeries: "Dungeon Crawler Carl", wantPos: pos(1)},
		{raw: "Carl's Doomsday Scenario (Dungeon Crawler Carl, #2.5)", wantTitle: "Carl's Doomsday Scenario", wantSeries: "Dungeon Crawler Carl", wantPos: pos(2.5)},
		{raw: "Book Title (Series Name #1)", wantTitle: "Book Title", wantSeries: "Series Name", wantPos: pos(1)},
		{raw: "Book Title (Series Name #2.5)", wantTitle: "Book Title", wantSeries: "Series Name", wantPos: pos(2.5)},
		{raw: "Prequel (Series Name, #0.5)", wantTitle: "Prequel", wantSeries: "Series Name", wantPos: pos(0.5)},
		{raw: "Zero (Series Name, #0)", wantTitle: "Zero", wantSeries: "Series Name", wantPos: pos(0)},
		{raw: "Compact (Series,#1)", wantTitle: "Compact", wantSeries: "Series", wantPos: pos(1)},
		{raw: "Book: Subtitle (Series Name, #3)", wantTitle: "Book: Subtitle", wantSeries: "Series Name", wantPos: pos(3)},
		{raw: "Book (2020) (Series Name, #3)", wantTitle: "Book (2020)", wantSeries: "Series Name", wantPos: pos(3)},
		{raw: "  Trimmed Book (My Series, #4)  ", wantTitle: "Trimmed Book", wantSeries: "My Series", wantPos: pos(4)},
		{raw: "Plain Title", wantTitle: "Plain Title"},
		{raw: "Title: An Ordinary Subtitle", wantTitle: "Title: An Ordinary Subtitle"},
		{raw: "Book Title (A Novel)", wantTitle: "Book Title (A Novel)"},
		{raw: "Book Title (2020)", wantTitle: "Book Title (2020)"},
		{raw: "Book Title (Volume 1)", wantTitle: "Book Title (Volume 1)"},
		{raw: "Omnibus (Series Name, #1-3)", wantTitle: "Omnibus (Series Name, #1-3)"},
		{raw: "Omnibus (Series Name, #1–3)", wantTitle: "Omnibus (Series Name, #1–3)"},
		{raw: "Omnibus (Series Name, #1, #2)", wantTitle: "Omnibus (Series Name, #1, #2)"},
		{raw: "Omnibus (Series Name, #1 & #2)", wantTitle: "Omnibus (Series Name, #1 & #2)"},
		{raw: "Malformed (Series Name, #)", wantTitle: "Malformed (Series Name, #)"},
		{raw: "Malformed (Series Name, #abc)", wantTitle: "Malformed (Series Name, #abc)"},
		{raw: "Malformed (Series Name, #1a)", wantTitle: "Malformed (Series Name, #1a)"},
		{raw: "Malformed (Series Name, #1.2.3)", wantTitle: "Malformed (Series Name, #1.2.3)"},
		{raw: "Malformed (Series Name, #-1)", wantTitle: "Malformed (Series Name, #-1)"},
		{raw: "Trailing (Series Name, #1) - Special Edition", wantTitle: "Trailing (Series Name, #1) - Special Edition"},
		{raw: "Trailing (Series Name #1) (A Novel)", wantTitle: "Trailing (Series Name #1) (A Novel)"},
		{raw: "No Space(Series Name, #1)", wantTitle: "No Space(Series Name, #1)"},
		{raw: "Empty Series (, #1)", wantTitle: "Empty Series (, #1)"},
		{raw: "Punct Series (!!!, #1)", wantTitle: "Punct Series (!!!, #1)"},
		{raw: "Blank Series (  #1)", wantTitle: "Blank Series (  #1)"},
		{raw: "No Series (#1)", wantTitle: "No Series (#1)"},
		{raw: "(Series Name, #1)", wantTitle: "(Series Name, #1)"},
		{raw: "   (Series Name, #1)", wantTitle: "   (Series Name, #1)"},
		{raw: "Huge (Series Name, #" + strings.Repeat("9", 400) + ")", wantTitle: "Huge (Series Name, #" + strings.Repeat("9", 400) + ")"},
	} {
		title, series, gotPos := parseGoodreadsTitleSeries(tc.raw)
		posMatch := (gotPos == nil && tc.wantPos == nil) || (gotPos != nil && tc.wantPos != nil && *gotPos == *tc.wantPos)
		if title != tc.wantTitle || series != tc.wantSeries || !posMatch {
			t.Errorf("parseGoodreadsTitleSeries(%q) = (%q, %q, %v), want (%q, %q, %v)",
				tc.raw, title, series, gotPos, tc.wantTitle, tc.wantSeries, tc.wantPos)
		}
	}
}

func TestGoodreadsImportSeriesSuffix(t *testing.T) {
	t.Parallel()
	conn, store, userID := importFixture(t)
	ctx := context.Background()

	// Existing work (e.g. physical/Audiobookshelf) without ISBN or series matches by cleaned title+author.
	existing, err := store.CreateWork(ctx, userID, library.CreateWorkInput{
		Title: "Dungeon Crawler Carl", Authors: []string{"Matt Dinniman"}, Owned: true, Format: "audiobook",
	})
	if err != nil {
		t.Fatal(err)
	}

	csvData := goodreadsCSV(t,
		map[string]string{
			"Title": "Dungeon Crawler Carl (Dungeon Crawler Carl, #1)", "Author": "Matt Dinniman",
			"Exclusive Shelf": "read", "Date Read": "2024/01/10", "Read Count": "1",
		},
		map[string]string{
			"Title": "Carl's Doomsday Scenario (Dungeon Crawler Carl, #2.5)", "Author": "Matt Dinniman",
			"ISBN13": `="9780593820247"`, "Exclusive Shelf": "to-read", "Owned Copies": "1", "Binding": "Hardcover",
		},
		map[string]string{
			"Title": "Book Three (Other Series #3)", "Author": "Jane Doe",
			"ISBN13": `="9780441172719"`, "Exclusive Shelf": "read",
		},
		map[string]string{
			"Title": "Standalone (A Novel)", "Author": "Jane Doe", "Exclusive Shelf": "to-read",
		},
		map[string]string{
			"Title": "Omnibus (Saga, #1-3)", "Author": "Jane Doe", "Exclusive Shelf": "to-read",
		},
	)
	sum, err := ImportGoodreadsCSV(ctx, store, userID, strings.NewReader(csvData))
	if err != nil || sum.WorksCreated != 4 || sum.WorksUpdated != 1 || len(sum.Errors) != 0 {
		t.Fatalf("first import = %+v, err=%v", sum, err)
	}

	dcc := findWork(t, store, userID, "Dungeon Crawler Carl")
	if dcc.ID != existing.ID || len(dcc.Series) != 1 || dcc.Series[0].Name != "Dungeon Crawler Carl" ||
		dcc.Series[0].Position == nil || *dcc.Series[0].Position != 1 {
		t.Fatalf("matched existing work = %+v, want id=%s series #1", dcc.WorkSummary, existing.ID)
	}
	book2 := findWork(t, store, userID, "Carl's Doomsday Scenario")
	if len(book2.Series) != 1 || book2.Series[0].Name != "Dungeon Crawler Carl" ||
		book2.Series[0].Position == nil || *book2.Series[0].Position != 2.5 {
		t.Fatalf("book2 series = %+v", book2.Series)
	}
	book3 := findWork(t, store, userID, "Book Three")
	if len(book3.Series) != 1 || book3.Series[0].Name != "Other Series" ||
		book3.Series[0].Position == nil || *book3.Series[0].Position != 3 {
		t.Fatalf("book3 series = %+v", book3.Series)
	}
	for _, untouched := range []string{"Standalone (A Novel)", "Omnibus (Saga, #1-3)"} {
		if w := findWork(t, store, userID, untouched); len(w.Series) != 0 {
			t.Fatalf("%q unexpectedly got series %+v", untouched, w.Series)
		}
	}

	// Strict idempotency on repeat import (works, editions, copies, read_runs, series, work_series).
	tableCount := func(table string) int {
		var n int
		if err := conn.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := counts(t, conn)
	beforeSeries, beforeWorkSeries := tableCount("series"), tableCount("work_series")
	sum, err = ImportGoodreadsCSV(ctx, store, userID, strings.NewReader(csvData))
	if err != nil || sum.WorksCreated != 0 || sum.WorksUpdated != 5 || sum.CopiesAdded != 0 || sum.ReadRunsAdded != 0 || len(sum.Errors) != 0 {
		t.Fatalf("repeat import = %+v, err=%v", sum, err)
	}
	if after := counts(t, conn); after != before || tableCount("series") != beforeSeries || tableCount("work_series") != beforeWorkSeries {
		t.Fatalf("repeat changed counts %v->%v series %d->%d work_series %d->%d",
			before, after, beforeSeries, tableCount("series"), beforeWorkSeries, tableCount("work_series"))
	}

	// Manual title edit + series reposition/clear locks survive re-import matched by ISBN.
	renamed := "Carl's Manual Title"
	sameSeries := "Dungeon Crawler Carl"
	newPos := 2.0
	if _, err := store.UpdateWork(ctx, userID, book2.ID, library.UpdateWorkInput{
		Title: &renamed, SeriesName: &sameSeries, SeriesPosition: &newPos,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateWork(ctx, userID, book3.ID, library.UpdateWorkInput{ClearSeries: true}); err != nil {
		t.Fatal(err)
	}
	sum, err = ImportGoodreadsCSV(ctx, store, userID, strings.NewReader(csvData))
	if err != nil || sum.WorksCreated != 0 || len(sum.Errors) != 0 {
		t.Fatalf("locked re-import = %+v, err=%v", sum, err)
	}
	after2, err := store.GetWork(ctx, userID, book2.ID)
	if err != nil || after2.Title != renamed || len(after2.Series) != 1 || *after2.Series[0].Position != 2.0 {
		t.Fatalf("locked book2 overwritten: %+v err=%v", after2, err)
	}
	after3, err := store.GetWork(ctx, userID, book3.ID)
	if err != nil || len(after3.Series) != 0 {
		t.Fatalf("locked cleared book3 overwritten: %+v err=%v", after3, err)
	}
}

func TestGoodreadsImportAudiobookOnlyWork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	seedAudiobook := func(t *testing.T, conn *sql.DB, store *library.Store, userID, title, author, asin string) (string, string) {
		t.Helper()
		res, err := store.CommitWork(ctx, userID, library.CreateWorkInput{
			Title: title, Authors: []string{author}, ASIN: asin, Format: "audiobook",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, `UPDATE editions SET duration_seconds = 54000 WHERE id = ?`, res.EditionID); err != nil {
			t.Fatal(err)
		}
		return res.WorkID, res.EditionID
	}

	t.Run("paperback_creates_print_edition_and_allows_page_edits", func(t *testing.T) {
		t.Parallel()
		conn, store, userID := importFixture(t)
		workID, audioEdID := seedAudiobook(t, conn, store, userID, "Project Hail Mary", "Andy Weir", "B08G9PRS1K")

		data := goodreadsCSV(t, map[string]string{
			"Title": "Project Hail Mary", "Author": "Andy Weir", "Binding": "Paperback",
			"Number of Pages": "496", "Exclusive Shelf": "read", "Owned Copies": "1",
		})
		for i := range 2 {
			sum, err := ImportGoodreadsCSV(ctx, store, userID, strings.NewReader(data))
			if err != nil || len(sum.Errors) != 0 || sum.WorksCreated != 0 || sum.WorksUpdated != 1 || sum.CopiesAdded != 1-i {
				t.Fatalf("import %d = %+v, err=%v", i, sum, err)
			}
		}

		detail, err := store.GetWork(ctx, userID, workID)
		if err != nil {
			t.Fatal(err)
		}
		if len(detail.Editions) != 2 {
			t.Fatalf("editions len = %d, want 2: %+v", len(detail.Editions), detail.Editions)
		}
		var audioEd, printEd *library.Edition
		for i := range detail.Editions {
			if detail.Editions[i].ID == audioEdID {
				audioEd = &detail.Editions[i]
			} else {
				printEd = &detail.Editions[i]
			}
		}
		if audioEd == nil || audioEd.PageCount != nil {
			t.Fatalf("audiobook edition = %+v, want page_count nil", audioEd)
		}
		if printEd == nil || printEd.Format != "paperback" || printEd.PageCount == nil || *printEd.PageCount != 496 {
			t.Fatalf("print edition = %+v, want paperback 496 pages", printEd)
		}
		if len(detail.Copies) != 1 || detail.Copies[0].Format != "paperback" || detail.Copies[0].EditionID != printEd.ID {
			t.Fatalf("copies = %+v, want paperback bound to print edition %s", detail.Copies, printEd.ID)
		}
		if detail.PageCount == nil || *detail.PageCount != 496 {
			t.Fatalf("GetWork PageCount = %v, want 496", detail.PageCount)
		}

		edited := 498
		updated, err := store.UpdateWork(ctx, userID, workID, library.UpdateWorkInput{PageCount: &edited})
		if err != nil || updated.PageCount == nil || *updated.PageCount != 498 {
			t.Fatalf("UpdateWork PageCount = %+v, err=%v", updated, err)
		}
	})

	t.Run("audible_audio_binds_to_existing_audiobook_edition", func(t *testing.T) {
		t.Parallel()
		conn, store, userID := importFixture(t)
		workID, audioEdID := seedAudiobook(t, conn, store, userID, "Dungeon Crawler Carl", "Matt Dinniman", "B08V8B2CGV")

		data := goodreadsCSV(t, map[string]string{
			"Title": "Dungeon Crawler Carl", "Author": "Matt Dinniman", "Binding": "Audible Audio",
			"Exclusive Shelf": "read", "Owned Copies": "1",
		})
		for i := range 2 {
			sum, err := ImportGoodreadsCSV(ctx, store, userID, strings.NewReader(data))
			if err != nil || len(sum.Errors) != 0 || sum.WorksCreated != 0 || sum.WorksUpdated != 1 || sum.CopiesAdded != 1-i {
				t.Fatalf("import %d = %+v, err=%v", i, sum, err)
			}
		}

		detail, err := store.GetWork(ctx, userID, workID)
		if err != nil {
			t.Fatal(err)
		}
		if len(detail.Editions) != 1 || detail.Editions[0].ID != audioEdID {
			t.Fatalf("editions = %+v, want single existing audio edition %s", detail.Editions, audioEdID)
		}
		if len(detail.Copies) != 1 || detail.Copies[0].Format != "audiobook" || detail.Copies[0].EditionID != audioEdID {
			t.Fatalf("copies = %+v, want audiobook bound to %s", detail.Copies, audioEdID)
		}
	})

	t.Run("fallback_copy_edition_skips_audiobook_for_non_audiobook_copy", func(t *testing.T) {
		t.Parallel()
		audio := library.Edition{ID: "ed-audio", Format: "audiobook"}
		paper := library.Edition{ID: "ed-paper", Format: "paperback"}
		if got := fallbackCopyEditionID([]library.Edition{audio}, "paperback"); got != "" {
			t.Fatalf("audio-only paperback fallback = %q, want empty", got)
		}
		if got := fallbackCopyEditionID([]library.Edition{audio, paper}, "paperback"); got != paper.ID {
			t.Fatalf("mixed paperback fallback = %q, want %s", got, paper.ID)
		}
		if got := fallbackCopyEditionID([]library.Edition{audio, paper}, "audiobook"); got != audio.ID {
			t.Fatalf("mixed audiobook fallback = %q, want %s", got, audio.ID)
		}
	})
}

func TestGoodreadsImportNoFullWorkHydration(t *testing.T) {
	t.Parallel()
	conn, store, userID := importFixture(t)
	ctx := context.Background()

	w, err := store.CommitWork(ctx, userID, library.CreateWorkInput{
		Title: "Dune", Authors: []string{"Frank Herbert"}, ISBN: "9780441172719", Format: "hardcover",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddContentWarning(ctx, userID, w.WorkID, library.ContentWarningInput{Label: "Violence", Severity: "minor"}); err != nil {
		t.Fatal(err)
	}
	// Corrupt a table only GetWork reads (Goodreads FillMissing CommitWork reads works.first_published_year).
	if _, err := conn.Exec(`UPDATE work_content_warnings SET created_at = 'invalid' WHERE work_id = ?`, w.WorkID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetWork(ctx, userID, w.WorkID); err == nil {
		t.Fatal("expected GetWork to fail on corrupted work_content_warnings.created_at")
	}

	// Ownership-only and ownership+history rows both complete without hydrating full work details.
	ownOnly := goodreadsCSV(t, map[string]string{
		"Title": "Dune", "Author": "Frank Herbert", "ISBN13": `="9780441172719"`,
		"Binding": "Hardcover", "Exclusive Shelf": "to-read", "Owned Copies": "1",
	})
	sum, err := ImportGoodreadsCSV(ctx, store, userID, strings.NewReader(ownOnly))
	if err != nil || len(sum.Errors) != 0 || sum.CopiesAdded != 1 || sum.ReadRunsAdded != 0 {
		t.Fatalf("ownership-only import = %+v, err=%v", sum, err)
	}
	withHistory := goodreadsCSV(t, map[string]string{
		"Title": "Dune", "Author": "Frank Herbert", "ISBN13": `="9780441172719"`,
		"Binding": "Hardcover", "Exclusive Shelf": "read", "Date Read": "2024/03/01", "Read Count": "2", "Owned Copies": "2",
	})
	sum, err = ImportGoodreadsCSV(ctx, store, userID, strings.NewReader(withHistory))
	if err != nil || len(sum.Errors) != 0 || sum.CopiesAdded != 1 || sum.ReadRunsAdded != 2 {
		t.Fatalf("history import = %+v, err=%v", sum, err)
	}
	var runs int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM read_runs WHERE work_id = ?`, w.WorkID).Scan(&runs); err != nil || runs != 2 {
		t.Fatalf("read_runs count = %d, err=%v, want 2", runs, err)
	}
}
