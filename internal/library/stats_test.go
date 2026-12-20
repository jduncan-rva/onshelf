package library

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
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
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "years.db"))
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
	store.now = func() time.Time { return time.Date(2027, 5, 1, 0, 0, 0, 0, time.UTC) }
	work, err := store.CreateWork(ctx, user.ID, CreateWorkInput{Title: "Book"})
	if err != nil {
		t.Fatal(err)
	}
	years := func(selected string) []string {
		t.Helper()
		resp, err := store.Stats(ctx, user.ID, selected)
		if err != nil {
			t.Fatal(err)
		}
		return resp.AvailableYears
	}
	check := func(got []string, want ...string) {
		t.Helper()
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("years = %v, want %v", got, want)
		}
	}
	if _, err := conn.ExecContext(ctx, `UPDATE user_books SET date_added = '' WHERE user_id = ?`, user.ID); err != nil {
		t.Fatal(err)
	}
	check(years(""), "2027")
	check(years("2024"), "2027", "2024")

	run := func(uid, status, started, finished string) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, `INSERT INTO read_runs(id,user_id,work_id,format,status,started_at,finished_at,created_at) VALUES (?,?,?,'paper',?,?,?,0)`, db.NewID(), uid, work.ID, status, started, finished); err != nil {
			t.Fatal(err)
		}
	}
	run(user.ID, "finished", "2019-04-02", "2021")
	run(user.ID, "reading", "2030-13-01", "garbage")
	run(user.ID, "dnf", "", "1999-12")
	run(other.ID, "finished", "2001-01-01", "2002-02-02")
	if _, err := conn.ExecContext(ctx, `INSERT INTO reading_goals(user_id, year, books, updated_at) VALUES (?, '2031', 5, 0), (?, '2003', 5, 0)`, user.ID, other.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `UPDATE user_books SET date_added = '2015-06-07' WHERE user_id = ?`, user.ID); err != nil {
		t.Fatal(err)
	}
	check(years(""), "2031", "2027", "2021", "2019", "2015", "1999")
	resp, err := store.Stats(ctx, user.ID, "2021")
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.BooksByYear) != 0 {
		t.Fatalf("year-only run must not be counted: %+v", resp.BooksByYear)
	}

	if err := store.DeleteReadingGoal(ctx, user.ID, "2031"); err != nil {
		t.Fatal(err)
	}
	check(years(""), "2027", "2021", "2019", "2015", "1999")

	for _, bad := range []string{"26", "abcd", "2026-01"} {
		if _, err := store.Stats(ctx, user.ID, bad); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("year %q: err = %v", bad, err)
		}
	}
}
