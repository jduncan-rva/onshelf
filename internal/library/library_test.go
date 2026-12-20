package library

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
)

type fakeResolver struct {
	byISBN map[string]*CandidateBook
}

func (f fakeResolver) LookupISBN(_ context.Context, isbn string) (*CandidateBook, error) {
	_, i13, _ := NormalizeISBN(isbn)
	if c, ok := f.byISBN[i13]; ok {
		return c, nil
	}
	return f.byISBN[isbn], nil
}

func TestNormalizeISBN(t *testing.T) {
	t.Parallel()
	i10, i13, ok := NormalizeISBN("0-441-17271-7")
	if !ok || i10 != "0441172717" || i13 != "9780441172719" {
		t.Fatalf("got (%q, %q, %v)", i10, i13, ok)
	}
	i10b, i13b, ok := NormalizeISBN("978-0-441-17271-9")
	if !ok || i10b != "0441172717" || i13b != "9780441172719" {
		t.Fatalf("got (%q, %q, %v)", i10b, i13b, ok)
	}
	if _, _, ok := NormalizeISBN("not-an-isbn"); ok {
		t.Fatal("expected invalid ISBN")
	}
}

func TestWorkLevelCheckSeriesGapsAndStats(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	authStore := auth.NewStore(conn)
	user, err := authStore.SetupAdmin(context.Background(), "reader@example.test", "Reader", "password123")
	if err != nil {
		t.Fatalf("setup admin: %v", err)
	}
	store := NewStore(conn, filepath.Join(dir, "covers"))
	store.now = func() time.Time { return time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC) }
	ctx := context.Background()

	pos1 := 1.0
	pos2 := 2.0
	pos25 := 2.5
	pos4 := 4.0
	pages := 658
	rating := 4.75

	w1, err := store.CreateWork(ctx, user.ID, CreateWorkInput{
		Title:              "Dune",
		Authors:            []string{"Frank Herbert"},
		ISBN:               "9780441172719",
		OpenLibraryWorkKey: "/works/OL893415W",
		SeriesName:         "Dune Chronicles",
		SeriesPosition:     &pos1,
		Format:             "hardcover",
		PageCount:          &pages,
		Owned:              true,
		Status:             "tbr",
		Rating:             &rating,
	})
	if err != nil {
		t.Fatalf("create dune: %v", err)
	}
	if _, err := store.CreateWork(ctx, user.ID, CreateWorkInput{
		Title:          "Dune Messiah",
		Authors:        []string{"Frank Herbert"},
		SeriesName:     "Dune Chronicles",
		SeriesPosition: &pos2,
		Owned:          true,
		Status:         "read",
	}); err != nil {
		t.Fatalf("create book 2: %v", err)
	}
	if _, err := store.CreateWork(ctx, user.ID, CreateWorkInput{
		Title:          "Dune Novella",
		Authors:        []string{"Frank Herbert"},
		SeriesName:     "Dune Chronicles",
		SeriesPosition: &pos25,
		Status:         "tbr",
	}); err != nil {
		t.Fatalf("create novella: %v", err)
	}
	if _, err := store.CreateWork(ctx, user.ID, CreateWorkInput{
		Title:          "God Emperor of Dune",
		Authors:        []string{"Frank Herbert"},
		SeriesName:     "Dune Chronicles",
		SeriesPosition: &pos4,
		Status:         "tbr",
	}); err != nil {
		t.Fatalf("create book 4: %v", err)
	}

	// Simulate scanning a DIFFERENT paperback ISBN in a bookstore that resolves to the same Open Library work key.
	res := fakeResolver{
		byISBN: map[string]*CandidateBook{
			"9780441013593": {
				Title:              "Dune",
				Authors:            []string{"Frank Herbert"},
				OpenLibraryWorkKey: "/works/OL893415W",
				ISBN13:             "9780441013593",
			},
		},
	}
	chk, err := store.CheckBook(ctx, user.ID, "978-0-441-01359-3", res)
	if err != nil {
		t.Fatalf("check book: %v", err)
	}
	if chk.Verdict != "owned_unread" || chk.Work == nil || chk.Work.ID != w1.ID {
		t.Fatalf("expected owned_unread match for Dune, got %+v", chk)
	}
	if chk.Headline != "Owned · Unread (on your TBR)" || strings.Contains(chk.Headline, " · ·") {
		t.Fatalf("unexpected headline %q", chk.Headline)
	}
	if len(chk.Work.Copies) != 1 || chk.Work.Copies[0].Format != "hardcover" || chk.Work.Copies[0].Quantity != 1 {
		t.Fatalf("unexpected copies: %+v", chk.Work.Copies)
	}
	if chk.MatchedBy != "work_openlibrary_work_key" {
		t.Fatalf("expected work_openlibrary_work_key match, got %q", chk.MatchedBy)
	}

	// Series gap check: 1, 2, 2.5, 4 -> missing integer position 3.
	seriesList, err := store.ListSeries(ctx, user.ID)
	if err != nil || len(seriesList) != 1 {
		t.Fatalf("expected 1 series, got %+v err=%v", seriesList, err)
	}
	if !reflect.DeepEqual(seriesList[0].MissingPositions, []int{3}) {
		t.Fatalf("expected missing [3], got %+v", seriesList[0].MissingPositions)
	}

	// Log a read run and check stats.
	if _, err := store.AddReadRun(ctx, user.ID, w1.ID, ReadRunInput{
		Format:     "hardcover",
		Status:     "finished",
		StartedAt:  "2026-05-01",
		FinishedAt: "2026-05-20",
		PagesRead:  &pages,
	}); err != nil {
		t.Fatalf("add read run: %v", err)
	}
	stats, err := store.Stats(ctx, user.ID, "2026")
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if stats.Summary.ReadThisYear != 1 || stats.Summary.PagesThisYear != 658 {
		t.Fatalf("unexpected yearly stats: %+v", stats.Summary)
	}
	if stats.BooksByMonth[4].Books != 1 || stats.BooksByMonth[4].Pages != 658 {
		t.Fatalf("expected May 2026 bucket populated, got %+v", stats.BooksByMonth[4])
	}

	// Manual override lock prevents enrichment overwrite.
	newDesc := "My custom synopsis"
	if _, err := store.UpdateWork(ctx, user.ID, w1.ID, UpdateWorkInput{Description: &newDesc}); err != nil {
		t.Fatalf("update work: %v", err)
	}
	if err := store.ApplyEnrichment(ctx, w1.ID, &CandidateBook{Description: "Upstream synopsis"}, "", ""); err != nil {
		t.Fatalf("apply enrichment: %v", err)
	}
	after, err := store.GetWork(ctx, user.ID, w1.ID)
	if err != nil || after.Description != "My custom synopsis" {
		t.Fatalf("manual override was clobbered: got %q (err=%v)", after.Description, err)
	}
}
