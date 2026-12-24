package library

import (
	"errors"
	"testing"
)

func addCopy(t *testing.T, s *Store, userID, workID, format string, qty int) ConfirmedCopy {
	t.Helper()
	c, err := s.AddCopy(t.Context(), userID, workID, CopyInput{Format: format, Quantity: qty})
	if err != nil {
		t.Fatal(err)
	}
	return ConfirmedCopy{ID: c.ID, Format: c.Format, Quantity: c.Quantity}
}

func tbrWork(t *testing.T, s *Store, userID, title string) string {
	t.Helper()
	w, err := s.CreateWork(t.Context(), userID, CreateWorkInput{Title: title, Status: "tbr"})
	if err != nil {
		t.Fatal(err)
	}
	return w.ID
}

func TestLeaveTBRMixedFormatsAndHousehold(t *testing.T) {
	t.Parallel()
	s, a, b := setupAuthorTestStore(t)
	ctx := t.Context()
	id := tbrWork(t, s, a, "Mixed")
	hard := addCopy(t, s, a, id, "hardcover", 2)
	paper := addCopy(t, s, a, id, "paperback", 1)
	addCopy(t, s, a, id, "ebook", 1)
	addCopy(t, s, b, id, "hardcover", 1)
	ownerless := addCopy(t, s, a, id, "paperback", 1)
	if _, err := s.db.ExecContext(ctx, `UPDATE copies SET owner_user_id = NULL WHERE id = ?`, ownerless.ID); err != nil {
		t.Fatal(err)
	}
	linkABSConnection(t, s, a, "https://abs.example", []byte("tok"))
	if _, err := s.db.ExecContext(ctx, `INSERT INTO copies (id, work_id, format, quantity, source, audiobookshelf_url, created_at, updated_at)
		VALUES ('managed', ?, 'audiobook', 1, 'audiobookshelf', 'https://abs.example/item/1', 1, 1)`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO audiobookshelf_copy_observations (user_id, copy_id) VALUES (?, 'managed')`, a); err != nil {
		t.Fatal(err)
	}
	bobStatus := "reading"
	if _, err := s.UpsertUserState(ctx, b, id, UserStateInput{Status: &bobStatus}); err != nil {
		t.Fatal(err)
	}
	stale := [][]ConfirmedCopy{
		{hard},
		{hard, paper, ownerless},
		{{ID: hard.ID, Format: "hardcover", Quantity: 1}, paper},
		{{ID: hard.ID, Format: "paperback", Quantity: 2}, paper},
	}
	for _, confirmed := range stale {
		if _, err := s.LeaveTBR(ctx, a, id, confirmed); !errors.Is(err, ErrConflict) {
			t.Fatalf("stale %+v: %v", confirmed, err)
		}
	}
	if n := countQuery(t, s, `SELECT COUNT(*) FROM copies WHERE work_id = ?`, id); n != 6 {
		t.Fatalf("partial mutation: %d copies", n)
	}
	if _, err := s.LeaveTBR(ctx, a, id, nil); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("nil copies: %v", err)
	}
	visible, err := s.LeaveTBR(ctx, a, id, []ConfirmedCopy{paper, hard})
	if err != nil || !visible {
		t.Fatalf("leave: %v %v", visible, err)
	}
	d, err := s.GetWork(ctx, a, id)
	if err != nil || countQuery(t, s, `SELECT COUNT(*) FROM user_books WHERE user_id = ? AND work_id = ?`, a, id) != 1 || d.UserBook.Status != "none" {
		t.Fatalf("detail: %+v %v", d, err)
	}
	if n := countQuery(t, s, `SELECT COUNT(*) FROM copies WHERE work_id = ? AND format IN ('hardcover','paperback') AND owner_user_id = ?`, id, a); n != 0 {
		t.Fatalf("print copies left: %d", n)
	}
	if n := countQuery(t, s, `SELECT COUNT(*) FROM copies WHERE work_id = ?`, id); n != 4 {
		t.Fatalf("retained copies: %d", n)
	}
	other, err := s.GetWork(ctx, b, id)
	if err != nil || other.UserBook.Status != "reading" {
		t.Fatalf("other user: %+v %v", other, err)
	}
	unread, _, err := s.ListWorks(ctx, a, ListFilter{ReadingState: "unread"})
	if err != nil || len(unread) != 1 || unread[0].ID != id {
		t.Fatalf("unread: %+v %v", unread, err)
	}
	if _, err := s.LeaveTBR(ctx, a, id, []ConfirmedCopy{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("repeat leave: %v", err)
	}
}

func TestLeaveTBREmptyEntryLeavesShelfAndQueue(t *testing.T) {
	t.Parallel()
	s, a, b := setupAuthorTestStore(t)
	ctx := t.Context()
	first, wish, last := tbrWork(t, s, a, "First"), tbrWork(t, s, a, "Wish"), tbrWork(t, s, a, "Last")
	printOnly := tbrWork(t, s, a, "Print only")
	print := addCopy(t, s, a, printOnly, "hardcover", 1)
	bobTBR := "tbr"
	revealTo(t, s, b, wish)
	if _, err := s.UpsertUserState(ctx, b, wish, UserStateInput{Status: &bobTBR}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{first, wish, last} {
		if err := s.AddToUpNext(ctx, a, id, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO impression_extractions (user_id, work_id, status, job_id, updated_at) VALUES (?, ?, 'skipped', 'job', 1)`, a, wish); err != nil {
		t.Fatal(err)
	}
	if visible, err := s.LeaveTBR(ctx, a, wish, []ConfirmedCopy{}); err != nil || visible {
		t.Fatalf("leave wish: %v %v", visible, err)
	}
	if _, err := s.GetWork(ctx, a, wish); !errors.Is(err, ErrNotFound) {
		t.Fatalf("wish still visible: %v", err)
	}
	if n := countQuery(t, s, `SELECT COUNT(*) FROM impression_extractions WHERE user_id = ?`, a); n != 0 {
		t.Fatalf("extraction job left: %d", n)
	}
	queue, _, err := s.GetUpNext(ctx, a)
	if err != nil || len(queue) != 2 || queue[0].ID != first || queue[1].ID != last {
		t.Fatalf("queue: %+v %v", queue, err)
	}
	if n := countQuery(t, s, `SELECT COUNT(*) FROM user_up_next WHERE user_id = ? AND position IN (1, 2)`, a); n != 2 {
		t.Fatalf("queue positions not contiguous: %d", n)
	}
	if bob, err := s.GetWork(ctx, b, wish); err != nil || bob.UserBook.Status != "tbr" {
		t.Fatalf("bob: %+v %v", bob, err)
	}
	if visible, err := s.LeaveTBR(ctx, a, printOnly, []ConfirmedCopy{print}); err != nil || visible {
		t.Fatalf("leave print only: %v %v", visible, err)
	}
	if n := countQuery(t, s, `SELECT COUNT(*) FROM works WHERE id IN (?, ?)`, wish, printOnly); n != 2 {
		t.Fatalf("shared catalog deleted: %d", n)
	}
}

