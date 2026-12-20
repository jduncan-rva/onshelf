package library

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
)

func TestStatsMetricsAndIsolation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "stats.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ctx := context.Background()
	users := auth.NewStore(conn)
	user, err := users.SetupAdmin(ctx, "one@example.test", "One", "password123")
	if err != nil {
		t.Fatal(err)
	}
	other, err := users.CreateUser(ctx, "two@example.test", "Two", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(conn, filepath.Join(dir, "covers"))
	pages, rating, otherRating := 123, 4.25, 1.0
	work, err := store.CreateWork(ctx, user.ID, CreateWorkInput{Title: "Book", Authors: []string{"First", "Second"}, PageCount: &pages, Rating: &rating})
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.ExecContext(ctx, `INSERT INTO user_books(user_id, work_id, rating, updated_at) VALUES (?, ?, ?, 0)`, other.ID, work.ID, otherRating)
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range []struct {
		user, date string
		pages      *int
	}{{user.ID, "2026-01-03", nil}, {user.ID, "2026-02-04", &pages}, {user.ID, "2026", &pages}, {other.ID, "2026-03-01", &pages}} {
		if _, err := store.AddReadRun(ctx, run.user, work.ID, ReadRunInput{Status: "finished", FinishedAt: run.date, PagesRead: run.pages}); err != nil {
			t.Fatal(err)
		}
	}
	stats, err := store.Stats(ctx, user.ID, "2026")
	if err != nil {
		t.Fatal(err)
	}
	books, totalPages := 0, 0
	for _, month := range stats.BooksByMonth {
		books += month.Books
		totalPages += month.Pages
	}
	if books != 2 || totalPages != 246 || stats.Summary.ReadThisYear != books || stats.Summary.PagesThisYear != totalPages || len(stats.BooksByYear) != 1 || stats.BooksByYear[0].Books != books || stats.BooksByYear[0].Pages != totalPages {
		t.Fatalf("inconsistent totals: %+v months=%+v years=%+v", stats.Summary, stats.BooksByMonth, stats.BooksByYear)
	}
	if stats.Summary.ReadRunsTotal != 3 || len(stats.RecentRuns) != 3 || stats.RecentRuns[0].Authors != "First, Second" {
		t.Fatalf("recent runs: %+v", stats.RecentRuns)
	}
	if stats.Summary.AverageRating == nil || *stats.Summary.AverageRating != rating || stats.RatingDistribution[0].Count != 0 || stats.RatingDistribution[7].Count != 1 {
		t.Fatalf("ratings: %+v %+v", stats.Summary, stats.RatingDistribution)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if response, err := store.Stats(ctx, user.ID, "2026"); err == nil || response != nil {
		t.Fatalf("closed database: response=%+v err=%v", response, err)
	}
}
