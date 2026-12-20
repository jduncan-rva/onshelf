package library

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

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

func TestStatsListeningDurations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "stats.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	users := auth.NewStore(conn)
	u, err := users.SetupAdmin(ctx, "one@example.test", "One", "password123")
	if err != nil {
		t.Fatal(err)
	}
	other, err := users.CreateUser(ctx, "two@example.test", "Two", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(conn, filepath.Join(dir, "covers"))
	empty, err := store.Stats(ctx, u.ID, "2026")
	if err != nil {
		t.Fatal(err)
	}
	if empty.Summary.ListeningSecondsTotal != 0 || empty.Summary.ListeningSecondsThisYear != 0 || empty.BooksByMonth == nil || empty.BooksByYear == nil || empty.FormatBreakdown == nil || empty.RatingDistribution == nil || empty.RecentRuns == nil {
		t.Fatalf("empty: %+v", empty)
	}
	work, err := store.CreateWork(ctx, u.ID, CreateWorkInput{Title: "Audio"})
	if err != nil {
		t.Fatal(err)
	}
	missing, err := store.CreateWork(ctx, u.ID, CreateWorkInput{Title: "No duration"})
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO editions(id, work_id, format, duration_seconds, created_at) VALUES ('a', ?, 'audiobook', 100, 0)`,
		`INSERT INTO editions(id, work_id, format, duration_seconds, created_at) VALUES ('b', ?, 'audiobook', 200, 0)`,
	} {
		if _, err := conn.ExecContext(ctx, q, work.ID); err != nil {
			t.Fatal(err)
		}
	}
	for i, tc := range []struct {
		user, work, edition, format, status, date string
		duration                                  any
	}{
		{u.ID, work.ID, "b", "audiobook", "finished", "2026-01-01", 50},
		{u.ID, work.ID, "b", "audiobook", "finished", "2026-02-01", nil},
		{u.ID, work.ID, "", "audiobook", "finished", "2026-03-01", nil},
		{u.ID, work.ID, "b", "audiobook", "finished", "2026-04-01", 0},
		{u.ID, missing.ID, "", "audiobook", "finished", "2026-05-01", nil},
		{u.ID, work.ID, "", "audiobook", "finished", "2026-06-01", -5},
		{u.ID, work.ID, "", "audiobook", "finished", "2025-01-01", 10},
		{u.ID, work.ID, "", "audiobook", "finished", "", 20},
		{u.ID, work.ID, "", "audiobook", "finished", "2026", 30},
		{u.ID, work.ID, "", "audiobook", "reading", "2026-01-01", 1000},
		{u.ID, work.ID, "", "audiobook", "dnf", "2026-01-01", 1000},
		{u.ID, work.ID, "", "print", "finished", "2026-01-01", 1000},
		{other.ID, work.ID, "", "audiobook", "finished", "2026-01-01", 1000},
	} {
		var edition any
		if tc.edition != "" {
			edition = tc.edition
		}
		_, err := conn.ExecContext(ctx, `INSERT INTO read_runs(id,user_id,work_id,edition_id,format,status,finished_at,duration_seconds,created_at) VALUES (?,?,?,?,?,?,?,?,0)`, fmt.Sprint(i), tc.user, tc.work, edition, tc.format, tc.status, tc.date, tc.duration)
		if err != nil {
			t.Fatal(err)
		}
	}
	stats, err := store.Stats(ctx, u.ID, "2026")
	if err != nil {
		t.Fatal(err)
	}
	if stats.Summary.ListeningSecondsThisYear != 350 || stats.Summary.ListeningSecondsTotal != 410 || len(stats.BooksByYear) != 2 || stats.BooksByYear[0].ListeningSeconds != 10 || stats.BooksByYear[1].ListeningSeconds != 350 {
		t.Fatalf("listening: %+v years=%+v", stats.Summary, stats.BooksByYear)
	}
}

func TestStatsAvailableYears(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "stats.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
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
	work, err := store.CreateWork(ctx, user.ID, CreateWorkInput{Title: "Book"})
	if err != nil {
		t.Fatal(err)
	}
	added, err := store.CreateWork(ctx, user.ID, CreateWorkInput{Title: "Added"})
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range []struct{ user, date string }{{user.ID, "2019-03-01"}, {user.ID, "2023-07-01"}, {other.ID, "2015-01-01"}} {
		if _, err := store.AddReadRun(ctx, run.user, work.ID, ReadRunInput{Status: "finished", FinishedAt: run.date}); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []struct{ user, work, date string }{{user.ID, added.ID, "2021-05-01"}, {other.ID, added.ID, "2015-02-01"}} {
		if _, err := conn.ExecContext(ctx, `INSERT INTO user_books(user_id, work_id, date_added, updated_at) VALUES (?, ?, ?, 0) ON CONFLICT(user_id, work_id) DO UPDATE SET date_added = excluded.date_added`, q.user, q.work, q.date); err != nil {
			t.Fatal(err)
		}
	}
	current := time.Now().Format("2006")
	stats, err := store.Stats(ctx, user.ID, "2023")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{current, "2023", "2021", "2019"}; !slices.Equal(stats.AvailableYears, want) {
		t.Fatalf("available years: got %v want %v", stats.AvailableYears, want)
	}
	stats, err = store.Stats(ctx, user.ID, "2010")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{current, "2023", "2021", "2019", "2010"}; !slices.Equal(stats.AvailableYears, want) {
		t.Fatalf("selected year: got %v want %v", stats.AvailableYears, want)
	}
	if _, err := store.Stats(ctx, user.ID, "abc"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid year: %v", err)
	}
}

func TestStatsLengthDistribution(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "stats.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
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
	work, err := store.CreateWork(ctx, user.ID, CreateWorkInput{Title: "Book"})
	if err != nil {
		t.Fatal(err)
	}
	pages := func(v int) *int { return &v }
	runs := []struct {
		user, status, date string
		pages              *int
	}{
		{user.ID, "finished", "2026-01-01", pages(199)},
		{user.ID, "finished", "2026-02-01", pages(200)},
		{user.ID, "finished", "2026-03-01", pages(349)},
		{user.ID, "finished", "2026-04-01", pages(350)},
		{user.ID, "finished", "2026-05-01", pages(500)},
		{user.ID, "finished", "2026-06-01", pages(0)},
		{user.ID, "finished", "2026-07-01", nil},
		{user.ID, "reading", "2026-07-02", pages(100)},
		{user.ID, "finished", "2025-01-01", pages(600)},
		{user.ID, "finished", "", pages(120)},
		{user.ID, "finished", "2026", pages(120)},
		{other.ID, "finished", "2026-08-01", pages(900)},
	}
	for _, run := range runs {
		if _, err := store.AddReadRun(ctx, run.user, work.ID, ReadRunInput{Status: run.status, FinishedAt: run.date, PagesRead: run.pages}); err != nil {
			t.Fatal(err)
		}
	}
	stats, err := store.Stats(ctx, user.ID, "2026")
	if err != nil {
		t.Fatal(err)
	}
	labels := []string{"under_200", "200_349", "350_499", "500_plus", "unknown"}
	check := func(name string, got []LabelCount, want []int) {
		t.Helper()
		if len(got) != len(labels) {
			t.Fatalf("%s: got %+v", name, got)
		}
		for i, b := range got {
			if b.Label != labels[i] || b.Count != want[i] {
				t.Fatalf("%s: got %+v want counts %v", name, got, want)
			}
		}
	}
	// Selected year uses dated finished runs only; unknown covers 0 pages and missing pages.
	check("year", stats.LengthDistribution.Year, []int{1, 2, 1, 1, 2})
	// All-time adds the 2025 run, undated and year-only runs; other users and unfinished runs never count.
	check("all_time", stats.LengthDistribution.AllTime, []int{3, 2, 1, 2, 2})
}