func TestLeaveTBRRetainsPersonalData(t *testing.T) {
	t.Parallel()
	s, a, _ := setupAuthorTestStore(t)
	ctx := t.Context()
	rating, reflection := 4.5, "notes"
	annotate := map[string]func(id string){
		"rating":     func(id string) { mustUpsert(t, s, a, id, UserStateInput{Rating: &rating}) },
		"reflection": func(id string) { mustUpsert(t, s, a, id, UserStateInput{Reflection: &reflection}) },
		"tags":       func(id string) { mustUpsert(t, s, a, id, UserStateInput{Tags: []string{"gift"}}) },
		"impression": func(id string) { mustUpsert(t, s, a, id, UserStateInput{Impression: &Impression{Summary: "fun"}}) },
		"overflow": func(id string) {
			if _, err := s.db.ExecContext(ctx, `UPDATE user_books SET impression_overflow_json = '{"moods":["cozy"]}' WHERE user_id = ? AND work_id = ?`, a, id); err != nil {
				t.Fatal(err)
			}
		},
		"run": func(id string) {
			if _, err := s.AddReadRun(ctx, a, id, ReadRunInput{Status: "finished", FinishedAt: "2026-01-02"}); err != nil {
				t.Fatal(err)
			}
			tbr := "tbr"
			mustUpsert(t, s, a, id, UserStateInput{Status: &tbr})
		},
	}
	for name, setup := range annotate {
		id := tbrWork(t, s, a, name)
		print := addCopy(t, s, a, id, "paperback", 1)
		setup(id)
		if visible, err := s.LeaveTBR(ctx, a, id, []ConfirmedCopy{print}); err != nil || !visible {
			t.Fatalf("%s: %v %v", name, visible, err)
		}
		d, err := s.GetWork(ctx, a, id)
		if err != nil || countQuery(t, s, `SELECT COUNT(*) FROM user_books WHERE user_id = ? AND work_id = ?`, a, id) != 1 || d.UserBook.Status != "none" {
			t.Fatalf("%s detail: %+v %v", name, d, err)
		}
	}
	reading := tbrWork(t, s, a, "Ordinary")
	addCopy(t, s, a, reading, "hardcover", 1)
	st := "reading"
	mustUpsert(t, s, a, reading, UserStateInput{Status: &st})
	if n := countQuery(t, s, `SELECT COUNT(*) FROM copies WHERE work_id = ?`, reading); n != 1 {
		t.Fatalf("ordinary transition removed copies: %d", n)
	}
	if _, err := s.LeaveTBR(ctx, a, reading, []ConfirmedCopy{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("non-tbr leave: %v", err)
	}
	if n := countQuery(t, s, `SELECT COUNT(*) FROM copies WHERE work_id = ?`, reading); n != 1 {
		t.Fatalf("stale status mutated copies: %d", n)
	}
}

func mustUpsert(t *testing.T, s *Store, userID, workID string, in UserStateInput) {
	t.Helper()
	if _, err := s.UpsertUserState(t.Context(), userID, workID, in); err != nil {
		t.Fatal(err)
	}
}
