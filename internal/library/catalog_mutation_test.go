package library

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
)

func catalogFixture(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	user, err := auth.NewStore(conn).SetupAdmin(context.Background(), "reader@example.test", "Reader", "password123")
	if err != nil {
		t.Fatal(err)
	}
	return NewStore(conn, filepath.Join(dir, "covers")), user.ID
}

func TestCatalogNewEditionPageOverride(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user := catalogFixture(t)
	work, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Manual pages"})
	if err != nil || len(work.Editions) != 0 {
		t.Fatalf("create without edition: %+v, err=%v", work, err)
	}
	pages := 120
	work, err = store.UpdateWork(ctx, user, work.ID, UpdateWorkInput{PageCount: &pages})
	if err != nil || !slices.Contains(work.MetadataOverrides, "page_count") {
		t.Fatalf("new edition override: %+v, err=%v", work, err)
	}
	other := 250
	if committed, err := store.ApplyEnrichment(ctx, queuedSnapshot(t, store, work.ID), &CandidateBook{PageCount: &other}, "", ""); !committed || err != nil {
		t.Fatal(err)
	}
	work, err = store.GetWork(ctx, user, work.ID)
	if err != nil || work.PageCount == nil || *work.PageCount != pages {
		t.Fatalf("expected manual page count %d: %+v, err=%v", pages, work, err)
	}
}

func TestCatalogEnrichmentRelationships(t *testing.T) {
	t.Parallel()
	store, user := catalogFixture(t)
	for _, tc := range []struct {
		name, author, series string
		locked               bool
	}{
		{name: "empty"},
		{name: "locked empty", locked: true},
		{name: "nonempty", author: "Original author", series: "Original series"},
		{name: "locked nonempty", author: "Manual author", series: "Manual series", locked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertEnrichmentRelationships(t, store, user, tc.name, tc.author, tc.series, tc.locked)
		})
	}
}

func assertEnrichmentRelationships(t *testing.T, store *Store, user, title, author, series string, locked bool) {
	t.Helper()
	ctx := context.Background()
	work, err := store.CreateWork(ctx, user, CreateWorkInput{Title: title, Authors: []string{author}, SeriesName: series})
	if err != nil {
		t.Fatal(err)
	}
	if locked {
		_, err = store.UpdateWork(ctx, user, work.ID, UpdateWorkInput{SetAuthors: true, Authors: []string{author}, SeriesName: &series})
		if err != nil {
			t.Fatal(err)
		}
	}
	pos := 2.5
	candidate := &CandidateBook{Authors: []string{"Enriched author"}, SeriesName: "Enriched series", SeriesPosition: &pos}
	if committed, err := store.ApplyEnrichment(ctx, queuedSnapshot(t, store, work.ID), candidate, "", ""); !committed || err != nil {
		t.Fatal(err)
	}
	work, err = store.GetWork(ctx, user, work.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !locked && author == "" {
		author, series = candidate.Authors[0], candidate.SeriesName
	}
	var actualAuthor, actualSeries string
	if len(work.Authors) == 1 {
		actualAuthor = work.Authors[0].Name
	}
	if len(work.Series) == 1 {
		actualSeries = work.Series[0].Name
	}
	if actualAuthor != author || actualSeries != series || len(work.Authors) > 1 || len(work.Series) > 1 {
		t.Fatalf("expected (%q, %q), got authors=%+v series=%+v", author, series, work.Authors, work.Series)
	}
}

func TestCatalogManualRelationshipsRefreshSearch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user := catalogFixture(t)
	work, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "A book", Authors: []string{"Oldwriter"}, SeriesName: "Oldseries"})
	if err != nil {
		t.Fatal(err)
	}
	series := "Newseries"
	work, err = store.UpdateWork(ctx, user, work.ID, UpdateWorkInput{SetAuthors: true, Authors: []string{"Newwriter"}, SeriesName: &series})
	if err != nil {
		t.Fatal(err)
	}
	match, err := findWorkByMatch(ctx, store.db, "", "", "", "", work.Title, "Newwriter")
	if err != nil || match.workID != work.ID || match.by != "title_author" {
		t.Fatalf("new author match = %q by %q, err=%v", match.workID, match.by, err)
	}
	for _, query := range []string{"Oldwriter", "Oldseries", "Newwriter", "Newseries"} {
		works, total, err := store.ListWorks(ctx, user, ListFilter{Query: query})
		want := 0
		if query == "Newwriter" || query == "Newseries" {
			want = 1
		}
		if err != nil || total != want || len(works) != want {
			t.Fatalf("search %q: want %d, got %+v total=%d err=%v", query, want, works, total, err)
		}
	}
}

