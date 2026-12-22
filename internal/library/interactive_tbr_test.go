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
