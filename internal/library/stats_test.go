package library

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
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
		{user.ID, "finished", "2026-01-01", pages(299)},
		{user.ID, "finished", "2026-02-01", pages(300)},
		{user.ID, "finished", "2026-03-01", pages(499)},
		{user.ID, "finished", "2026-04-01", pages(300)},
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
		revealTo(t, store, run.user, work.ID)
		if _, err := store.AddReadRun(ctx, run.user, work.ID, ReadRunInput{Status: run.status, FinishedAt: run.date, PagesRead: run.pages}); err != nil {
			t.Fatal(err)
		}
	}
	stats, err := store.Stats(ctx, user.ID, "2026")
	if err != nil {
		t.Fatal(err)
	}
	labels := []string{"short", "medium", "long", "unknown"}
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
	check("year", stats.LengthDistribution.Year, []int{1, 3, 1, 2})
	// All-time adds the 2025 run, undated and year-only runs; other users and unfinished runs never count.
	check("all_time", stats.LengthDistribution.AllTime, []int{3, 3, 2, 2})
}

func TestStatsLengthEditionFallback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "stats.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	users := auth.NewStore(conn)
	user, err := users.SetupAdmin(ctx, "length@example.test", "Length", "password123")
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(conn, filepath.Join(dir, "covers"))
	work, err := store.CreateWork(ctx, user.ID, CreateWorkInput{Title: "Edition"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.CreateWork(ctx, user.ID, CreateWorkInput{Title: "Other"})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []struct {
		id, work string
		pages    any
	}{{"a", work.ID, 300}, {"b", work.ID, 500}, {"c", work.ID, 0}, {"d", work.ID, -1}, {"x", other.ID, 500}} {
		if _, err := conn.ExecContext(ctx, `INSERT INTO editions(id,work_id,page_count,created_at) VALUES (?,?,?,0)`, e.id, e.work, e.pages); err != nil {
			t.Fatal(err)
		}
	}
	for i, r := range []struct {
		edition any
		pages   any
	}{{"b", 299}, {"c", 299}, {"d", 0}, {nil, -1}, {"x", 299}, {nil, nil}} {
		if _, err := conn.ExecContext(ctx, `INSERT INTO read_runs(id,user_id,work_id,edition_id,status,finished_at,pages_read,created_at) VALUES (?,?,?,?,'finished','2026-01-01',?,0)`, fmt.Sprint(i), user.ID, work.ID, r.edition, r.pages); err != nil {
			t.Fatal(err)
		}
	}
	stats, err := store.Stats(ctx, user.ID, "2026")
	if err != nil {
		t.Fatal(err)
	}
	want := []LabelCount{{Label: "short", Count: 2}, {Label: "medium", Count: 3}, {Label: "long", Count: 1}, {Label: "unknown", Count: 0}}
	if !reflect.DeepEqual(stats.LengthDistribution.Year, want) || !reflect.DeepEqual(stats.LengthDistribution.AllTime, want) {
		t.Fatalf("lengths: %+v", stats.LengthDistribution)
	}
	empty, err := store.Stats(ctx, user.ID, "2024")
	if err != nil {
		t.Fatal(err)
	}
	for _, bucket := range empty.LengthDistribution.Year {
		if bucket.Count != 0 {
			t.Fatalf("empty year: %+v", empty.LengthDistribution.Year)
		}
	}
}

func TestStatsGenreTagBreakdown(t *testing.T) {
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
	empty, err := users.CreateUser(ctx, "three@example.test", "Three", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(conn, filepath.Join(dir, "covers"))
	mk := func(title string, genres, tags, otherTags []string) string {
		w, err := store.CreateWork(ctx, user.ID, CreateWorkInput{Title: title})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.UpdateWork(ctx, user.ID, w.ID, UpdateWorkInput{Genres: &genres}); err != nil {
			t.Fatal(err)
		}
		for uid, tg := range map[string][]string{user.ID: tags, other.ID: otherTags} {
			revealTo(t, store, uid, w.ID)
			if _, err := store.UpsertUserState(ctx, uid, w.ID, UserStateInput{Tags: tg}); err != nil {
				t.Fatal(err)
			}
		}
		return w.ID
	}
	a := mk("A", []string{"Fantasy", "Adventure"}, []string{"Comfort", "Favorite"}, []string{"other-secret"})
	b := mk("B", []string{"fantasy"}, []string{"comfort"}, []string{"other-secret"})
	c := mk("C", []string{"Mystery"}, nil, []string{"other-secret"})
	// Write normalization already dedupes, so seed duplicate stored arrays directly.
	for _, stmt := range []struct {
		query string
		args  []any
	}{
		{`UPDATE works SET genres_json = ? WHERE id = ?`, []any{`["Fantasy","Fantasy"," fantasy ","Adventure"]`, a}},
		{`UPDATE user_books SET tags_json = ? WHERE user_id = ? AND work_id = ?`, []any{`["Comfort","comfort ","Favorite","Favorite"]`, user.ID, a}},
		{`UPDATE user_books SET tags_json = ? WHERE user_id = ? AND work_id = ?`, []any{`["comfort","Comfort"]`, user.ID, b}},
	} {
		if _, err := conn.ExecContext(ctx, stmt.query, stmt.args...); err != nil {
			t.Fatal(err)
		}
	}
	run := func(uid, work, status, date string) {
		revealTo(t, store, uid, work)
		t.Helper()
		if _, err := store.AddReadRun(ctx, uid, work, ReadRunInput{Status: status, FinishedAt: date}); err != nil {
			t.Fatal(err)
		}
	}
	run(user.ID, a, "finished", "2026-01-01")
	run(user.ID, a, "finished", "2026-02-01") // reread counts per run
	run(user.ID, b, "finished", "2025-05-01")
	run(user.ID, b, "finished", "") // undated: all-time only
	run(user.ID, c, "finished", "2026-03-01")
	run(user.ID, c, "finished", "2026") // year-only: all-time only
	run(user.ID, a, "reading", "")
	run(user.ID, b, "dnf", "2026-04-01") // unfinished runs never count
	run(other.ID, a, "finished", "2026-01-01")
	run(other.ID, c, "finished", "2026-01-01")

	assertCounts := func(name string, got []LabelCount, want ...LabelCount) {
		t.Helper()
		if want == nil {
			want = []LabelCount{}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: got %+v want %+v", name, got, want)
		}
	}
	stats, err := store.Stats(ctx, user.ID, "2026")
	if err != nil {
		t.Fatal(err)
	}
	assertCounts("genre year", stats.GenreBreakdown.Year, LabelCount{"Adventure", 2}, LabelCount{"Fantasy", 2}, LabelCount{"Mystery", 1})
	assertCounts("genre all", stats.GenreBreakdown.AllTime, LabelCount{"Fantasy", 4}, LabelCount{"Adventure", 2}, LabelCount{"Mystery", 2})
	assertCounts("tag year", stats.TagBreakdown.Year, LabelCount{"Comfort", 2}, LabelCount{"Favorite", 2})
	assertCounts("tag all", stats.TagBreakdown.AllTime, LabelCount{"Comfort", 4}, LabelCount{"Favorite", 2})

	// Tags are attributed from the caller's current tags, including for historical runs.
	if _, err := store.UpsertUserState(ctx, user.ID, c, UserStateInput{Tags: []string{"Late"}}); err != nil {
		t.Fatal(err)
	}
	stats, err = store.Stats(ctx, user.ID, "2026")
	if err != nil {
		t.Fatal(err)
	}
	assertCounts("tag year after", stats.TagBreakdown.Year, LabelCount{"Comfort", 2}, LabelCount{"Favorite", 2}, LabelCount{"Late", 1})

	// Genres are likewise attributed from the work's current catalog genres.
	editedGenres := []string{"Fantasy"}
	if _, err := store.UpdateWork(ctx, user.ID, a, UpdateWorkInput{Genres: &editedGenres}); err != nil {
		t.Fatal(err)
	}
	stats, err = store.Stats(ctx, user.ID, "2026")
	if err != nil {
		t.Fatal(err)
	}
	assertCounts("genre year after", stats.GenreBreakdown.Year, LabelCount{"Fantasy", 2}, LabelCount{"Mystery", 1})
	assertCounts("genre all after", stats.GenreBreakdown.AllTime, LabelCount{"Fantasy", 4}, LabelCount{"Mystery", 2})

	otherStats, err := store.Stats(ctx, other.ID, "2026")
	if err != nil {
		t.Fatal(err)
	}
	assertCounts("other tags", otherStats.TagBreakdown.AllTime, LabelCount{"other-secret", 2})

	none, err := store.Stats(ctx, empty.ID, "2026")
	if err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string][]LabelCount{"gy": none.GenreBreakdown.Year, "ga": none.GenreBreakdown.AllTime, "ty": none.TagBreakdown.Year, "ta": none.TagBreakdown.AllTime} {
		if got == nil || len(got) != 0 {
			t.Fatalf("%s: want empty non-nil, got %#v", name, got)
		}
	}
}

func TestStatsRatingByFormat(t *testing.T) {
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
	empty, err := users.CreateUser(ctx, "three@example.test", "Three", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(conn, filepath.Join(dir, "covers"))
	mk := func(title string, mine, theirs *float64) string {
		w, err := store.CreateWork(ctx, user.ID, CreateWorkInput{Title: title})
		if err != nil {
			t.Fatal(err)
		}
		for uid, r := range map[string]*float64{user.ID: mine, other.ID: theirs} {
			revealTo(t, store, uid, w.ID)
			if _, err := store.UpsertUserState(ctx, uid, w.ID, UserStateInput{Rating: r}); err != nil {
				t.Fatal(err)
			}
		}
		return w.ID
	}
	f := func(v float64) *float64 { return &v }
	a := mk("A", f(5), f(1))
	b := mk("B", f(4), f(1))
	c := mk("C", f(3.5), nil)
	d := mk("D", nil, f(5))
	e := mk("E", f(2), nil)
	run := func(uid, work, format, status, date string) {
		t.Helper()
		if _, err := store.AddReadRun(ctx, uid, work, ReadRunInput{Format: format, Status: status, FinishedAt: date}); err != nil {
			t.Fatal(err)
		}
	}
	run(user.ID, a, "paperback", "finished", "2026-01-01")
	run(user.ID, a, "paperback", "finished", "2026-02-01") // reread counts once
	run(user.ID, b, "paperback", "finished", "2025-05-01")
	run(user.ID, c, "audiobook", "finished", "2026-03-01")
	run(user.ID, c, "", "finished", "")                    // undated, unknown format: all-time only
	run(user.ID, d, "paperback", "finished", "2026-01-01") // unrated
	run(user.ID, e, "ebook", "dnf", "2026-01-01")          // dnf excluded
	run(user.ID, e, "ebook", "reading", "")                // reading excluded
	run(user.ID, e, "hardcover", "finished", "2026-04-01") // year and all-time
	run(user.ID, e, "ebook", "finished", "2025-06-01")     // all-time only
	run(other.ID, a, "ebook", "finished", "2026-01-01")
	run(other.ID, d, "paperback", "finished", "2026-01-01")

	check := func(name string, got []FormatRating, want ...FormatRating) {
		t.Helper()
		if want == nil {
			want = []FormatRating{}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: got %+v want %+v", name, got, want)
		}
	}
	stats, err := store.Stats(ctx, user.ID, "2026")
	if err != nil {
		t.Fatal(err)
	}
	check("year", stats.RatingByFormat.Year, FormatRating{"audiobook", 3.5, 1}, FormatRating{"hardcover", 2, 1}, FormatRating{"paperback", 5, 1})
	check("all", stats.RatingByFormat.AllTime, FormatRating{"paperback", 4.5, 2}, FormatRating{"audiobook", 3.5, 1}, FormatRating{"ebook", 2, 1}, FormatRating{"hardcover", 2, 1}, FormatRating{"unknown", 3.5, 1})

	otherStats, err := store.Stats(ctx, other.ID, "2026")
	if err != nil {
		t.Fatal(err)
	}
	check("other all", otherStats.RatingByFormat.AllTime, FormatRating{"ebook", 1, 1}, FormatRating{"paperback", 5, 1})

	none, err := store.Stats(ctx, empty.ID, "2026")
	if err != nil {
		t.Fatal(err)
	}
	check("none year", none.RatingByFormat.Year)
	check("none all", none.RatingByFormat.AllTime)
	if none.RatingByFormat.Year == nil || none.RatingByFormat.AllTime == nil {
		t.Fatal("want non-nil arrays")
	}
}

func TestStatsDNFSummary(t *testing.T) {
	dnf, tbr := "dnf", "tbr"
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
	empty, err := users.CreateUser(ctx, "three@example.test", "Three", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(conn, filepath.Join(dir, "covers"))
	mk := func(title string) string {
		w, err := store.CreateWork(ctx, user.ID, CreateWorkInput{Title: title})
		if err != nil {
			t.Fatal(err)
		}
		return w.ID
	}
	shared, statusOnly, historic := mk("Shared"), mk("StatusOnly"), mk("Historic")
	run := func(uid, work, status, date string) {
		revealTo(t, store, uid, work)
		if _, err := store.AddReadRun(ctx, uid, work, ReadRunInput{Status: status, FinishedAt: date}); err != nil {
			t.Fatal(err)
		}
	}
	run(user.ID, shared, "dnf", "2024-03-10")
	run(user.ID, shared, "dnf", "2024-09-01") // repeated attempt
	run(user.ID, shared, "dnf", "2022-01-01") // older year
	run(user.ID, shared, "dnf", "")           // undated
	run(user.ID, shared, "dnf", "2024")       // year-only
	run(user.ID, shared, "dnf", "2024-13-01") // invalid month
	run(user.ID, shared, "finished", "2024-05-01")
	run(user.ID, historic, "dnf", "2018-06-01")
	run(other.ID, shared, "dnf", "2024-04-01")
	run(other.ID, shared, "dnf", "2011-04-01")
	for uid, ws := range map[string][]string{user.ID: {shared, statusOnly}, other.ID: {shared, statusOnly, historic}} {
		for _, w := range ws {
			revealTo(t, store, uid, w)
			if _, err := store.UpsertUserState(ctx, uid, w, UserStateInput{Status: &dnf}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := store.UpsertUserState(ctx, user.ID, historic, UserStateInput{Status: &tbr}); err != nil {
		t.Fatal(err)
	}
	stats, err := store.Stats(ctx, user.ID, "2024")
	if err != nil {
		t.Fatal(err)
	}
	if want := (DNFSummary{Year: 2, AllTime: 7, CurrentWorks: 2}); stats.DNFSummary != want {
		t.Fatalf("dnf: got %+v want %+v", stats.DNFSummary, want)
	}
	if stats.Summary.ReadRunsTotal != 1 || stats.Summary.ReadThisYear != 1 {
		t.Fatalf("finished metrics changed: %+v", stats.Summary)
	}
	for _, y := range []string{"2018", "2022", "2024"} {
		if !slices.Contains(stats.AvailableYears, y) {
			t.Fatalf("missing %s: %v", y, stats.AvailableYears)
		}
	}
	if slices.Contains(stats.AvailableYears, "2011") {
		t.Fatalf("other user's year leaked: %v", stats.AvailableYears)
	}
	if stats, err = store.Stats(ctx, empty.ID, "2024"); err != nil {
		t.Fatal(err)
	} else if stats.DNFSummary != (DNFSummary{}) {
		t.Fatalf("empty user: %+v", stats.DNFSummary)
	}
}

func TestStatsUnownedTBR(t *testing.T) {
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
	empty, err := users.CreateUser(ctx, "three@example.test", "Three", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(conn, filepath.Join(dir, "covers"))
	newWork := func(creatorID, title string) string {
		t.Helper()
		w, err := store.CreateWork(ctx, creatorID, CreateWorkInput{Title: title})
		if err != nil {
			t.Fatal(err)
		}
		return w.ID
	}
	setStatus := func(userID, workID, status string) {
		t.Helper()
		if _, err := store.UpsertUserState(ctx, userID, workID, UserStateInput{Status: &status}); err != nil {
			t.Fatal(err)
		}
	}
	addCopy := func(ownerID, workID, format string, qty int) {
		t.Helper()
		if _, err := store.AddCopy(ctx, ownerID, workID, CopyInput{Format: format, Quantity: qty}); err != nil {
			t.Fatal(err)
		}
	}

	// Distinct owned works: multiple rows and quantity > 1 on one work, plus a copy created by other.
	ownedMulti := newWork(user.ID, "Owned multi-copy TBR")
	ownedOtherCopy := newWork(other.ID, "Owned by other, no user_books row for caller")
	ownedReadByUser := newWork(user.ID, "Owned read by caller")
	addCopy(user.ID, ownedMulti, "hardcover", 2)
	addCopy(user.ID, ownedMulti, "ebook", 3)
	addCopy(other.ID, ownedOtherCopy, "audiobook", 1)
	addCopy(user.ID, ownedReadByUser, "paperback", 1)

	setStatus(user.ID, ownedMulti, "tbr")
	setStatus(other.ID, ownedMulti, "read")
	setStatus(other.ID, ownedOtherCopy, "tbr")
	setStatus(user.ID, ownedReadByUser, "read")

	// Unowned works with distinct TBR sets and excluded statuses.
	unownedTBR := newWork(user.ID, "Unowned TBR")
	unownedReading := newWork(user.ID, "Unowned reading")
	unownedRead := newWork(user.ID, "Unowned read")
	unownedDNF := newWork(user.ID, "Unowned DNF")
	otherTBR := newWork(other.ID, "Other TBR 1")
	otherTBR2 := newWork(other.ID, "Other TBR 2")
	setStatus(user.ID, unownedTBR, "tbr")
	setStatus(user.ID, unownedReading, "reading")
	setStatus(user.ID, unownedRead, "read")
	setStatus(user.ID, unownedDNF, "dnf")
	setStatus(other.ID, otherTBR, "tbr")
	setStatus(other.ID, otherTBR2, "tbr")

	for _, tc := range []struct {
		name                           string
		userID, year                   string
		wantOwnedUnread, wantUnownedTB int
	}{
		{"caller 2026", user.ID, "2026", 1, 1},
		{"caller 2019", user.ID, "2019", 1, 1},
		{"other 2026", other.ID, "2026", 1, 2},
		{"other 2019", other.ID, "2019", 1, 2},
		{"empty user 2026", empty.ID, "2026", 0, 0},
		{"empty user 2019", empty.ID, "2019", 0, 0},
	} {
		stats, err := store.Stats(ctx, tc.userID, tc.year)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if stats.Summary.OwnedUnread != tc.wantOwnedUnread || stats.Summary.UnownedTBR != tc.wantUnownedTB {
			t.Fatalf("%s: owned_unread=%d unowned_tbr=%d, want %d and %d",
				tc.name, stats.Summary.OwnedUnread, stats.Summary.UnownedTBR, tc.wantOwnedUnread, tc.wantUnownedTB)
		}
	}
}

func TestStatsReadingFormatsRemainRunDerivedWithMismatchedCopies(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user := catalogFixture(t)

	rating := 4.5
	dur := 3600
	work, err := store.CreateWork(ctx, user, CreateWorkInput{
		Title: "Mismatched Format", Authors: []string{"Writer"}, Rating: &rating, Status: "read",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddReadRun(ctx, user, work.ID, ReadRunInput{
		Format: "audiobook", Status: "finished", FinishedAt: "2026-05-01", DurationSeconds: &dur,
	}); err != nil {
		t.Fatal(err)
	}

	before, err := store.Stats(ctx, user, "2026")
	if err != nil {
		t.Fatal(err)
	}

	// Add physical and ebook copies that disagree with the audiobook read run.
	if _, err := store.AddCopy(ctx, user, work.ID, CopyInput{Format: "hardcover", Quantity: 2}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddCopy(ctx, user, work.ID, CopyInput{Format: "ebook", Quantity: 1}); err != nil {
		t.Fatal(err)
	}

	after, err := store.Stats(ctx, user, "2026")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after.FormatBreakdown, before.FormatBreakdown) ||
		!reflect.DeepEqual(after.RatingByFormat, before.RatingByFormat) ||
		after.Summary.ListeningSecondsThisYear != before.Summary.ListeningSecondsThisYear ||
		after.Summary.ListeningSecondsTotal != before.Summary.ListeningSecondsTotal {
		t.Fatalf("copy formats changed run-derived stats:\nbefore=%+v\nafter=%+v", before, after)
	}
	if len(after.FormatBreakdown) != 1 || after.FormatBreakdown[0].Label != "audiobook" || after.FormatBreakdown[0].Count != 1 {
		t.Fatalf("unexpected format breakdown: %+v", after.FormatBreakdown)
	}
	if after.Summary.ListeningSecondsThisYear != dur || after.Summary.OwnedCopies != 3 {
		t.Fatalf("unexpected summary: %+v", after.Summary)
	}
}

func TestStatsPageCountRule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "stats.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	user, err := auth.NewStore(conn).SetupAdmin(ctx, "pages@example.test", "Pages", "password123")
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(conn, filepath.Join(dir, "covers"))
	work, err := store.CreateWork(ctx, user.ID, CreateWorkInput{Title: "Work"})
	if err != nil {
		t.Fatal(err)
	}
	empty, err := store.CreateWork(ctx, user.ID, CreateWorkInput{Title: "No pages"})
	if err != nil {
		t.Fatal(err)
	}
	wrong, err := store.CreateWork(ctx, user.ID, CreateWorkInput{Title: "Wrong"})
	if err != nil {
		t.Fatal(err)
	}
	// Inserted out of ID order: the fallback must pick "a" (300), not the first inserted "m" (450).
	for _, e := range []struct {
		id, work string
		pages    any
	}{{"m", work.ID, 450}, {"a", work.ID, 300}, {"c", work.ID, 0}, {"d", work.ID, -1}, {"x", wrong.ID, 700}, {"z", empty.ID, 0}} {
		if _, err := conn.ExecContext(ctx, `INSERT INTO editions(id,work_id,page_count,created_at) VALUES (?,?,?,0)`, e.id, e.work, e.pages); err != nil {
			t.Fatal(err)
		}
	}
	// One run per month so each monthly bucket exposes that run's resolved pages.
	for i, r := range []struct {
		work    string
		edition any
		pages   any
	}{
		{work.ID, "m", 299},  // linked edition beats conflicting pages_read: 450
		{work.ID, "c", 299},  // zero linked edition is skipped: pages_read 299
		{work.ID, nil, 120},  // no edition: pages_read 120
		{work.ID, "x", nil},  // wrong-work link ignored: first positive work edition 300
		{work.ID, "x", -5},   // nonpositive pages_read ignored: 300
		{work.ID, nil, nil},  // no pages at all: 300
		{empty.ID, nil, 0},   // no positive page count anywhere: unknown 0
		{empty.ID, nil, nil}, // null everywhere: 0
		{empty.ID, nil, -3},  // negative everywhere: 0
	} {
		if _, err := conn.ExecContext(ctx, `INSERT INTO read_runs(id,user_id,work_id,edition_id,status,finished_at,pages_read,created_at) VALUES (?,?,?,?,'finished',?,?,0)`, fmt.Sprint(i), user.ID, r.work, r.edition, fmt.Sprintf("2026-%02d-15", i+1), r.pages); err != nil {
			t.Fatal(err)
		}
	}
	stats, err := store.Stats(ctx, user.ID, "2026")
	if err != nil {
		t.Fatal(err)
	}
	wantMonths := []int{450, 299, 120, 300, 300, 300, 0, 0, 0, 0, 0, 0}
	total := 0
	for i, want := range wantMonths {
		if stats.BooksByMonth[i].Pages != want {
			t.Fatalf("month %d pages = %d, want %d", i+1, stats.BooksByMonth[i].Pages, want)
		}
		total += want
	}
	if stats.Summary.PagesThisYear != total || len(stats.BooksByYear) != 1 || stats.BooksByYear[0].Pages != total {
		t.Fatalf("pages totals: summary=%d yearly=%+v, want %d", stats.Summary.PagesThisYear, stats.BooksByYear, total)
	}
	// Lengths use the same rule: short 299+120, medium 450+300+300+300, unknown 0 x3.
	want := []LabelCount{{Label: "short", Count: 2}, {Label: "medium", Count: 4}, {Label: "long", Count: 0}, {Label: "unknown", Count: 3}}
	if !reflect.DeepEqual(stats.LengthDistribution.Year, want) || !reflect.DeepEqual(stats.LengthDistribution.AllTime, want) {
		t.Fatalf("lengths: %+v", stats.LengthDistribution)
	}
}

func TestImpressionStatsCurrentAttribution(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)
	pace, status := "fast", "read"
	a, b := 5.0, 3.0
	for _, tc := range []struct {
		title      string
		rating     *float64
		impression *Impression
		dates      []string
	}{
		{"First", &a, &Impression{Moods: []string{"dark"}, Pace: &pace, Worked: []string{"writing"}, Dragged: []string{"plot"}}, []string{"2026-01-01", "2026-02-01", "2025-01-01"}},
		{"Second", &b, &Impression{Moods: []string{"dark"}, Worked: []string{"writing"}}, []string{"2026-03-01"}},
		{"Third", nil, &Impression{Moods: []string{"funny"}, Dragged: []string{"ending"}}, []string{"2026"}},
	} {
		w, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: tc.title, Owned: true, Rating: tc.rating})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.UpsertUserState(ctx, alice, w.ID, UserStateInput{Status: &status, Impression: tc.impression}); err != nil {
			t.Fatal(err)
		}
		for _, date := range tc.dates {
			if _, err := s.AddReadRun(ctx, alice, w.ID, ReadRunInput{Status: "finished", FinishedAt: date}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.UpsertUserState(ctx, bob, w.ID, UserStateInput{Status: &status, Rating: &a, Impression: &Impression{Moods: []string{"hopeful"}}}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AddReadRun(ctx, bob, w.ID, ReadRunInput{Status: "finished", FinishedAt: "2026-01-01"}); err != nil {
			t.Fatal(err)
		}
	}
	dnf, reason := "dnf", "wrong_time"
	for _, logged := range []bool{true, false} {
		w, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: fmt.Sprintf("DNF %t", logged)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.UpsertUserState(ctx, alice, w.ID, UserStateInput{Status: &dnf, Impression: &Impression{DNFReason: &reason}}); err != nil {
			t.Fatal(err)
		}
		if logged {
			for _, date := range []string{"2026-04-01", "2025-01-01", ""} {
				if _, err := s.AddReadRun(ctx, alice, w.ID, ReadRunInput{Status: "dnf", FinishedAt: date}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	out, err := s.Stats(ctx, alice, "2026")
	if err != nil {
		t.Fatal(err)
	}
	avg := 4.0
	for _, tc := range []struct{ got, want []ImpressionRating }{
		{out.MoodBreakdown.Year, []ImpressionRating{{"dark", 3, &avg}}},
		{out.MoodBreakdown.AllTime, []ImpressionRating{{"dark", 4, &avg}, {"funny", 1, nil}}},
		{out.PaceBreakdown.Year, []ImpressionRating{{"fast", 2, &a}}},
		{out.PaceBreakdown.AllTime, []ImpressionRating{{"fast", 3, &a}}},
		{out.WorkedBreakdown.Year, []ImpressionRating{{"writing", 3, &avg}}},
		{out.DraggedBreakdown.AllTime, []ImpressionRating{{"plot", 3, &a}, {"ending", 1, nil}}},
	} {
		if !reflect.DeepEqual(tc.got, tc.want) {
			t.Fatalf("breakdown = %+v, want %+v", tc.got, tc.want)
		}
	}
	if want := (DNFReasonBreakdown{ScopedCounts: ScopedCounts{Year: []LabelCount{{reason, 1}}, AllTime: []LabelCount{{reason, 3}}}, CurrentWorks: []LabelCount{{reason, 2}}}); !reflect.DeepEqual(out.DNFReasonBreakdown, want) {
		t.Fatalf("DNF reasons: %+v, want %+v", out.DNFReasonBreakdown, want)
	}
	facets, err := s.ImpressionFacets(ctx, alice)
	if err != nil || !slices.Equal(facets["mood"], []LabelCount{{"dark", 2}, {"funny", 1}}) || !slices.Equal(facets["dnf_reason"], []LabelCount{{reason, 2}}) {
		t.Fatalf("facets = %+v err=%v", facets, err)
	}
}
