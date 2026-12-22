package library

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
)

func setupAuthorTestStore(t *testing.T) (*Store, string, string) {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	authStore := auth.NewStore(conn)
	u1, err := authStore.SetupAdmin(context.Background(), "alice@example.com", "Alice", "password123")
	if err != nil {
		t.Fatalf("setup admin: %v", err)
	}
	u2, err := authStore.CreateUser(context.Background(), "bob@example.com", "Bob", "password123", "member")
	if err != nil {
		t.Fatalf("create member: %v", err)
	}
	coversDir := filepath.Join(dir, "covers")
	if err := os.MkdirAll(coversDir, 0o755); err != nil {
		t.Fatalf("mkdir covers: %v", err)
	}
	return NewStore(conn, coversDir), u1.ID, u2.ID
}

func TestAuthorDetailVisibilityStatsAndSeries(t *testing.T) {
	t.Parallel()
	store, u1, u2 := setupAuthorTestStore(t)
	ctx := context.Background()

	pos1, pos2 := 1.0, 2.0
	rating4, rating5 := 4.0, 5.0
	y1, y2 := 1965, 1969

	w1, err := store.CreateWork(ctx, u1, CreateWorkInput{
		Title:              "Dune",
		Authors:            []string{"Frank Herbert"},
		FirstPublishedYear: &y1,
		SeriesName:         "Dune",
		SeriesPosition:     &pos1,
		Status:             "read",
		Rating:             &rating5,
		Owned:              true,
		Format:             "hardcover",
	})
	if err != nil {
		t.Fatalf("create w1: %v", err)
	}
	w2, err := store.CreateWork(ctx, u1, CreateWorkInput{
		Title:              "Dune Messiah",
		Authors:            []string{"Frank Herbert"},
		FirstPublishedYear: &y2,
		SeriesName:         "Dune",
		SeriesPosition:     &pos2,
		Status:             "tbr",
		Rating:             &rating4,
		Owned:              false,
	})
	if err != nil {
		t.Fatalf("create w2: %v", err)
	}
	authorID := w1.Authors[0].ID

	// Private-only author for u1 must return ErrNotFound for u2.
	wPriv, err := store.CreateWork(ctx, u1, CreateWorkInput{
		Title:   "Private Journal",
		Authors: []string{"Secret Writer"},
		Status:  "tbr",
		Owned:   false,
	})
	if err != nil {
		t.Fatalf("create private work: %v", err)
	}
	privAuthorID := wPriv.Authors[0].ID

	// Enrich Frank Herbert with bio & photo.
	photoName := "author-" + authorID + ".jpg"
	if err := os.WriteFile(filepath.Join(store.coversDir, photoName), []byte("img"), 0o644); err != nil {
		t.Fatalf("write photo: %v", err)
	}
	committed, err := store.ApplyAuthorEnrichment(ctx, PendingAuthor{ID: authorID, Name: "Frank Herbert"}, &CandidateAuthor{
		OpenLibraryAuthorKey: "OL79034A",
		Bio:                  "American science-fiction author.",
		ShortDescription:     "American science-fiction author (1920–1986)",
		BirthDate:            "1920",
		DeathDate:            "1986",
		WikidataID:           "Q7934",
		WikipediaURL:         "https://en.m.wikipedia.org/wiki/Frank_Herbert",
		WebsiteURL:           "https://dunenovels.com",
	}, photoName, "")
	if err != nil || !committed {
		t.Fatalf("apply enrichment: committed=%v err=%v", committed, err)
	}

	// Re-queueing and applying empty candidate must NOT wipe populated fields.
	if err := store.QueueAuthorEnrichment(ctx, authorID); err != nil {
		t.Fatalf("queue enrichment: %v", err)
	}
	if _, err := store.ApplyAuthorEnrichment(ctx, PendingAuthor{ID: authorID}, &CandidateAuthor{}, "", ""); err != nil {
		t.Fatalf("re-apply empty enrichment: %v", err)
	}

	// ListAuthors exposes photo_url and short_description.
	list, err := store.ListAuthors(ctx, u1)
	if err != nil {
		t.Fatalf("list authors: %v", err)
	}
	var found *AuthorListItem
	for i := range list {
		if list[i].ID == authorID {
			found = &list[i]
		}
	}
	if found == nil {
		t.Fatalf("author %s not in list", authorID)
	}
	if !found.HasPhoto || found.PhotoURL != "/api/v1/authors/"+authorID+"/photo" {
		t.Fatalf("unexpected photo fields: %+v", found)
	}
	if found.ShortDescription == "" {
		t.Fatalf("expected short_description in list item")
	}

	// GetAuthor for u1 includes stats, both works, series, and preserved bio.
	detail, err := store.GetAuthor(ctx, u1, authorID)
	if err != nil {
		t.Fatalf("get author u1: %v", err)
	}
	if detail.TotalWorks != 2 || detail.OwnedWorks != 1 || detail.OwnedCopies != 1 || detail.ReadWorks != 1 {
		t.Fatalf("unexpected stats: %+v", detail)
	}
	if detail.AverageRating == nil || *detail.AverageRating != 4.5 {
		t.Fatalf("expected avg rating 4.5, got %v", detail.AverageRating)
	}
	if detail.Bio != "American science-fiction author." || detail.WikipediaURL == "" || detail.WebsiteURL == "" {
		t.Fatalf("populated fields were wiped: %+v", detail)
	}
	if len(detail.Series) != 1 || detail.Series[0].Name != "Dune" {
		t.Fatalf("expected Dune series, got %+v", detail.Series)
	}
	if len(detail.Works) != 2 || detail.Works[0].ID != w1.ID || detail.Works[1].ID != w2.ID {
		t.Fatalf("unexpected works order: %+v", detail.Works)
	}

	// u2 sees only owned w1, no personal read/rating from u1, and cannot see privAuthorID.
	u2Detail, err := store.GetAuthor(ctx, u2, authorID)
	if err != nil {
		t.Fatalf("get author u2: %v", err)
	}
	if u2Detail.TotalWorks != 1 || u2Detail.OwnedWorks != 1 || u2Detail.ReadWorks != 0 || u2Detail.AverageRating != nil {
		t.Fatalf("u2 privacy/stats leak: %+v", u2Detail)
	}
	if _, err := store.GetAuthor(ctx, u2, privAuthorID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for hidden author, got %v", err)
	}

	// GetAuthorPhotoPath resolves inside coversDir.
	photoPath, err := store.GetAuthorPhotoPath(ctx, authorID)
	if err != nil {
		t.Fatalf("get author photo path: %v", err)
	}
	if filepath.Base(photoPath) != photoName {
		t.Fatalf("unexpected photo path %q", photoPath)
	}
}

