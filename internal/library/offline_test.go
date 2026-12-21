package library

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestOfflineWorksVisibilityAndVerdict(t *testing.T) {
	t.Parallel()
	s, alice, bob := audiobookFixture(t)
	ctx := t.Context()
	create := func(user string, input CreateWorkInput) *WorkDetail {
		t.Helper()
		w, err := s.CreateWork(ctx, user, input)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	rating := 4.5
	shared := create(bob, CreateWorkInput{Title: "Shared", ISBN: "9780441172719", Authors: []string{"Author"}, SeriesName: "Series", Owned: true, Status: "read", Rating: &rating, Tags: []string{"secret-tag"}})
	secret, reading := "secret-review-and-notes", "reading"
	if _, err := s.UpsertUserState(ctx, bob, shared.ID, UserStateInput{Review: &secret, PrivateNotes: &secret}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertUserState(ctx, alice, shared.ID, UserStateInput{Status: &reading}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddCopy(ctx, alice, shared.ID, CopyInput{Quantity: 2, Notes: secret}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO editions(id,work_id,isbn13,created_at) VALUES('secondary',?,'9780441478125',1)`, shared.ID); err != nil {
		t.Fatal(err)
	}
	create(bob, CreateWorkInput{Title: "Bob private work", Status: "tbr"})
	tracked := create(alice, CreateWorkInput{Title: "Tracked", Status: "tbr"})
	runOnly := create(alice, CreateWorkInput{Title: "Run only"})
	if _, err := s.AddReadRun(ctx, alice, runOnly.ID, ReadRunInput{Status: "finished", FinishedAt: "2025-01-01"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM user_books WHERE work_id=?`, runOnly.ID); err != nil {
		t.Fatal(err)
	}

	works, err := s.OfflineWorks(ctx, alice)
	if err != nil || len(works) != 3 {
		t.Fatalf("offline works=%+v err=%v", works, err)
	}
	byID := map[string]OfflineWork{}
	for _, w := range works {
		byID[w.ID] = w
		if w.Authors == nil || w.Series == nil || w.ISBN10s == nil || w.ISBN13s == nil || w.OwnedFormats == nil {
			t.Fatalf("null lists: %+v", w)
		}
	}
	w := byID[shared.ID]
	check, err := s.CheckBook(ctx, alice, "9780441478125", nil)
	if err != nil || check.Work == nil || check.Work.ID != shared.ID || w.OwnedCopies != 3 || w.UserStatus != "reading" || w.Verdict != "owned_reading" || w.Verdict != check.Verdict || w.Headline != check.Headline {
		t.Fatalf("snapshot=%+v check=%+v err=%v", w, check, err)
	}
	if !reflect.DeepEqual(w.ISBN10s, []string{"0441172717", "0441478123"}) || !reflect.DeepEqual(w.ISBN13s, []string{"9780441172719", "9780441478125"}) || len(w.Authors) != 1 || len(w.Series) != 1 {
		t.Fatalf("offline metadata: %+v", w)
	}
	if byID[tracked.ID].Verdict != "not_owned_tbr" || byID[runOnly.ID].ID == "" {
		t.Fatalf("missing personal works: %+v", byID)
	}
	raw, err := json.Marshal(works)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{secret, "secret-tag", "Bob private work", bob, "rating", "read_runs", "private_notes", "household_activity"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("snapshot leaked %q: %s", forbidden, raw)
		}
	}
}

func TestOfflineWorksNoPaginationLimit(t *testing.T) {
	t.Parallel()
	s, alice, _ := audiobookFixture(t)
	ctx := t.Context()
	works, err := s.OfflineWorks(ctx, alice)
	if err != nil || works == nil || len(works) != 0 {
		t.Fatalf("empty works=%+v err=%v", works, err)
	}
	for n := range 501 {
		id := fmt.Sprintf("work-%03d", n)
		if _, err := s.db.ExecContext(ctx, `INSERT INTO works(id,title,sort_title,normalized_key,created_at,updated_at) VALUES(?,?,?,?,0,0)`, id, id, id, id); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, `INSERT INTO user_books(user_id,work_id,updated_at) VALUES(?,?,0)`, alice, id); err != nil {
			t.Fatal(err)
		}
	}
	works, err = s.OfflineWorks(ctx, alice)
	if err != nil || len(works) != 501 {
		t.Fatalf("len=%d err=%v", len(works), err)
	}
	for n, w := range works {
		if w.ID != fmt.Sprintf("work-%03d", n) {
			t.Fatalf("unexpected offline work at %d: %+v", n, w)
		}
	}
}
