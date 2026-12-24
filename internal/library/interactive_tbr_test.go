package library

import (
	"errors"
	"fmt"
	"testing"
)

func TestInteractiveTBRStore(t *testing.T) {
	t.Parallel()
	s, a, b := setupAuthorTestStore(t)
	ctx := t.Context()
	for _, initial := range []string{"none", "tbr", "reading", "read", "dnf"} {
		title := fmt.Sprintf("Conditional %s", initial)
		w, err := s.CreateWork(ctx, a, CreateWorkInput{Title: title, Status: initial})
		if err != nil {
			t.Fatal(err)
		}
		other := "read"
		revealTo(t, s, b, w.ID)
		if _, err := s.UpsertUserState(ctx, b, w.ID, UserStateInput{Status: &other}); err != nil {
			t.Fatal(err)
		}
		reflection := "personal"
		if _, err := s.UpsertUserState(ctx, a, w.ID, UserStateInput{Reflection: &reflection}); err != nil {
			t.Fatal(err)
		}
		if initial == "tbr" {
			if err := s.AddToUpNext(ctx, a, w.ID, nil); err != nil {
				t.Fatal(err)
			}
		}
		tbr := "tbr"
		got, err := s.UpsertUserState(ctx, a, w.ID, UserStateInput{Status: &tbr, StatusIfUnset: true})
		if err != nil {
			t.Fatal(err)
		}
		want := initial
		if want == "none" {
			want = "tbr"
		}
		if got.Status != want || got.Reflection != reflection {
			t.Fatalf("%s: state %+v", initial, got)
		}
		matched, err := s.CreateWork(ctx, a, CreateWorkInput{Title: title, Status: tbr, StatusIfUnset: true})
		if err != nil {
			t.Fatal(err)
		}
		if matched.ID != w.ID || matched.UserBook.Status != want || matched.UserBook.Reflection != reflection || len(matched.ReadRuns) != 0 {
			t.Fatalf("matched: %+v", matched)
		}
		otherWork, err := s.GetWork(ctx, b, w.ID)
		if err != nil || otherWork.UserBook.Status != other {
			t.Fatalf("other: %+v %v", otherWork, err)
		}
		if initial == "tbr" {
			queue, _, err := s.GetUpNext(ctx, a)
			if err != nil || len(queue) != 1 {
				t.Fatalf("queue: %v %v", queue, err)
			}
			if err := s.RemoveFromUpNext(ctx, a, w.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	w, err := s.CreateWork(ctx, a, CreateWorkInput{Title: "Missing caller"})
	if err != nil {
		t.Fatal(err)
	}
	tbr := "tbr"
	revealTo(t, s, b, w.ID)
	got, err := s.UpsertUserState(ctx, b, w.ID, UserStateInput{Status: &tbr, StatusIfUnset: true})
	if err != nil || got.Status != "tbr" {
		t.Fatalf("missing: %+v %v", got, err)
	}
	for _, status := range []string{"", "none", "read"} {
		_, err := s.CreateWork(ctx, a, CreateWorkInput{Title: "Invalid", Status: status, StatusIfUnset: true})
		if !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("create %q: %v", status, err)
		}
		var p *string
		if status != "" {
			p = &status
		}
		_, err = s.UpsertUserState(ctx, a, w.ID, UserStateInput{Status: p, StatusIfUnset: true})
		if !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("update %q: %v", status, err)
		}
	}
}

func TestInteractiveTBRMatchedAndExplicitStore(t *testing.T) {
	t.Parallel()
	s, a, b := setupAuthorTestStore(t)
	ctx := t.Context()
	original, err := s.CreateWork(ctx, a, CreateWorkInput{Title: "Direct matched", Status: "none"})
	if err != nil {
		t.Fatal(err)
	}
	for _, user := range []string{a, b} {
		got, err := s.CreateWork(ctx, user, CreateWorkInput{Title: "Direct matched", Status: "tbr", StatusIfUnset: true})
		if err != nil || got.ID != original.ID || got.UserBook.Status != "tbr" {
			t.Fatalf("matched %s: %+v %v", user, got, err)
		}
	}
	created, err := s.CreateWork(ctx, a, CreateWorkInput{Title: "Direct new", Status: "tbr", StatusIfUnset: true})
	if err != nil || created.UserBook.Status != "tbr" || len(created.ReadRuns) != 0 {
		t.Fatalf("new: %+v %v", created, err)
	}
	read := "read"
	if _, err := s.UpsertUserState(ctx, a, original.ID, UserStateInput{Status: &read}); err != nil {
		t.Fatal(err)
	}
	got, err := s.CreateWork(ctx, a, CreateWorkInput{Title: "Direct matched", Status: "tbr"})
	if err != nil || got.UserBook.Status != "tbr" {
		t.Fatalf("explicit create: %+v %v", got, err)
	}
	if _, err := s.UpsertUserState(ctx, a, original.ID, UserStateInput{Status: &read}); err != nil {
		t.Fatal(err)
	}
	tbr := "tbr"
	state, err := s.UpsertUserState(ctx, a, original.ID, UserStateInput{Status: &tbr})
	if err != nil || state.Status != "tbr" {
		t.Fatalf("explicit update: %+v %v", state, err)
	}
}

func TestPrintAcquisitionDefaultsTBR(t *testing.T) {
	t.Parallel()
	s, a, b := setupAuthorTestStore(t)
	ctx := t.Context()
	status := func(user, workID string) string {
		t.Helper()
		w, err := s.GetWork(ctx, user, workID)
		if errors.Is(err, ErrNotFound) {
			return "missing"
		}
		if err != nil {
			t.Fatal(err)
		}
		return w.UserBook.Status
	}

	// New owned works: print (including the paperback default) lands on TBR;
	// digital stays unset; an explicit status from the same request wins.
	for _, tc := range []struct{ format, status, want string }{
		{"hardcover", "", "tbr"}, {"paperback", "none", "tbr"}, {"", "", "tbr"},
		{"ebook", "", "none"}, {"audiobook", "", "none"},
		{"hardcover", "read", "read"}, {"paperback", "dnf", "dnf"}, {"paperback", "reading", "reading"},
	} {
		w, err := s.CreateWork(ctx, a, CreateWorkInput{Title: "New " + tc.format + tc.status, Format: tc.format, Status: tc.status, Owned: true})
		if err != nil || w.UserBook.Status != tc.want {
			t.Fatalf("create %+v: %+v %v", tc, w, err)
		}
	}

	// Direct copy adds on a matched work: missing and none default per caller;
	// active statuses, other fields, Up Next, and other users are untouched.
	w, err := s.CreateWork(ctx, a, CreateWorkInput{Title: "Shared", Status: "none"})
	if err != nil {
		t.Fatal(err)
	}
	note := "mine"
	if _, err := s.UpsertUserState(ctx, a, w.ID, UserStateInput{Reflection: &note}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddToUpNext(ctx, a, w.ID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddCopy(ctx, a, w.ID, CopyInput{Format: "ebook"}); err != nil || status(a, w.ID) != "none" {
		t.Fatalf("ebook copy: %q %v", status(a, w.ID), err)
	}
	if _, err := s.AddCopy(ctx, a, w.ID, CopyInput{Format: "hardcover"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetWork(ctx, a, w.ID)
	if err != nil || got.UserBook.Status != "tbr" || got.UserBook.Reflection != note || got.UpNextPosition == nil || len(got.ReadRuns) != 0 {
		t.Fatalf("print copy: %+v %v", got, err)
	}
	if st := status(b, w.ID); st != "missing" {
		t.Fatalf("other user affected: %q", st)
	}
	if _, err := s.AddCopy(ctx, b, w.ID, CopyInput{Format: "paperback"}); err != nil || status(b, w.ID) != "tbr" {
		t.Fatalf("missing row: %q %v", status(b, w.ID), err)
	}
	reading := "reading"
	if _, err := s.UpsertUserState(ctx, b, w.ID, UserStateInput{Status: &reading}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddCopy(ctx, b, w.ID, CopyInput{Format: "paperback"}); err != nil || status(b, w.ID) != "reading" {
		t.Fatalf("active preserved: %q %v", status(b, w.ID), err)
	}

	// The copy and its TBR default commit or roll back together.
	fresh, err := s.CreateWork(ctx, a, CreateWorkInput{Title: "Rollback"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER block_tbr BEFORE INSERT ON user_books BEGIN SELECT RAISE(ABORT, 'blocked'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddCopy(ctx, b, fresh.ID, CopyInput{Format: "paperback"}); err == nil {
		t.Fatal("expected blocked acquisition")
	}
	if n := countQuery(t, s, `SELECT COUNT(*) FROM copies WHERE work_id = ?`, fresh.ID); n != 0 {
		t.Fatalf("copy survived rollback: %d", n)
	}
}

func TestLastOutcomeRunFallsBackByPrintOwnership(t *testing.T) {
	t.Parallel()
	s, a, b := setupAuthorTestStore(t)
	ctx := t.Context()
	ownership := map[string]func(workID string){
		"print": func(id string) { mustAddCopy(t, s, a, id, "paperback") },
		"none":  func(string) {},
		"ebook": func(id string) { mustAddCopy(t, s, a, id, "ebook") },
		"other": func(id string) { revealTo(t, s, b, id); mustAddCopy(t, s, b, id, "hardcover") },
		"ownerless": func(id string) {
			mustAddCopy(t, s, a, id, "hardcover")
			if _, err := s.db.ExecContext(ctx, `UPDATE copies SET owner_user_id = NULL WHERE work_id = ?`, id); err != nil {
				t.Fatal(err)
			}
		},
		"managed": func(id string) {
			linkABSConnection(t, s, a, "https://abs.example", []byte("tok"))
			copyID := fmt.Sprintf("managed-%s", id)
			if _, err := s.db.ExecContext(ctx, `INSERT INTO copies (id, work_id, format, quantity, source, audiobookshelf_url, created_at, updated_at)
				VALUES (?, ?, 'audiobook', 1, 'audiobookshelf', ?, 1, 1)`, copyID, id, "https://abs.example/item/"+id); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.ExecContext(ctx, `INSERT INTO audiobookshelf_copy_observations (user_id, copy_id) VALUES (?, ?)`, a, copyID); err != nil {
				t.Fatal(err)
			}
		},
	}
	for owned, setup := range ownership {
		for _, outcome := range []string{"read", "dnf"} {
			for _, op := range []string{"delete", "patch"} {
				name := owned + "/" + outcome + "/" + op
				w, err := s.CreateWork(ctx, a, CreateWorkInput{Title: name})
				if err != nil {
					t.Fatal(err)
				}
				setup(w.ID)
				st := outcome
				if _, err := s.UpsertUserState(ctx, a, w.ID, UserStateInput{Status: &st, LogCompletion: true}); err != nil {
					t.Fatal(err)
				}
				runStatus := map[string]string{"read": "finished", "dnf": "dnf"}[outcome]
				// A second matching run keeps the outcome until it is the last one.
				if _, err := s.AddReadRun(ctx, a, w.ID, ReadRunInput{Status: runStatus, FinishedAt: "2020-01-01", Source: "storygraph"}); err != nil {
					t.Fatal(err)
				}
				got, err := s.GetWork(ctx, a, w.ID)
				if err != nil || len(got.ReadRuns) != 2 {
					t.Fatalf("%s: runs %+v %v", name, got, err)
				}
				for i, run := range got.ReadRuns {
					if op == "delete" {
						err = s.DeleteReadRun(ctx, a, run.ID)
					} else {
						_, err = s.UpdateReadRun(ctx, a, run.ID, ReadRunPatch{Status: "reading"})
					}
					if err != nil {
						t.Fatal(err)
					}
					want := outcome
					if i == 1 {
						want = map[bool]string{true: "tbr", false: "none"}[owned == "print"]
					}
					after, err := s.GetWork(ctx, a, w.ID)
					if err != nil || after.UserBook.Status != want {
						t.Fatalf("%s run %d: status %q want %q %v", name, i, after.UserBook.Status, want, err)
					}
				}
				if n := countQuery(t, s, `SELECT COUNT(*) FROM read_runs WHERE work_id = ? AND status IN ('finished', 'dnf')`, w.ID); n != 0 {
					t.Fatalf("%s: history created: %d", name, n)
				}
			}
		}
	}
}

func mustAddCopy(t *testing.T, s *Store, userID, workID, format string) {
	t.Helper()
	if _, err := s.AddCopy(t.Context(), userID, workID, CopyInput{Format: format}); err != nil {
		t.Fatal(err)
	}
}
