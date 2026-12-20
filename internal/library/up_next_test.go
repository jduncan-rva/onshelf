package library

import (
	"context"
	"errors"
	"testing"
)

func TestUpNextOrderingPrivacyAndCleanup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	create := func(user, title string, owned bool) string {
		t.Helper()
		w, err := s.CreateWork(ctx, user, CreateWorkInput{Title: title, Owned: owned})
		check(err)
		return w.ID
	}
	a, b, c := create(alice, "A", true), create(alice, "B", false), create(alice, "C", false)
	hidden := create(bob, "Hidden", false)
	expect := func(user string, ids ...string) {
		t.Helper()
		ws, total, err := s.GetUpNext(ctx, user)
		check(err)
		if total != len(ids) || len(ws) != len(ids) {
			t.Fatalf("queue size=%d works=%+v want %v", total, ws, ids)
		}
		for i, id := range ids {
			if ws[i].ID != id || ws[i].UpNextPosition == nil || *ws[i].UpNextPosition != i+1 {
				t.Fatalf("queue[%d]=%+v want %s", i, ws[i], id)
			}
		}
	}
	if err := s.AddToUpNext(ctx, alice, hidden, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("hidden add: %v", err)
	}
	check(s.AddToUpNext(ctx, alice, a, nil))
	check(s.AddToUpNext(ctx, alice, b, nil))
	first := 1
	check(s.AddToUpNext(ctx, alice, c, &first))
	check(s.AddToUpNext(ctx, alice, b, nil))
	expect(alice, c, a, b)
	expect(bob)
	d, err := s.GetWork(ctx, bob, a)
	check(err)
	if d.UpNextPosition != nil {
		t.Fatal("shared work leaked queue")
	}
	// Queue-only entries remain visible to their owner, not other users.
	_, err = s.db.ExecContext(ctx, "DELETE FROM user_books WHERE user_id = ? AND work_id = ?", alice, c)
	check(err)
	detail, err := s.GetWork(ctx, alice, c)
	check(err)
	if detail.UpNextPosition == nil || *detail.UpNextPosition != 1 {
		t.Fatalf("queue-only detail: %+v", detail)
	}
	if _, err := s.GetWork(ctx, bob, c); !errors.Is(err, ErrNotFound) {
		t.Fatalf("queue-only leak: %v", err)
	}
	listed, total, err := s.ListWorks(ctx, alice, ListFilter{Filter: "up_next"})
	check(err)
	if total != 3 || listed[0].ID != c || listed[1].ID != a || listed[2].ID != b {
		t.Fatalf("default queue order: %+v", listed)
	}
	var addedAt int64
	check(s.db.QueryRowContext(ctx, "SELECT added_at FROM user_up_next WHERE user_id=? AND work_id=?", alice, b).Scan(&addedAt))
	last := 99
	check(s.AddToUpNext(ctx, alice, c, &last))
	expect(alice, a, b, c)
	check(s.AddToUpNext(ctx, alice, c, &first))
	expect(alice, c, a, b)

	check(s.AddToUpNext(ctx, bob, a, nil))
	if err := s.DeleteWork(ctx, alice, a); !errors.Is(err, ErrConflict) {
		t.Fatalf("delete conflict: %v", err)
	}
	if err := s.ReorderUpNext(ctx, alice, []string{a, a, b}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("duplicate reorder: %v", err)
	}
	expect(alice, c, a, b)
	check(s.ReorderUpNext(ctx, alice, []string{b, c, a}))
	expect(alice, b, c, a)
	var after int64
	check(s.db.QueryRowContext(ctx, "SELECT added_at FROM user_up_next WHERE user_id=? AND work_id=?", alice, b).Scan(&after))
	if addedAt != after {
		t.Fatalf("added_at changed %d -> %d", addedAt, after)
	}

	check(s.RemoveFromUpNext(ctx, alice, c))
	expect(alice, b, a)
	note := "note"
	_, err = s.UpsertUserState(ctx, alice, b, UserStateInput{PrivateNotes: &note})
	check(err)
	expect(alice, b, a)
	status := "reading"
	_, err = s.UpsertUserState(ctx, alice, b, UserStateInput{Status: &status})
	check(err)
	expect(alice, a)
	check(s.AddToUpNext(ctx, alice, b, nil))
	run, err := s.AddReadRun(ctx, alice, b, ReadRunInput{Status: "dnf"})
	check(err)
	expect(alice, a)
	check(s.AddToUpNext(ctx, alice, b, nil))
	_, err = s.UpdateReadRun(ctx, alice, run.ID, ReadRunInput{Status: "dnf"})
	check(err)
	expect(alice, a, b)
	_, err = s.UpdateReadRun(ctx, alice, run.ID, ReadRunInput{Status: "finished"})
	check(err)
	expect(alice, a)
	check(s.AddToUpNext(ctx, alice, b, nil))
	in := AudiobookRunInput{Title: "B", SourceKey: "b", Status: "reading"}
	check(s.UpsertAudiobookRun(ctx, alice, in))
	expect(alice, a)
	check(s.AddToUpNext(ctx, alice, b, nil))
	check(s.UpsertAudiobookRun(ctx, alice, in))
	expect(alice, a, b)
	in.Status = "finished"
	check(s.UpsertAudiobookRun(ctx, alice, in))
	expect(alice, a)
	check(s.AddToUpNext(ctx, alice, b, nil))
	_, err = s.CreateWork(ctx, alice, CreateWorkInput{Title: "B", Status: "dnf"})
	check(err)
	expect(alice, a)

	expect(bob, a)
	check(s.RemoveFromUpNext(ctx, bob, a))
	check(s.DeleteWork(ctx, alice, a))
	expect(alice)
}

func TestReadRunSourceUpNextEviction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, _ := audiobookFixture(t)
	for _, tc := range []struct {
		source, status string
		queued         bool
	}{
		{"goodreads", "finished", true}, {"goodreads", "reading", true}, {"goodreads", "dnf", true},
		{"storygraph", "finished", true}, {"storygraph", "reading", true}, {"storygraph", "dnf", true},
		{"manual", "finished", false}, {"manual", "reading", false}, {"manual", "dnf", false},
	} {
		w, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: tc.source + tc.status})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.AddToUpNext(ctx, alice, w.ID, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AddReadRun(ctx, alice, w.ID, ReadRunInput{Status: tc.status, Source: tc.source}); err != nil {
			t.Fatal(err)
		}
		_, total, err := s.GetUpNext(ctx, alice)
		if err != nil {
			t.Fatal(err)
		}
		if got := total == 1; got != tc.queued {
			t.Errorf("%s/%s queued=%v want %v", tc.source, tc.status, got, tc.queued)
		}
		if tc.queued {
			if err := s.RemoveFromUpNext(ctx, alice, w.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
}
