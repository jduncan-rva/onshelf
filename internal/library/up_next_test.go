package library

import (
	"context"
	"errors"
	"reflect"
	"strings"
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
	if _, err := s.GetWork(ctx, bob, a); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other owner detail %v", err)
	}
	_, err := s.AddCopy(ctx, bob, a, CopyInput{Format: "ebook"})
	check(err)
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
	_, err = s.UpsertUserState(ctx, alice, b, UserStateInput{Reflection: &note})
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
	_, err = s.UpdateReadRun(ctx, alice, run.ID, ReadRunPatch{Status: "dnf"})
	check(err)
	expect(alice, a, b)
	_, err = s.UpdateReadRun(ctx, alice, run.ID, ReadRunPatch{Status: "finished"})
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
	check(s.DeleteWork(ctx, alice, a))
	expect(alice)
	expect(bob, a)
	d, err = s.GetWork(ctx, bob, a)
	check(err)
	if d.OwnedCopies != 1 || d.OwnedFormats[0] != "ebook" {
		t.Fatalf("other owner affected %+v", d)
	}
}

func TestUpNextAppendLeavesExistingRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, user := catalogFixture(t)
	var ids []string
	for _, title := range []string{"A", "B", "C", "D", "E"} {
		w, err := s.CreateWork(ctx, user, CreateWorkInput{Title: title})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, w.ID)
	}
	for _, id := range ids[:3] {
		if err := s.AddToUpNext(ctx, user, id, nil); err != nil {
			t.Fatal(err)
		}
	}
	before := rollbackQueue(t, s, user)
	// Any UPDATE to the queue fails the append, proving existing rows are not rewritten.
	if _, err := s.db.Exec(`CREATE TRIGGER no_queue_rewrite BEFORE UPDATE ON user_up_next
		BEGIN SELECT RAISE(ABORT, 'existing queue row rewritten'); END`); err != nil {
		t.Fatal(err)
	}
	beyondEnd := 99
	if err := s.AddToUpNext(ctx, user, ids[3], nil); err != nil {
		t.Fatal(err)
	}
	if err := s.AddToUpNext(ctx, user, ids[4], &beyondEnd); err != nil {
		t.Fatal(err)
	}
	got := rollbackQueue(t, s, user)
	if len(got) != 5 || !reflect.DeepEqual(got[:3], before) {
		t.Fatalf("queue = %+v, want prefix %+v", got, before)
	}
	for i, row := range got {
		if row.work != ids[i] || row.position != i+1 {
			t.Fatalf("queue[%d] = %+v, want %s at %d", i, row, ids[i], i+1)
		}
	}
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

type rollbackQueueRow struct {
	work     string
	position int
	addedAt  int64
}

func rollbackQueue(t *testing.T, s *Store, user string) []rollbackQueueRow {
	t.Helper()
	rows, err := s.db.Query(`SELECT work_id, position, added_at FROM user_up_next WHERE user_id=? ORDER BY position`, user)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var result []rollbackQueueRow
	for rows.Next() {
		var row rollbackQueueRow
		if err := rows.Scan(&row.work, &row.position, &row.addedAt); err != nil {
			t.Fatal(err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}

func failFinalQueuePosition(t *testing.T, s *Store) {
	t.Helper()
	_, err := s.db.Exec(`CREATE TRIGGER fail_final_queue BEFORE UPDATE OF position ON user_up_next
		WHEN NEW.position = 1 AND OLD.position > 1
		BEGIN SELECT RAISE(ABORT, 'injected final queue position failure'); END`)
	if err != nil {
		t.Fatal(err)
	}
}

func clearQueueFault(t *testing.T, s *Store) {
	t.Helper()
	if _, err := s.db.Exec(`DROP TRIGGER fail_final_queue`); err != nil {
		t.Fatal(err)
	}
}

func TestUpNextRollback(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"add", "remove", "reorder"} {
		t.Run(operation, func(t *testing.T) {
			ctx := context.Background()
			s, user := catalogFixture(t)
			var ids []string
			for _, title := range []string{"A", "B", "C", "D"} {
				w, err := s.CreateWork(ctx, user, CreateWorkInput{Title: title})
				if err != nil {
					t.Fatal(err)
				}
				ids = append(ids, w.ID)
			}
			for _, id := range ids[:3] {
				if err := s.AddToUpNext(ctx, user, id, nil); err != nil {
					t.Fatal(err)
				}
			}
			before := rollbackQueue(t, s, user)
			perform := func() error {
				switch operation {
				case "add":
					first := 1
					return s.AddToUpNext(ctx, user, ids[3], &first)
				case "remove":
					return s.RemoveFromUpNext(ctx, user, ids[0])
				default:
					return s.ReorderUpNext(ctx, user, []string{ids[2], ids[0], ids[1]})
				}
			}
			failFinalQueuePosition(t, s)
			if err := perform(); err == nil || !strings.Contains(err.Error(), "injected final queue position failure") {
				t.Fatalf("expected injected failure, got %v", err)
			}
			if got := rollbackQueue(t, s, user); !reflect.DeepEqual(got, before) {
				t.Fatalf("queue after rollback = %+v, want %+v", got, before)
			}
			clearQueueFault(t, s)
			if err := perform(); err != nil {
				t.Fatal(err)
			}
			want := []string{ids[3], ids[0], ids[1], ids[2]}
			if operation == "remove" {
				want = []string{ids[1], ids[2]}
			}
			if operation == "reorder" {
				want = []string{ids[2], ids[0], ids[1]}
			}
			got := rollbackQueue(t, s, user)
			if len(got) != len(want) {
				t.Fatalf("queue = %+v, want %v", got, want)
			}
			for i, id := range want {
				if got[i].work != id || got[i].position != i+1 {
					t.Fatalf("queue = %+v, want %v", got, want)
				}
			}
		})
	}
}