func TestCatalogEnrichmentRollsBackFailedRelationship(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user := catalogFixture(t)
	work, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Rollback"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `CREATE TRIGGER reject_series BEFORE INSERT ON work_series
		BEGIN SELECT RAISE(ABORT, 'series write rejected'); END`); err != nil {
		t.Fatal(err)
	}
	candidate := &CandidateBook{Authors: []string{"Candidate writer"}, SeriesName: "Candidate series"}
	if committed, err := store.ApplyEnrichment(ctx, queuedSnapshot(t, store, work.ID), candidate, "", ""); committed || err == nil {
		t.Fatal("expected series insert error")
	}
	work, err = store.GetWork(ctx, user, work.ID)
	if err != nil || len(work.Authors) != 0 || len(work.Series) != 0 || work.EnrichmentStatus != "pending" {
		t.Fatalf("partial enrichment after failure: %+v err=%v", work, err)
	}
}

func TestCatalogGenresEnrichmentAndLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user := catalogFixture(t)

	unlocked, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Unlocked", Owned: true})
	if err != nil {
		t.Fatal(err)
	}
	// First enrichment fills genres even when a series is also attached in the same pass.
	if committed, err := store.ApplyEnrichment(ctx, queuedSnapshot(t, store, unlocked.ID), &CandidateBook{
		SeriesName: "Saga",
		Genres:     []string{"  Sci-Fi ", "sci-fi", "Adventure"},
	}, "", ""); !committed || err != nil {
		t.Fatal(err)
	}
	unlocked, err = store.GetWork(ctx, user, unlocked.ID)
	if err != nil || !slices.Equal(unlocked.Genres, []string{"Sci-Fi", "Adventure"}) {
		t.Fatalf("first enrichment genres = %+v, err=%v", unlocked, err)
	}
	// Unlocked work gets genres replaced on refresh.
	if committed, err := store.ApplyEnrichment(ctx, queuedSnapshot(t, store, unlocked.ID), &CandidateBook{
		Genres: []string{"Space Opera", "Classic"},
	}, "", ""); !committed || err != nil {
		t.Fatal(err)
	}
	unlocked, err = store.GetWork(ctx, user, unlocked.ID)
	if err != nil || !slices.Equal(unlocked.Genres, []string{"Space Opera", "Classic"}) {
		t.Fatalf("second enrichment genres = %+v, err=%v", unlocked, err)
	}
	// Omitted/nil Genres leaves existing genres and overrides untouched.
	title := "Unlocked Renamed"
	unlocked, err = store.UpdateWork(ctx, user, unlocked.ID, UpdateWorkInput{Title: &title})
	if err != nil || !slices.Equal(unlocked.Genres, []string{"Space Opera", "Classic"}) || slices.Contains(unlocked.MetadataOverrides, "genres") {
		t.Fatalf("nil genres patch altered genres/overrides: %+v err=%v", unlocked, err)
	}

	// Manual PATCH locks genres against subsequent enrichment.
	manual := []string{"  Weird  Fiction ", "weird fiction"}
	unlocked, err = store.UpdateWork(ctx, user, unlocked.ID, UpdateWorkInput{Genres: &manual})
	if err != nil || !slices.Equal(unlocked.Genres, []string{"Weird Fiction"}) || !slices.Contains(unlocked.MetadataOverrides, "genres") {
		t.Fatalf("manual genres patch: %+v err=%v", unlocked, err)
	}
	if committed, err := store.ApplyEnrichment(ctx, queuedSnapshot(t, store, unlocked.ID), &CandidateBook{
		Genres: []string{"Romance"},
	}, "", ""); !committed || err != nil {
		t.Fatal(err)
	}
	unlocked, err = store.GetWork(ctx, user, unlocked.ID)
	if err != nil || !slices.Equal(unlocked.Genres, []string{"Weird Fiction"}) {
		t.Fatalf("locked genres overwritten: %+v err=%v", unlocked, err)
	}

	// Explicit empty slice clears genres and locks against enrichment.
	empty := []string{}
	unlocked, err = store.UpdateWork(ctx, user, unlocked.ID, UpdateWorkInput{Genres: &empty})
	if err != nil || unlocked.Genres == nil || len(unlocked.Genres) != 0 {
		t.Fatalf("clear genres patch: %+v err=%v", unlocked, err)
	}
	if committed, err := store.ApplyEnrichment(ctx, queuedSnapshot(t, store, unlocked.ID), &CandidateBook{
		Genres: []string{"Mystery"},
	}, "", ""); !committed || err != nil {
		t.Fatal(err)
	}
	unlocked, err = store.GetWork(ctx, user, unlocked.ID)
	if err != nil || unlocked.Genres == nil || len(unlocked.Genres) != 0 {
		t.Fatalf("cleared locked genres overwritten: %+v err=%v", unlocked, err)
	}
}

func TestCatalogImportFillMissing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user := catalogFixture(t)
	ptr := func(v int) *int { return &v }
	work, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Locked", Authors: []string{"Writer"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateWork(ctx, user, work.ID, UpdateWorkInput{FirstPublishedYear: ptr(1999), PageCount: ptr(120)}); err != nil {
		t.Fatal(err)
	}
	seed := CreateWorkInput{
		Title: "Locked", Authors: []string{"Writer"}, FirstPublishedYear: ptr(2001), EditionPublishedYear: ptr(2005),
		PageCount: ptr(300), Publisher: "Ace", Format: "hardcover", FillMissing: true,
	}
	// Normal callers don't seed matched works.
	plain := seed
	plain.FillMissing, plain.PageCount, plain.Publisher = false, nil, ""
	if _, err := store.CommitWork(ctx, user, plain); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.GetWork(ctx, user, work.ID); got.Editions[0].Format != "unknown" || got.Editions[0].PublishedYear != nil {
		t.Fatalf("non-import commit seeded edition: %+v", got.Editions)
	}
	for range 2 {
		if res, err := store.CommitWork(ctx, user, seed); err != nil || res.Created {
			t.Fatalf("seed commit res=%+v err=%v", res, err)
		}
	}
	got, err := store.GetWork(ctx, user, work.ID)
	if err != nil || len(got.Editions) != 1 {
		t.Fatalf("editions = %+v, err=%v", got, err)
	}
	ed := got.Editions[0]
	if *got.FirstPublishedYear != 1999 || *ed.PageCount != 120 || ed.Publisher != "Ace" || ed.Format != "hardcover" || *ed.PublishedYear != 2005 {
		t.Fatalf("locked fields clobbered or missing fields unseeded: year=%v edition=%+v", *got.FirstPublishedYear, ed)
	}

	// Identifierless work: one edition, reused on retry; a later ISBN adds a searchable edition.
	fresh := CreateWorkInput{Title: "Fresh", Authors: []string{"Writer"}, Format: "paperback", FillMissing: true}
	freshRes, err := store.CommitWork(ctx, user, fresh)
	if err != nil {
		t.Fatal(err)
	}
	fresh.FirstPublishedYear = ptr(1965)
	if _, err := store.CommitWork(ctx, user, fresh); err != nil {
		t.Fatal(err)
	}
	fresh.ISBN = "9780441172719"
	if _, err := store.CommitWork(ctx, user, fresh); err != nil {
		t.Fatal(err)
	}
	got, err = store.GetWork(ctx, user, freshRes.WorkID)
	if err != nil || len(got.Editions) != 2 || *got.FirstPublishedYear != 1965 || got.Editions[0].Format != "paperback" {
		t.Fatalf("identifierless fill = %+v, err=%v", got, err)
	}
	hits, _, err := store.ListWorks(ctx, user, ListFilter{Query: "9780441172719"})
	if err != nil || len(hits) != 1 || hits[0].ID != freshRes.WorkID {
		t.Fatalf("FTS isbn search = %+v, err=%v", hits, err)
	}
}

func TestCatalogImportFillMissingPageLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user := catalogFixture(t)
	ptr := func(v int) *int { return &v }
	findEdition := func(editions []Edition, id string) (Edition, bool) {
		for _, ed := range editions {
			if ed.ID == id {
				return ed, true
			}
		}
		return Edition{}, false
	}

	// Manually locked page_count on an ISBN-less edition survives a FillMissing import
	// that attaches a higher-priority ISBN edition with a different page count.
	locked, err := store.CreateWork(ctx, user, CreateWorkInput{
		Title: "Locked Pages", Authors: []string{"Writer"}, Format: "paperback",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateWork(ctx, user, locked.ID, UpdateWorkInput{PageCount: ptr(120)}); err != nil {
		t.Fatal(err)
	}
	res, err := store.CommitWork(ctx, user, CreateWorkInput{
		Title: "Locked Pages", Authors: []string{"Writer"}, ISBN: "9780441172719",
		Format: "hardcover", Publisher: "Ace", EditionPublishedYear: ptr(2005),
		Language: "en", PageCount: ptr(350), FillMissing: true,
	})
	if err != nil || res.Created || res.WorkID != locked.ID || res.EditionID == "" {
		t.Fatalf("locked FillMissing commit = %+v, err=%v", res, err)
	}
	got, err := store.GetWork(ctx, user, locked.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Editions) != 2 {
		t.Fatalf("locked editions len = %d, want 2: %+v", len(got.Editions), got.Editions)
	}
	added, ok := findEdition(got.Editions, res.EditionID)
	if !ok || added.ISBN13 != "9780441172719" || added.Format != "hardcover" || added.Publisher != "Ace" ||
		added.PublishedYear == nil || *added.PublishedYear != 2005 || added.Language != "en" || added.PageCount != nil {
		t.Fatalf("new ISBN edition = %+v (found=%v), want identifier/metadata kept and PageCount nil", added, ok)
	}
	if got.PageCount == nil || *got.PageCount != 120 {
		t.Fatalf("locked GetWork PageCount = %v, want 120", got.PageCount)
	}
	summaries, total, err := store.ListWorks(ctx, user, ListFilter{Query: "9780441172719"})
	if err != nil || total != 1 || len(summaries) != 1 || summaries[0].ID != locked.ID || summaries[0].PageCount == nil || *summaries[0].PageCount != 120 {
		t.Fatalf("locked ListWorks summary = %+v total=%d err=%v, want PageCount 120", summaries, total, err)
	}

	// Unlocked work still seeds incoming page count onto the new ISBN edition.
	unlocked, err := store.CreateWork(ctx, user, CreateWorkInput{
		Title: "Unlocked Pages", Authors: []string{"Writer"}, Format: "paperback", PageCount: ptr(120),
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err = store.CommitWork(ctx, user, CreateWorkInput{
		Title: "Unlocked Pages", Authors: []string{"Writer"}, ISBN: "9780441013593",
		Format: "hardcover", PageCount: ptr(350), FillMissing: true,
	})
	if err != nil || res.Created || res.WorkID != unlocked.ID || res.EditionID == "" {
		t.Fatalf("unlocked FillMissing commit = %+v, err=%v", res, err)
	}
	got, err = store.GetWork(ctx, user, unlocked.ID)
	if err != nil || len(got.Editions) != 2 {
		t.Fatalf("unlocked work = %+v, err=%v", got, err)
	}
	added, ok = findEdition(got.Editions, res.EditionID)
	if !ok || added.ISBN13 != "9780441013593" || added.PageCount == nil || *added.PageCount != 350 {
		t.Fatalf("unlocked new ISBN edition = %+v (found=%v), want PageCount 350", added, ok)
	}
	if got.PageCount == nil || *got.PageCount != 350 {
		t.Fatalf("unlocked GetWork PageCount = %v, want 350", got.PageCount)
	}
}

func TestCommitWorkReturnsEditionID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user := catalogFixture(t)

	// Initial work creation returns the newly created edition ID.
	first, err := store.CommitWork(ctx, user, CreateWorkInput{
		Title: "Dune", Authors: []string{"Frank Herbert"}, ISBN: "9780441172719", Format: "hardcover",
	})
	if err != nil || !first.Created || first.WorkID == "" || first.EditionID == "" {
		t.Fatalf("first commit = %+v, err=%v", first, err)
	}

	// Matching the same ISBN returns the existing edition ID.
	matchedFirst, err := store.CommitWork(ctx, user, CreateWorkInput{
		Title: "Dune", Authors: []string{"Frank Herbert"}, ISBN: "9780441172719", FillMissing: true,
	})
	if err != nil || matchedFirst.Created || matchedFirst.WorkID != first.WorkID || matchedFirst.EditionID != first.EditionID {
		t.Fatalf("match first = %+v, want work=%s edition=%s err=%v", matchedFirst, first.WorkID, first.EditionID, err)
	}

	// A new ISBN on the existing work returns the newly-added edition ID.
	added, err := store.CommitWork(ctx, user, CreateWorkInput{
		Title: "Dune", Authors: []string{"Frank Herbert"}, ISBN: "9780441013593", Format: "paperback",
	})
	if err != nil || added.Created || added.WorkID != first.WorkID || added.EditionID == "" || added.EditionID == first.EditionID {
		t.Fatalf("added edition = %+v, first=%+v err=%v", added, first, err)
	}

	// Matching the later ISBN edition returns that edition ID (with or without FillMissing).
	for _, fill := range []bool{false, true} {
		matchedSecond, err := store.CommitWork(ctx, user, CreateWorkInput{
			Title: "Dune", Authors: []string{"Frank Herbert"}, ISBN: "9780441013593", FillMissing: fill,
		})
		if err != nil || matchedSecond.Created || matchedSecond.WorkID != first.WorkID || matchedSecond.EditionID != added.EditionID {
			t.Fatalf("match second (fill=%v) = %+v, want edition=%s err=%v", fill, matchedSecond, added.EditionID, err)
		}
	}

	detail, err := store.GetWork(ctx, user, first.WorkID)
	if err != nil || len(detail.Editions) != 2 {
		t.Fatalf("detail editions = %+v, err=%v", detail, err)
	}
}

func TestUpdateWorkISBNValidation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user := catalogFixture(t)

	strPtr := func(v string) *string { return &v }

	work, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Dune", ISBN: "9780441172719"})
	if err != nil {
		t.Fatal(err)
	}

	// Malformed ISBN returns ErrInvalidInput and rolls back prior edits in the tx.
	if _, err := store.UpdateWork(ctx, user, work.ID, UpdateWorkInput{
		Title: strPtr("Renamed"),
		ISBN:  strPtr("not-an-isbn"),
	}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("malformed ISBN err = %v, want ErrInvalidInput", err)
	}
	got, err := store.GetWork(ctx, user, work.ID)
	if err != nil || got.Title != "Dune" || got.Editions[0].ISBN10 != "0441172717" || got.Editions[0].ISBN13 != "9780441172719" {
		t.Fatalf("after invalid ISBN: work=%+v editions=%+v err=%v", got, got.Editions, err)
	}

	// Empty/whitespace ISBN explicitly clears both isbn10 and isbn13.
	if _, err := store.UpdateWork(ctx, user, work.ID, UpdateWorkInput{ISBN: strPtr("  ")}); err != nil {
		t.Fatalf("clear ISBN err = %v", err)
	}
	got, err = store.GetWork(ctx, user, work.ID)
	if err != nil || got.Editions[0].ISBN10 != "" || got.Editions[0].ISBN13 != "" {
		t.Fatalf("after clear ISBN: editions=%+v err=%v", got.Editions, err)
	}

	// Valid ISBN sets both isbn10 and isbn13.
	if _, err := store.UpdateWork(ctx, user, work.ID, UpdateWorkInput{ISBN: strPtr("0-441-17271-7")}); err != nil {
		t.Fatalf("set valid ISBN err = %v", err)
	}
	got, err = store.GetWork(ctx, user, work.ID)
	if err != nil || got.Editions[0].ISBN10 != "0441172717" || got.Editions[0].ISBN13 != "9780441172719" {
		t.Fatalf("after valid ISBN: editions=%+v err=%v", got.Editions, err)
	}

	// Insert path (work with no edition) also rejects malformed ISBN without creating an edition.
	bare, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Bare"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateWork(ctx, user, bare.ID, UpdateWorkInput{ISBN: strPtr("not-an-isbn")}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("insert malformed ISBN err = %v, want ErrInvalidInput", err)
	}
	gotBare, err := store.GetWork(ctx, user, bare.ID)
	if err != nil || len(gotBare.Editions) != 0 {
		t.Fatalf("after invalid insert ISBN: editions=%+v err=%v", gotBare.Editions, err)
	}
	if _, err := store.UpdateWork(ctx, user, bare.ID, UpdateWorkInput{ISBN: strPtr("9780441478125")}); err != nil {
		t.Fatalf("insert valid ISBN err = %v", err)
	}
	gotBare, err = store.GetWork(ctx, user, bare.ID)
	if err != nil || len(gotBare.Editions) != 1 || gotBare.Editions[0].ISBN10 != "0441478123" || gotBare.Editions[0].ISBN13 != "9780441478125" {
		t.Fatalf("after valid insert ISBN: editions=%+v err=%v", gotBare.Editions, err)
	}
}

func TestUpdateWorkDuplicateISBNRollsBack(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		targetISBN string
		dupISBN    string
	}{
		{name: "existing edition duplicate ISBN-13", targetISBN: "9780441478125", dupISBN: "9780441172719"},
		{name: "existing edition duplicate ISBN-10", targetISBN: "9780441478125", dupISBN: "0-441-17271-7"},
		{name: "new edition duplicate ISBN-13", targetISBN: "", dupISBN: "9780441172719"},
		{name: "new edition duplicate ISBN-10", targetISBN: "", dupISBN: "0-441-17271-7"},
	}

	assertWorkUnchanged := func(t *testing.T, label string, before, after *WorkDetail) {
		t.Helper()
		authorNames := func(w *WorkDetail) []string {
			out := make([]string, len(w.Authors))
			for i, a := range w.Authors {
				out[i] = a.Name
			}
			return out
		}
		seriesNames := func(w *WorkDetail) []string {
			out := make([]string, len(w.Series))
			for i, s := range w.Series {
				out[i] = s.Name
			}
			return out
		}
		if after.Title != before.Title ||
			!slices.Equal(authorNames(after), authorNames(before)) ||
			!slices.Equal(seriesNames(after), seriesNames(before)) ||
			!slices.Equal(after.Genres, before.Genres) ||
			!slices.Equal(after.MetadataOverrides, before.MetadataOverrides) ||
			len(after.Editions) != len(before.Editions) {
			t.Fatalf("%s changed after rollback: before=%+v after=%+v", label, before, after)
		}
		for i := range before.Editions {
			if after.Editions[i].ID != before.Editions[i].ID ||
				after.Editions[i].ISBN10 != before.Editions[i].ISBN10 ||
				after.Editions[i].ISBN13 != before.Editions[i].ISBN13 {
				t.Fatalf("%s edition %d changed: before=%+v after=%+v", label, i, before.Editions[i], after.Editions[i])
			}
		}
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store, user := catalogFixture(t)
			strPtr := func(v string) *string { return &v }

			owner, err := store.CreateWork(ctx, user, CreateWorkInput{
				Title:      "Owner Book",
				Authors:    []string{"Owner Writer"},
				SeriesName: "Owner Saga",
				ISBN:       "9780441172719",
			})
			if err != nil {
				t.Fatal(err)
			}
			target, err := store.CreateWork(ctx, user, CreateWorkInput{
				Title:      "Target Book",
				Authors:    []string{"Target Writer"},
				SeriesName: "Target Saga",
				ISBN:       tc.targetISBN,
			})
			if err != nil {
				t.Fatal(err)
			}

			ownerBefore, err := store.GetWork(ctx, user, owner.ID)
			if err != nil {
				t.Fatal(err)
			}
			targetBefore, err := store.GetWork(ctx, user, target.ID)
			if err != nil {
				t.Fatal(err)
			}

			editedGenres := []string{"Edited Genre"}
			_, err = store.UpdateWork(ctx, user, target.ID, UpdateWorkInput{
				Title:      strPtr("Renamed Target"),
				SetAuthors: true,
				Authors:    []string{"Edited Writer"},
				SeriesName: strPtr("Edited Saga"),
				Genres:     &editedGenres,
				ISBN:       strPtr(tc.dupISBN),
			})
			if err == nil {
				t.Fatalf("expected error on duplicate ISBN %q", tc.dupISBN)
			}
			if !errors.Is(err, ErrConflict) {
				t.Fatalf("duplicate ISBN err = %v, want ErrConflict", err)
			}
			if !strings.Contains(err.Error(), "9780441172719") || strings.Contains(err.Error(), "UNIQUE constraint") {
				t.Fatalf("duplicate ISBN err = %q, want clear message naming 9780441172719", err.Error())
			}

			ownerAfter, err := store.GetWork(ctx, user, owner.ID)
			if err != nil {
				t.Fatal(err)
			}
			targetAfter, err := store.GetWork(ctx, user, target.ID)
			if err != nil {
				t.Fatal(err)
			}
			assertWorkUnchanged(t, "owner", ownerBefore, ownerAfter)
			assertWorkUnchanged(t, "target", targetBefore, targetAfter)

			for _, check := range []struct {
				query  string
				wantID string
			}{
				{query: "Renamed Target"},
				{query: "Edited Writer"},
				{query: "Edited Saga"},
				{query: "Target Book", wantID: target.ID},
				{query: "Target Writer", wantID: target.ID},
				{query: "Target Saga", wantID: target.ID},
				{query: "Owner Book", wantID: owner.ID},
				{query: "9780441172719", wantID: owner.ID},
				{query: "0441172717", wantID: owner.ID},
			} {
				hits, total, err := store.ListWorks(ctx, user, ListFilter{Query: check.query})
				if err != nil {
					t.Fatalf("search %q: %v", check.query, err)
				}
				if check.wantID == "" {
					if total != 0 || len(hits) != 0 {
						t.Fatalf("search %q: want 0 hits, got total=%d hits=%+v", check.query, total, hits)
					}
					continue
				}
				if total != 1 || len(hits) != 1 || hits[0].ID != check.wantID {
					t.Fatalf("search %q: want work %s, got total=%d hits=%+v", check.query, check.wantID, total, hits)
				}
			}
		})
	}
}

// settle completes any pending enrichment with a cover and description so no revisit is scheduled.
func settle(t *testing.T, store *Store, workID string) enrichRow {
	t.Helper()
	p := pendingSnapshot(t, store, workID)
	if committed, err := store.ApplyEnrichment(context.Background(), p, &CandidateBook{Description: "Desc"}, "c.png", ""); !committed || err != nil {
		t.Fatal(committed, err)
	}
	return readEnrichRow(t, store, workID)
}

func TestUpdateWorkRequiresVisibleWork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	authStore := auth.NewStore(conn)
	alice, err := authStore.SetupAdmin(ctx, "alice@example.test", "Alice", "password123")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := authStore.CreateUser(ctx, "bob@example.test", "Bob", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(conn, filepath.Join(dir, "covers"))

	// Wishlist-only work created by Alice (no copies, no Bob state).
	work, err := store.CreateWork(ctx, alice.ID, CreateWorkInput{
		Title:       "Alice Wishlist",
		Authors:     []string{"Original Author"},
		Description: "Original description",
		SeriesName:  "Original Series",
		ISBN:        "9780441172719",
	})
	if err != nil {
		t.Fatal(err)
	}
	enrichBefore := readEnrichRow(t, store, work.ID)

	title := "Hijacked Title"
	desc := "Hijacked description"
	series := "Hijacked Series"
	isbn := "9780316769488"
	genres := []string{"Hijacked"}
	pages := 999
	if _, err := store.UpdateWork(ctx, bob.ID, work.ID, UpdateWorkInput{
		Title:       &title,
		Description: &desc,
		SetAuthors:  true,
		Authors:     []string{"Hijacked Author"},
		SeriesName:  &series,
		Genres:      &genres,
		ISBN:        &isbn,
		PageCount:   &pages,
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob UpdateWork on alice wishlist = %v, want ErrNotFound", err)
	}

	got, err := store.GetWork(ctx, alice.ID, work.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "Alice Wishlist" ||
		got.Description != "Original description" ||
		len(got.Authors) != 1 || got.Authors[0].Name != "Original Author" ||
		len(got.Series) != 1 || got.Series[0].Name != "Original Series" ||
		len(got.Genres) != 0 ||
		len(got.MetadataOverrides) != 0 ||
		len(got.Editions) != 1 || got.Editions[0].ISBN13 != "9780441172719" || got.Editions[0].PageCount != nil {
		t.Fatalf("alice wishlist mutated after rejected UpdateWork: %+v editions=%+v", got, got.Editions)
	}
	if enrichAfter := readEnrichRow(t, store, work.ID); enrichAfter != enrichBefore {
		t.Fatalf("enrichment row changed after rejected UpdateWork: before=%+v after=%+v", enrichBefore, enrichAfter)
	}

	if _, err := store.UpdateWork(ctx, alice.ID, "nonexistent-work", UpdateWorkInput{Title: &title}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UpdateWork nonexistent = %v, want ErrNotFound", err)
	}
}

func TestUpdateWorkISBNConflictLegacyISBN10Only(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user := catalogFixture(t)

	owner, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Owner"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO editions (id, work_id, isbn10, isbn13, format, title, created_at) VALUES (?, ?, '0441172717', '', 'unknown', 'Owner', 0)`, db.NewID(), owner.ID); err != nil {
		t.Fatal(err)
	}
	target, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Target"})
	if err != nil {
		t.Fatal(err)
	}
	dup := "9780441172719"
	_, err = store.UpdateWork(ctx, user, target.ID, UpdateWorkInput{ISBN: &dup})
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "0441172717") {
		t.Fatalf("legacy isbn10-only conflict err = %v, want ErrConflict naming 0441172717", err)
	}
}

