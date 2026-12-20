package library

import (
	"context"
	"reflect"
	"testing"
)

func TestListWorksFiltersAndSortsBeforePagination(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)
	for _, in := range []struct {
		title, author string
		rating        float64
		finished      string
	}{
		{"A", "Zulu", 1, "2025-03-01"},
		{"B", "alpha", 3, ""},
		{"C", "Bravo", 5, "2025-01-01"},
		{"D", "alpha", 3, "2025-02-01"},
		{"E", "Charlie", 2, "2025-04-01"},
	} {
		w, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: in.title, Authors: []string{in.author, "Aardvark"}, Rating: &in.rating, Tags: []string{"Focus"}})
		if err != nil {
			t.Fatal(err)
		}
		if in.finished != "" {
			if _, err := s.AddReadRun(ctx, alice, w.ID, ReadRunInput{Status: "finished", FinishedAt: in.finished}); err != nil {
				t.Fatal(err)
			}
		}
	}
	otherRating := 5.0
	other, err := s.CreateWork(ctx, bob, CreateWorkInput{Title: "F", Owned: true, Authors: []string{"Aardvark"}, Rating: &otherRating, Tags: []string{"Focus"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddReadRun(ctx, bob, other.ID, ReadRunInput{Status: "finished", FinishedAt: "2026-01-01"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		sort, tag string
		want      []string
	}{
		{"title", " fOcUs ", []string{"A", "B", "C", "D", "E"}},
		{"author", "Focus", []string{"B", "D", "C", "E", "A"}},
		{"rating", "Focus", []string{"C", "B", "D", "E", "A"}},
		{"finished", "Focus", []string{"E", "A", "D", "C", "B"}},
		{"rating", "", []string{"C", "B", "D", "E", "A", "F"}},
		{"finished", "", []string{"E", "A", "D", "C", "B", "F"}},
	} {
		t.Run(tc.sort+"/"+tc.tag, func(t *testing.T) {
			var got []string
			for offset := 0; offset <= len(tc.want); offset += 2 {
				page, total, err := s.ListWorks(ctx, alice, ListFilter{Sort: tc.sort, Tag: tc.tag, Limit: 2, Offset: offset})
				if err != nil || total != len(tc.want) || len(page) != min(2, len(tc.want)-offset) {
					t.Fatalf("offset %d: page=%+v total=%d err=%v", offset, page, total, err)
				}
				for _, w := range page {
					got = append(got, w.Title)
				}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("paginated order %v; want %v", got, tc.want)
			}
		})
	}
}
