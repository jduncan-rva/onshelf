package library

import (
	"context"
	"errors"
	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"path/filepath"
	"testing"
)

func TestReadingGoals(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "goals.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ctx := context.Background()
	users := auth.NewStore(conn)
	a, err := users.SetupAdmin(ctx, "a@example.test", "A", "password123")
	if err != nil {
		t.Fatal(err)
	}
	b, err := users.CreateUser(ctx, "b@example.test", "B", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(conn, filepath.Join(dir, "covers"))
	n, zero := 30, 0
	for _, tc := range []struct {
		year string
		in   ReadingGoalInput
	}{{"x", ReadingGoalInput{Books: &n}}, {"2026", ReadingGoalInput{}}, {"2026", ReadingGoalInput{Pages: &zero}}} {
		if _, err := s.SetReadingGoal(ctx, a.ID, tc.year, tc.in); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("invalid input: %v", err)
		}
	}
	if _, err = s.SetReadingGoal(ctx, a.ID, "2026", ReadingGoalInput{Books: &n}); err != nil {
		t.Fatal(err)
	}
	n = 40
	if _, err = s.SetReadingGoal(ctx, a.ID, "2026", ReadingGoalInput{Pages: &n}); err != nil {
		t.Fatal(err)
	}
	if err = s.DeleteReadingGoal(ctx, b.ID, "2026"); err != nil {
		t.Fatal(err)
	}
	stats, err := s.Stats(ctx, a.ID, "2026")
	if err != nil || stats.Goal == nil || stats.Goal.Books != nil || *stats.Goal.Pages != 40 {
		t.Fatalf("goal: %+v %v", stats, err)
	}
	other, err := s.Stats(ctx, b.ID, "2026")
	if err != nil || other.Goal != nil {
		t.Fatalf("privacy: %+v %v", other, err)
	}
	work, err := s.CreateWork(ctx, a.ID, CreateWorkInput{Title: "Audio"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO editions(id, work_id, duration_seconds, created_at) VALUES ('ed', ?, 200, 0)`, work.ID); err != nil {
		t.Fatal(err)
	}
	for _, run := range []struct {
		id, user, format, status, date string
		duration                       any
	}{
		{"one", a.ID, "audiobook", "finished", "2026-01-01", 100},
		{"two", a.ID, "audiobook", "finished", "2026-02-01", nil},
		{"three", a.ID, "ebook", "finished", "2026-02-01", 500},
		{"four", a.ID, "audiobook", "reading", "2026-02-01", 500},
		{"five", a.ID, "audiobook", "finished", "2025-02-01", 500},
		{"six", b.ID, "audiobook", "finished", "2026-02-01", 500},
		{"seven", a.ID, "audiobook", "finished", "2026", 500},
	} {
		if _, err := conn.ExecContext(ctx, `INSERT INTO read_runs(id,user_id,work_id,edition_id,format,status,finished_at,duration_seconds,created_at) VALUES (?,?,?,'ed',?,?,?,?,0)`, run.id, run.user, work.ID, run.format, run.status, run.date, run.duration); err != nil {
			t.Fatal(err)
		}
	}
	stats, err = s.Stats(ctx, a.ID, "2026")
	if err != nil || stats.Summary.ListeningSecondsThisYear != 300 {
		t.Fatalf("listening: %+v %v", stats, err)
	}
	if err = s.DeleteReadingGoal(ctx, a.ID, "2026"); err != nil {
		t.Fatal(err)
	}
	goal, err := s.readingGoal(ctx, a.ID, "2026")
	if err != nil || goal != nil {
		t.Fatalf("clear: %+v %v", goal, err)
	}
}