func TestPatchISBNRequeuesEnrichment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user, _ := clockStore(t)
	w, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Patched", ISBN: "9780441172719"})
	if err != nil {
		t.Fatal(err)
	}
	before := settle(t, store, w.ID)
	if _, err := store.db.Exec(`UPDATE works SET enrichment_attempts = 9, enrichment_revisits = 9 WHERE id = ?`, w.ID); err != nil {
		t.Fatal(err)
	}
	for _, isbn := range []string{"978-0-441-17271-9", "0441172717", ""} {
		got, err := store.UpdateWork(ctx, user, w.ID, UpdateWorkInput{ISBN: &isbn})
		if err != nil {
			t.Fatalf("isbn %q: %v", isbn, err)
		}
		if got.EnrichmentStatus != "complete" {
			t.Fatalf("isbn %q: status=%q err=%v", isbn, got.EnrichmentStatus, err)
		}
	}
	other := "9780765326355"
	got, err := store.UpdateWork(ctx, user, w.ID, UpdateWorkInput{ISBN: &other})
	if err != nil {
		t.Fatal(err)
	}
	if got.EnrichmentStatus != "pending" {
		t.Fatalf("new isbn status=%q err=%v", got.EnrichmentStatus, err)
	}
	if r := readEnrichRow(t, store, w.ID); r.attempts != 0 || r.revisits != 0 || r.generation <= before.generation {
		t.Fatalf("requeued row=%+v before=%+v", r, before)
	}
	if p := pendingSnapshot(t, store, w.ID); p.ISBN13 != other {
		t.Fatalf("snapshot isbn=%q", p.ISBN13)
	}

	// A work without editions gains one through PATCH.
	bare, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Bare"})
	if err != nil {
		t.Fatal(err)
	}
	settle(t, store, bare.ID)
	third := "9780316769488"
	got, err = store.UpdateWork(ctx, user, bare.ID, UpdateWorkInput{ISBN: &third})
	if err != nil {
		t.Fatal(err)
	}
	if got.EnrichmentStatus != "pending" {
		t.Fatalf("bare work status=%q", got.EnrichmentStatus)
	}
}

