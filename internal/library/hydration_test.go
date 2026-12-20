package library

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

func TestWorkSummaryAgreesWithDetail(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)
	rating := 4.25
	w, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Shared", Owned: true, Status: "read", Rating: &rating, Tags: []string{"Favourite"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddCopy(ctx, alice, w.ID, CopyInput{Quantity: 2, Format: "hardcover"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddReadRun(ctx, alice, w.ID, ReadRunInput{Status: "finished", FinishedAt: "2025-02-01"}); err != nil {
		t.Fatal(err)
	}
	for _, userID := range []string{alice, bob, ""} {
		d, err := s.GetWork(ctx, userID, w.ID)
		if err != nil {
			t.Fatal(err)
		}
		if d.OwnedCopies != 3 || !d.Owned || len(d.Copies) != 2 {
			t.Fatalf("user %q: unexpected copies: %+v", userID, d)
		}
		if d.UserStatus != d.UserBook.Status || !reflect.DeepEqual(d.UserRating, d.UserBook.Rating) || !reflect.DeepEqual(d.Tags, d.UserBook.Tags) {
			t.Fatalf("user %q: summary and detail disagree: %+v", userID, d)
		}
		if userID == alice {
			if d.UserStatus != "read" || d.UserRating == nil || *d.UserRating != rating || !reflect.DeepEqual(d.Tags, []string{"Favourite"}) || d.ReadCount != 1 || d.LastFinishedAt != "2025-02-01" {
				t.Fatalf("caller state: %+v", d)
			}
		} else if d.UserStatus != "none" || d.UserRating != nil || len(d.Tags) != 0 || len(d.ReadRuns) != 0 || d.ReadCount != 0 || d.LastFinishedAt != "" {
			t.Fatalf("user %q: leaked personal state: %+v", userID, d)
		}
		list, total, err := s.ListWorks(ctx, userID, ListFilter{})
		if err != nil || total != 1 || len(list) != 1 || !reflect.DeepEqual(list[0], d.WorkSummary) {
			t.Fatalf("user %q: list and detail disagree: %+v total=%d err=%v", userID, list, total, err)
		}
	}
}

func TestWorkHydrationReadError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, _ := audiobookFixture(t)
	w, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Broken catalog", Authors: []string{"Writer"}})
	if err != nil {
		t.Fatal(err)
	}
	// Visibility and the work row still work, but a hydration query fails.
	if _, err := s.db.ExecContext(ctx, "ALTER TABLE work_authors RENAME TO broken_work_authors"); err != nil {
		t.Fatal(err)
	}
	if d, err := s.GetWork(ctx, alice, w.ID); err == nil || !strings.Contains(err.Error(), "work_authors") || d != nil {
		t.Fatalf("GetWork: detail=%+v err=%v", d, err)
	}
	if list, total, err := s.ListWorks(ctx, alice, ListFilter{Sort: "title"}); err == nil || !strings.Contains(err.Error(), "work_authors") || list != nil || total != 0 {
		t.Fatalf("ListWorks: list=%+v total=%d err=%v", list, total, err)
	}
}
