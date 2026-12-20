package library

import (
	"context"
	"path/filepath"
	"slices"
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
	if err := store.ApplyEnrichment(ctx, work.ID, &CandidateBook{PageCount: &other}, "", ""); err != nil {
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
	if err := store.ApplyEnrichment(ctx, work.ID, candidate, "", ""); err != nil {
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
	matched, by, err := store.FindWorkByMatch(ctx, "", "", "", work.Title, "Newwriter")
	if err != nil || matched != work.ID || by != "title_author" {
		t.Fatalf("new author match = %q by %q, err=%v", matched, by, err)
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
	if err := store.ApplyEnrichment(ctx, work.ID, candidate, "", ""); err == nil {
		t.Fatal("expected series insert error")
	}
	work, err = store.GetWork(ctx, user, work.ID)
	if err != nil || len(work.Authors) != 0 || len(work.Series) != 0 || work.EnrichmentStatus != "pending" {
		t.Fatalf("partial enrichment after failure: %+v err=%v", work, err)
	}
}