func TestAuthorEnrichmentBackoffAndQueue(t *testing.T) {
	t.Parallel()
	store, u1, _ := setupAuthorTestStore(t)
	ctx := context.Background()

	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }

	w, err := store.CreateWork(ctx, u1, CreateWorkInput{
		Title:   "Unknown Book",
		Authors: []string{"Rare Author"},
	})
	if err != nil {
		t.Fatalf("create work: %v", err)
	}
	authorID := w.Authors[0].ID

	pending, err := store.ListPendingAuthorEnrichment(ctx, 10)
	if err != nil || len(pending) != 1 || pending[0].ID != authorID {
		t.Fatalf("expected 1 pending author, got %+v err=%v", pending, err)
	}

	// Fail first attempt → scheduled 15m out.
	if _, err := store.ApplyAuthorEnrichment(ctx, pending[0], nil, "", "timeout"); err != nil {
		t.Fatalf("apply failure: %v", err)
	}
	pending, err = store.ListPendingAuthorEnrichment(ctx, 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("expected 0 due immediately after failure, got %+v err=%v", pending, err)
	}

	now = now.Add(16 * time.Minute)
	pending, err = store.ListPendingAuthorEnrichment(ctx, 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("expected due retry after backoff, got %+v err=%v", pending, err)
	}

	if err := store.QueueAuthorEnrichment(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing author, got %v", err)
	}
}