func TestCommitWorkNewISBNEditionRequeuesEnrichment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user, _ := clockStore(t)
	in := CreateWorkInput{Title: "Dune", Authors: []string{"Frank Herbert"}}
	res, err := store.CommitWork(ctx, user, in)
	if err != nil || !res.EnrichmentPending {
		t.Fatalf("create res=%+v err=%v", res, err)
	}
	before := settle(t, store, res.WorkID)
	if res, err = store.CommitWork(ctx, user, in); err != nil || res.EnrichmentPending {
		t.Fatalf("identifierless re-commit res=%+v err=%v", res, err)
	}
	in.ISBN = "9780441172719"
	res, err = store.CommitWork(ctx, user, in)
	if err != nil || res.Created || !res.EnrichmentPending {
		t.Fatalf("new isbn res=%+v err=%v", res, err)
	}
	if r := readEnrichRow(t, store, res.WorkID); r.status != "pending" || r.generation <= before.generation {
		t.Fatalf("row=%+v before=%+v", r, before)
	}
	settle(t, store, res.WorkID)
	if res, err = store.CommitWork(ctx, user, in); err != nil || res.EnrichmentPending {
		t.Fatalf("same isbn re-commit res=%+v err=%v", res, err)
	}
}

func TestCatalogImportFillMissingSeriesGuards(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user := catalogFixture(t)
	f := func(v float64) *float64 { return &v }
	i := func(v int) *int { return &v }

	// 1. Unlocked work with no series (and no edition) gets seeded and indexed in works_fts.
	empty, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Seed Me", Authors: []string{"Writer"}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := store.CommitWork(ctx, user, CreateWorkInput{
		Title: "Seed Me", Authors: []string{"Writer"},
		SeriesName: "!!!", SeriesPosition: f(1), FillMissing: true,
	})
	if err != nil || res.Created || res.WorkID != empty.ID {
		t.Fatalf("punct-only series commit = %+v, err=%v", res, err)
	}
	if got, _ := store.GetWork(ctx, user, empty.ID); len(got.Series) != 0 {
		t.Fatalf("punct-only series attached: %+v", got.Series)
	}
	res, err = store.CommitWork(ctx, user, CreateWorkInput{
		Title: "Seed Me", Authors: []string{"Writer"},
		SeriesName: "Crawler Saga", SeriesPosition: f(2.5), FillMissing: true,
	})
	if err != nil || res.Created || res.WorkID != empty.ID {
		t.Fatalf("seed series commit = %+v, err=%v", res, err)
	}
	if got, _ := store.GetWork(ctx, user, empty.ID); len(got.Series) != 1 || got.Series[0].Name != "Crawler Saga" || got.Series[0].Position == nil || *got.Series[0].Position != 2.5 {
		t.Fatalf("seeded series = %+v", got.Series)
	}
	if hits, _, err := store.ListWorks(ctx, user, ListFilter{Query: "Crawler Saga"}); err != nil || len(hits) != 1 || hits[0].ID != empty.ID {
		t.Fatalf("FTS series search after FillMissing = %+v, err=%v", hits, err)
	}

	// 2. Existing unlocked series is never overwritten or augmented by FillMissing.
	if res, err := store.CommitWork(ctx, user, CreateWorkInput{
		Title: "Seed Me", Authors: []string{"Writer"},
		SeriesName: "Other Saga", SeriesPosition: f(9), FillMissing: true,
	}); err != nil || res.Created || res.WorkID != empty.ID {
		t.Fatalf("existing series FillMissing = %+v, err=%v", res, err)
	}
	if got, _ := store.GetWork(ctx, user, empty.ID); len(got.Series) != 1 || got.Series[0].Name != "Crawler Saga" || *got.Series[0].Position != 2.5 {
		t.Fatalf("existing unlocked series altered: %+v", got.Series)
	}
	if hits, _, err := store.ListWorks(ctx, user, ListFilter{Query: "Other Saga"}); err != nil || len(hits) != 0 {
		t.Fatalf("FTS indexed skipped series: %+v, err=%v", hits, err)
	}

	// 3. Manually cleared (locked) series stays empty under FillMissing.
	cleared, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Cleared", Authors: []string{"Writer"}, SeriesName: "Old Saga", SeriesPosition: f(1)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateWork(ctx, user, cleared.ID, UpdateWorkInput{ClearSeries: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CommitWork(ctx, user, CreateWorkInput{
		Title: "Cleared", Authors: []string{"Writer"},
		SeriesName: "New Saga", SeriesPosition: f(1), FillMissing: true,
	}); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.GetWork(ctx, user, cleared.ID); len(got.Series) != 0 {
		t.Fatalf("cleared locked series overwritten: %+v", got.Series)
	}
	if hits, _, err := store.ListWorks(ctx, user, ListFilter{Query: "New Saga"}); err != nil || len(hits) != 0 {
		t.Fatalf("FTS indexed locked-cleared series: %+v, err=%v", hits, err)
	}

	// 4. Manually repositioned (locked) series stays as edited under FillMissing.
	repositioned, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Repositioned", Authors: []string{"Writer"}, SeriesName: "Saga", SeriesPosition: f(1)})
	if err != nil {
		t.Fatal(err)
	}
	sameName := "Saga"
	if _, err := store.UpdateWork(ctx, user, repositioned.ID, UpdateWorkInput{SeriesName: &sameName, SeriesPosition: f(3.5)}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CommitWork(ctx, user, CreateWorkInput{
		Title: "Repositioned", Authors: []string{"Writer"},
		SeriesName: "Saga", SeriesPosition: f(1), FillMissing: true,
	}); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.GetWork(ctx, user, repositioned.ID); len(got.Series) != 1 || got.Series[0].Position == nil || *got.Series[0].Position != 3.5 {
		t.Fatalf("locked repositioned series overwritten: %+v", got.Series)
	}

	// 5. Non-FillMissing callers still attach series on matched works.
	if _, err := store.CommitWork(ctx, user, CreateWorkInput{
		Title: "Seed Me", Authors: []string{"Writer"}, SeriesName: "Direct Attach", SeriesPosition: f(4),
	}); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.GetWork(ctx, user, empty.ID); len(got.Series) != 2 || !slices.ContainsFunc(got.Series, func(series SeriesRef) bool {
		return series.Name == "Direct Attach" && series.Position != nil && *series.Position == 4
	}) {
		t.Fatalf("non-FillMissing attach failed: %+v", got.Series)
	}

	// 6. Failure during FillMissing series seeding rolls back concurrent year/edition updates.
	atomic, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Atomic Seed", Authors: []string{"Writer"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `CREATE TRIGGER block_seed_series BEFORE INSERT ON work_series
		BEGIN SELECT RAISE(ABORT, 'series blocked'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CommitWork(ctx, user, CreateWorkInput{
		Title: "Atomic Seed", Authors: []string{"Writer"}, FirstPublishedYear: i(2020),
		SeriesName: "Rollback Saga", SeriesPosition: f(1), Format: "hardcover", FillMissing: true,
	}); err == nil {
		t.Fatal("expected error from blocked work_series insert")
	}
	if got, _ := store.GetWork(ctx, user, atomic.ID); got.FirstPublishedYear != nil || len(got.Editions) != 0 || len(got.Series) != 0 {
		t.Fatalf("partial FillMissing state persisted after rollback: %+v", got)
	}
}

func TestUpdateWorkInvalidTitleOrSeriesRollsBack(t *testing.T) {
	t.Parallel()
	strPtr := func(v string) *string { return &v }
	cases := []struct {
		name string
		in   UpdateWorkInput
	}{
		{name: "empty title", in: UpdateWorkInput{Title: strPtr("")}},
		{name: "whitespace title", in: UpdateWorkInput{Title: strPtr(" \t ")}},
		{name: "punctuation-only series", in: UpdateWorkInput{SeriesName: strPtr("!!!")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store, user := catalogFixture(t)
			position := 1.0
			created, err := store.CreateWork(ctx, user, CreateWorkInput{
				Title:          "Old Title",
				Authors:        []string{"Old Author"},
				Description:    "Old description",
				SeriesName:     "Old Saga",
				SeriesPosition: &position,
			})
			if err != nil {
				t.Fatal(err)
			}
			before, err := store.GetWork(ctx, user, created.ID)
			if err != nil {
				t.Fatal(err)
			}

			in := tc.in
			if in.Title == nil {
				in.Title = strPtr("New Title")
			}
			in.Description = strPtr("New description")
			in.SetAuthors = true
			in.Authors = []string{"New Author"}
			if _, err := store.UpdateWork(ctx, user, created.ID, in); !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("UpdateWork error = %v; want ErrInvalidInput", err)
			}

			after, err := store.GetWork(ctx, user, created.ID)
			if err != nil {
				t.Fatal(err)
			}
			authorNames := func(w *WorkDetail) []string {
				out := make([]string, len(w.Authors))
				for i, a := range w.Authors {
					out[i] = a.Name
				}
				return out
			}
			seriesKeys := func(w *WorkDetail) []string {
				out := make([]string, len(w.Series))
				for i, s := range w.Series {
					out[i] = s.Name + "|" + s.PositionLabel
				}
				return out
			}
			if after.Title != "Old Title" || after.Description != before.Description ||
				!slices.Equal(authorNames(after), []string{"Old Author"}) ||
				!slices.Equal(seriesKeys(after), seriesKeys(before)) || len(after.Series) != 1 ||
				!slices.Equal(after.MetadataOverrides, before.MetadataOverrides) {
				t.Fatalf("work changed after rollback: before=%+v after=%+v", before, after)
			}

			var rawOverrides string
			if err := store.db.QueryRowContext(ctx, `SELECT metadata_overrides_json FROM works WHERE id = ?`, created.ID).Scan(&rawOverrides); err != nil {
				t.Fatal(err)
			}
			if want := encodeStringSlice(before.MetadataOverrides); rawOverrides != want {
				t.Fatalf("metadata_overrides_json = %q; want %q", rawOverrides, want)
			}

			found, err := store.SearchWorks(ctx, user, ListFilter{Query: "Old Saga"}, SearchProviders{})
			if err != nil || len(found.Works) != 1 || found.Works[0].ID != created.ID {
				t.Fatalf("search for old series: %+v err=%v", found, err)
			}
			stale, err := store.SearchWorks(ctx, user, ListFilter{Query: "New Author"}, SearchProviders{})
			if err != nil || len(stale.Works) != 0 {
				t.Fatalf("search for rolled-back author: %+v err=%v", stale, err)
			}
		})
	}
}

func TestCommitWorkMatchedSeriesLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user := catalogFixture(t)
	pos := func(v float64) *float64 { return &v }
	for _, clear := range []bool{true, false} {
		title := "Locked position"
		if clear {
			title = "Locked clear"
		}
		work, err := store.CreateWork(ctx, user, CreateWorkInput{Title: title, SeriesName: "Saga", SeriesPosition: pos(1)})
		if err != nil {
			t.Fatal(err)
		}
		name := "Saga"
		edit := UpdateWorkInput{SeriesName: &name, SeriesPosition: pos(3)}
		if clear {
			edit = UpdateWorkInput{ClearSeries: true}
		}
		if _, err := store.UpdateWork(ctx, user, work.ID, edit); err != nil {
			t.Fatal(err)
		}
		res, err := store.CommitWork(ctx, user, CreateWorkInput{Title: title, SeriesName: "Saga", SeriesPosition: pos(9), Publisher: "Publisher", Format: "hardcover"})
		if err != nil || res.Created || res.WorkID != work.ID || res.EditionID == "" {
			t.Fatalf("matched add: %+v, %v", res, err)
		}
		got, err := store.GetWork(ctx, user, work.ID)
		if err != nil {
			t.Fatal(err)
		}
		if clear && len(got.Series) != 0 {
			t.Fatalf("cleared series restored: %+v", got.Series)
		}
		if !clear && (len(got.Series) != 1 || got.Series[0].Position == nil || *got.Series[0].Position != 3 || got.Series[0].PositionLabel != "3") {
			t.Fatalf("locked series changed: %+v", got.Series)
		}
	}
}
