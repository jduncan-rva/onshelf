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

func TestListWorksISBNSearchMatchesOnlyExactIdentifiers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, _ := audiobookFixture(t)
	create := func(title, isbn string) string {
		t.Helper()
		w, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: title, ISBN: isbn, Owned: true})
		if err != nil {
			t.Fatal(err)
		}
		return w.ID
	}
	target := create("Target 979", "979-1-03230-569-0")
	create("Other 979", "9791000000015")
	bare := create("Identifierless", "")
	if _, err := s.db.ExecContext(ctx, `INSERT INTO editions(id, work_id, created_at) VALUES ('bare-edition', ?, 1)`, bare); err != nil {
		t.Fatal(err)
	}
	classic := create("Classic 978", "9780306406157")

	for _, tc := range []struct {
		query  string
		offset int
		want   []string
		total  int
	}{
		{"9791032305690", 0, []string{target}, 1},
		{"979-1-03230-569-0", 1, []string{}, 1},
		{"9791000000022", 0, []string{}, 0},
		{"9780306406157", 0, []string{classic}, 1},
		{"0-306-40615-2", 0, []string{classic}, 1},
	} {
		page, total, err := s.ListWorks(ctx, alice, ListFilter{Query: tc.query, Limit: 1, Offset: tc.offset})
		if err != nil {
			t.Fatalf("%s: %v", tc.query, err)
		}
		got := make([]string, 0)
		for _, w := range page {
			got = append(got, w.ID)
		}
		if page == nil || total != tc.total || !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%s offset %d: got %v total %d; want %v total %d", tc.query, tc.offset, got, total, tc.want, tc.total)
		}
	}
}

func TestListWorksUnownedTBRMatchesStats(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)
	add := func(userID, title, status string, owned bool, tags ...string) {
		t.Helper()
		w, err := s.CreateWork(ctx, userID, CreateWorkInput{Title: title, Owned: owned, Tags: tags})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.UpsertUserState(ctx, userID, w.ID, UserStateInput{Status: &status}); err != nil {
			t.Fatal(err)
		}
	}
	add(alice, "Alpha wish", "tbr", false)
	add(alice, "Bravo wish", "tbr", false, "Focus")
	add(alice, "Charlie owned", "tbr", true)
	add(alice, "Delta reading", "reading", false)
	add(alice, "Echo owned", "none", true)
	add(bob, "Foxtrot bob", "tbr", false)

	stats, err := s.Stats(ctx, alice, "2026")
	if err != nil {
		t.Fatal(err)
	}
	page, total, err := s.ListWorks(ctx, alice, ListFilter{Filter: "unowned_tbr", Sort: "title", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, w := range page {
		got = append(got, w.Title)
	}
	if want := []string{"Alpha wish", "Bravo wish"}; !reflect.DeepEqual(got, want) || total != stats.Summary.UnownedTBR {
		t.Fatalf("unowned_tbr = %v total=%d; want %v total=stats %d", got, total, want, stats.Summary.UnownedTBR)
	}
	page, total, err = s.ListWorks(ctx, alice, ListFilter{Filter: "unowned_tbr", Tag: "focus", Sort: "title", Limit: 50})
	if err != nil || total != 1 || len(page) != 1 || page[0].Title != "Bravo wish" {
		t.Fatalf("unowned_tbr with tag: %+v total=%d err=%v", page, total, err)
	}
	page, total, err = s.ListWorks(ctx, alice, ListFilter{Filter: "unowned_tbr", Sort: "title", Limit: 1, Offset: 1})
	if err != nil || total != 2 || len(page) != 1 || page[0].Title != "Bravo wish" {
		t.Fatalf("unowned_tbr page 2: %+v total=%d err=%v", page, total, err)
	}
}

func TestListWorksDateAdded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)
	ids := make(map[string]string)
	for _, title := range []string{"Match A", "Match B", "Match C", "Match D", "Match E"} {
		w, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: title, Owned: true})
		if err != nil {
			t.Fatal(err)
		}
		ids[title] = w.ID
	}
	set := func(user, title, date string) {
		t.Helper()
		if _, err := s.UpsertUserState(ctx, user, ids[title], UserStateInput{DateAdded: &date}); err != nil {
			t.Fatal(err)
		}
	}
	set(alice, "Match A", "2024-01-01")
	set(alice, "Match B", "2025-01-01")
	set(alice, "Match C", "2025-01-01")
	set(alice, "Match D", "")
	if _, err := s.db.ExecContext(ctx, `DELETE FROM user_books WHERE user_id = ? AND work_id = ?`, alice, ids["Match E"]); err != nil {
		t.Fatal(err)
	}
	set(bob, "Match A", "2026-01-01")
	set(bob, "Match B", "2023-01-01")
	for _, tc := range []struct {
		user, query string
		want        []string
	}{
		{alice, "", []string{ids["Match B"], ids["Match C"], ids["Match A"], ids["Match D"], ids["Match E"]}},
		{alice, "Match", []string{ids["Match B"], ids["Match C"], ids["Match A"], ids["Match D"], ids["Match E"]}},
		{bob, "", []string{ids["Match A"], ids["Match B"], ids["Match C"], ids["Match D"], ids["Match E"]}},
	} {
		var got []string
		for offset := 0; offset < len(tc.want); offset += 2 {
			page, total, err := s.ListWorks(ctx, tc.user, ListFilter{Sort: "added", Query: tc.query, Limit: 2, Offset: offset})
			if err != nil || total != len(tc.want) {
				t.Fatalf("total=%d err=%v", total, err)
			}
			for _, w := range page {
				got = append(got, w.ID)
			}
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("user %s query %q: %v want %v", tc.user, tc.query, got, tc.want)
		}
	}
}
