package library

import (
	"context"
	"errors"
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
		{"rating", "", []string{"C", "B", "D", "E", "A"}},
		{"finished", "", []string{"E", "A", "D", "C", "B"}},
	} {
		t.Run(tc.sort+"/"+tc.tag, func(t *testing.T) {
			var got []string
			for offset := 0; offset <= len(tc.want); offset += 2 {
				page, total, err := s.ListWorks(ctx, alice, ListFilter{Sort: tc.sort, Tags: []string{tc.tag}, Limit: 2, Offset: offset})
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
	page, total, err = s.ListWorks(ctx, alice, ListFilter{Filter: "unowned_tbr", Tags: []string{"focus"}, Sort: "title", Limit: 50})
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
		{bob, "", []string{ids["Match A"], ids["Match B"]}},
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

func TestListWorksComposableAxesAndStats(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)

	create := func(userID, title, status string, owned bool, format string, genres, tags []string) string {
		t.Helper()
		w, err := s.CreateWork(ctx, userID, CreateWorkInput{
			Title: title, Owned: owned, Format: format, Tags: tags,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(genres) > 0 {
			if _, err := s.UpdateWork(ctx, userID, w.ID, UpdateWorkInput{Genres: &genres}); err != nil {
				t.Fatal(err)
			}
		}
		if status == "" {
			if _, err := s.db.ExecContext(ctx, `DELETE FROM user_books WHERE user_id = ? AND work_id = ?`, userID, w.ID); err != nil {
				t.Fatal(err)
			}
			return w.ID
		}
		if _, err := s.UpsertUserState(ctx, userID, w.ID, UserStateInput{Status: &status}); err != nil {
			t.Fatal(err)
		}
		return w.ID
	}

	// Owned works for Alice across reading states and formats.
	missingRow := create(alice, "Owned MissingRow", "none", true, "paperback", []string{"Sci-Fi"}, nil)
	if _, err := s.db.ExecContext(ctx, "DELETE FROM user_books WHERE user_id=? AND work_id=?", alice, missingRow); err != nil {
		t.Fatal(err)
	}
	create(bob, "Other reader owned", "read", true, "paperback", nil, nil)
	create(alice, "Owned None", "none", true, "hardcover", nil, nil)
	ownedTBR := create(alice, "Owned TBR", "tbr", true, "paperback", []string{"Sci-Fi"}, []string{"Focus"})
	create(alice, "Owned Reading", "reading", true, "audiobook", []string{"Sci-Fi"}, nil)
	create(alice, "Owned Read", "read", true, "paperback", nil, []string{"Focus"})
	create(alice, "Owned DNF", "dnf", true, "ebook", nil, nil)

	// Unowned works for Alice across reading states.
	create(alice, "Unowned None", "none", false, "", nil, nil)
	wish := create(alice, "Unowned TBR", "tbr", false, "", []string{"Sci-Fi"}, []string{"Focus"})
	create(alice, "Unowned Reading", "reading", false, "", nil, nil)
	create(alice, "Unowned Read", "read", false, "", nil, []string{"Focus"})
	create(alice, "Unowned DNF", "dnf", false, "", nil, nil)

	pos1, pos2 := 1, 2
	// Invisible unowned work belonging only to Bob must never leak under ownership=not_owned.
	bobSecret := create(bob, "Bob Secret Wish", "tbr", false, "", []string{"Sci-Fi"}, nil)
	if err := s.AddToUpNext(ctx, bob, bobSecret, &pos1); err != nil {
		t.Fatal(err)
	}

	// Alice's Up Next queue: Wishlist book at position 1, Owned TBR at position 2.
	if err := s.AddToUpNext(ctx, alice, wish, &pos1); err != nil {
		t.Fatal(err)
	}
	if err := s.AddToUpNext(ctx, alice, ownedTBR, &pos2); err != nil {
		t.Fatal(err)
	}

	titles := func(f ListFilter) ([]string, int) {
		t.Helper()
		rows, total, err := s.ListWorks(ctx, alice, f)
		if err != nil {
			t.Fatalf("ListWorks(%+v): %v", f, err)
		}
		out := make([]string, len(rows))
		for i, w := range rows {
			out[i] = w.Title
		}
		return out, total
	}

	// Cross-axis combinations (title sorted for determinism unless testing queue order).
	for _, tc := range []struct {
		name string
		f    ListFilter
		want []string
	}{
		{"owned_all", ListFilter{Ownership: "owned", Sort: "title"}, []string{"Owned DNF", "Owned MissingRow", "Owned None", "Owned Read", "Owned Reading", "Owned TBR"}},
		{"not_owned_all", ListFilter{Ownership: "not_owned", Sort: "title"}, []string{"Unowned DNF", "Unowned None", "Unowned Read", "Unowned Reading", "Unowned TBR"}},
		{"all_unread", ListFilter{ReadingState: "unread", Sort: "title"}, []string{"Owned MissingRow", "Owned None", "Owned TBR", "Unowned None", "Unowned TBR"}},
		{"owned_unread", ListFilter{Ownership: "owned", ReadingState: "unread", Sort: "title"}, []string{"Owned MissingRow", "Owned None", "Owned TBR"}},
		{"not_owned_unread", ListFilter{Ownership: "not_owned", ReadingState: "unread", Sort: "title"}, []string{"Unowned None", "Unowned TBR"}},
		{"owned_tbr", ListFilter{Ownership: "owned", ReadingState: "tbr", Sort: "title"}, []string{"Owned TBR"}},
		{"wishlist", ListFilter{Ownership: "not_owned", ReadingState: "tbr", Sort: "title"}, []string{"Unowned TBR"}},
		{"all_tbr", ListFilter{ReadingState: "tbr", Sort: "title"}, []string{"Owned TBR", "Unowned TBR"}},
		{"owned_reading", ListFilter{Ownership: "owned", ReadingState: "reading", Sort: "title"}, []string{"Owned Reading"}},
		{"not_owned_reading", ListFilter{Ownership: "not_owned", ReadingState: "reading", Sort: "title"}, []string{"Unowned Reading"}},
		{"owned_read", ListFilter{Ownership: "owned", ReadingState: "read", Sort: "title"}, []string{"Owned Read"}},
		{"not_owned_read", ListFilter{Ownership: "not_owned", ReadingState: "read", Sort: "title"}, []string{"Unowned Read"}},
		{"owned_dnf", ListFilter{Ownership: "owned", ReadingState: "dnf", Sort: "title"}, []string{"Owned DNF"}},
		{"not_owned_dnf", ListFilter{Ownership: "not_owned", ReadingState: "dnf", Sort: "title"}, []string{"Unowned DNF"}},
		{"up_next_queue_order", ListFilter{ReadingState: "up_next"}, []string{"Unowned TBR", "Owned TBR"}},
		{"owned_up_next_queue_order", ListFilter{Ownership: "owned", ReadingState: "up_next"}, []string{"Owned TBR"}},
		{"not_owned_up_next_queue_order", ListFilter{Ownership: "not_owned", ReadingState: "up_next"}, []string{"Unowned TBR"}},
		{"up_next_explicit_sort_wins", ListFilter{ReadingState: "up_next", Sort: "title"}, []string{"Owned TBR", "Unowned TBR"}},
		{"up_next_query_keeps_queue_order", ListFilter{ReadingState: "up_next", Query: "TBR"}, []string{"Unowned TBR", "Owned TBR"}},
		{"owned_physical", ListFilter{Ownership: "owned", Format: "physical", Sort: "title"}, []string{"Owned MissingRow", "Owned None", "Owned Read", "Owned TBR"}},
		{"owned_audiobook", ListFilter{Ownership: "owned", Format: "audiobook", Sort: "title"}, []string{"Owned Reading"}},
		{"not_owned_physical_empty", ListFilter{Ownership: "not_owned", Format: "physical", Sort: "title"}, []string{}},
		{"not_owned_audiobook_empty", ListFilter{Ownership: "not_owned", Format: "audiobook", Sort: "title"}, []string{}},
		{"filter_all_with_axes", ListFilter{Filter: "all", Ownership: "owned", ReadingState: "read", Sort: "title"}, []string{"Owned Read"}},
		{"axes_with_explicit_all_legacy", ListFilter{Filter: "owned_unread", Ownership: "all", ReadingState: "all", Sort: "title"}, []string{"Owned MissingRow", "Owned None", "Owned TBR"}},
		{"compose_genre_tag_query", ListFilter{Ownership: "not_owned", ReadingState: "tbr", Genres: []string{"sci-fi"}, Tags: []string{"focus"}, Query: "unowned"}, []string{"Unowned TBR"}},
		{"typo_respects_axes", ListFilter{Ownership: "not_owned", ReadingState: "read", Query: "unownd"}, []string{"Unowned Read"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, total := titles(tc.f)
			if total != len(tc.want) || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v total=%d; want %v total=%d", got, total, tc.want, len(tc.want))
			}
		})
	}

	// Legacy filter aliases must match their exact normalized axis pairs.
	for _, tc := range []struct {
		legacy string
		axes   ListFilter
	}{
		{"all", ListFilter{Ownership: "all", ReadingState: "all"}},
		{"owned", ListFilter{Ownership: "owned", ReadingState: "all"}},
		{"owned_unread", ListFilter{Ownership: "owned", ReadingState: "unread"}},
		{"unowned_tbr", ListFilter{Ownership: "not_owned", ReadingState: "tbr"}},
		{"tbr", ListFilter{Ownership: "all", ReadingState: "tbr"}},
		{"reading", ListFilter{Ownership: "all", ReadingState: "reading"}},
		{"read", ListFilter{Ownership: "all", ReadingState: "read"}},
		{"dnf", ListFilter{Ownership: "all", ReadingState: "dnf"}},
		{"up_next", ListFilter{Ownership: "all", ReadingState: "up_next"}},
	} {
		gotLegacy, totalLegacy := titles(ListFilter{Filter: tc.legacy})
		gotAxes, totalAxes := titles(tc.axes)
		if totalLegacy != totalAxes || !reflect.DeepEqual(gotLegacy, gotAxes) {
			t.Fatalf("legacy %q = (%v, %d); axes %+v = (%v, %d)", tc.legacy, gotLegacy, totalLegacy, tc.axes, gotAxes, totalAxes)
		}
	}

	// Pagination total counts full filtered result.
	page, total, err := s.ListWorks(ctx, alice, ListFilter{Ownership: "owned", ReadingState: "unread", Sort: "title", Limit: 1, Offset: 1})
	if err != nil || total != 3 || len(page) != 1 || page[0].Title != "Owned None" {
		t.Fatalf("paginated owned+unread: page=%+v total=%d err=%v", page, total, err)
	}

	// Invalid values and disallowed legacy+axis combinations fail explicitly.
	for _, bad := range []ListFilter{
		{Ownership: "borrowed"},
		{Ownership: "   "},
		{ReadingState: "someday"},
		{ReadingState: "   "},
		{Filter: "everything"},
		{Filter: "   "},
		{Filter: "owned_unread", Ownership: "owned"},
		{Filter: "owned_unread", ReadingState: "unread"},
		{Filter: "tbr", Ownership: "not_owned"},
		{Filter: "owned", ReadingState: "read"},
		{Filter: "up_next", Ownership: "owned"},
	} {
		if rows, total, err := s.ListWorks(ctx, alice, bad); !errors.Is(err, ErrInvalidInput) || rows != nil || total != 0 {
			t.Fatalf("ListWorks(%+v) = (%v, %d, %v); want ErrInvalidInput", bad, rows, total, err)
		}
	}

	// Stats snapshots match exact axis totals across years.
	assertStatsParity := func(year string) {
		t.Helper()
		stats, err := s.Stats(ctx, alice, year)
		if err != nil {
			t.Fatal(err)
		}
		_, ownedTot := titles(ListFilter{Ownership: "owned"})
		_, tbrTot := titles(ListFilter{ReadingState: "tbr"})
		_, wishTot := titles(ListFilter{Ownership: "not_owned", ReadingState: "tbr"})
		_, ownedUnreadTot := titles(ListFilter{Ownership: "owned", ReadingState: "unread"})
		if stats.Summary.OwnedWorks != ownedTot || stats.Summary.TBRCount != tbrTot || stats.Summary.UnownedTBR != wishTot || stats.Summary.OwnedUnread != ownedUnreadTot {
			t.Fatalf("year %s stats (%d,%d,%d,%d) != filter totals (%d,%d,%d,%d)",
				year,
				stats.Summary.OwnedWorks, stats.Summary.TBRCount, stats.Summary.UnownedTBR, stats.Summary.OwnedUnread,
				ownedTot, tbrTot, wishTot, ownedUnreadTot)
		}
	}
	assertStatsParity("2026")
	assertStatsParity("2019")

	// Acquiring a copy removes a work from Wishlist without changing its TBR status.
	if _, err := s.AddCopy(ctx, alice, wish, CopyInput{Format: "hardcover", Quantity: 1}); err != nil {
		t.Fatal(err)
	}
	ub, err := s.loadUserBook(ctx, alice, wish)
	if err != nil || ub.Status != "tbr" {
		t.Fatalf("wish status after copy = %q err=%v; want tbr", ub.Status, err)
	}
	if got, total := titles(ListFilter{Ownership: "not_owned", ReadingState: "tbr"}); total != 0 || len(got) != 0 {
		t.Fatalf("wishlist after copy = %v total=%d; want empty", got, total)
	}
	if got, total := titles(ListFilter{Ownership: "owned", ReadingState: "tbr", Sort: "title"}); total != 2 || !reflect.DeepEqual(got, []string{"Owned TBR", "Unowned TBR"}) {
		t.Fatalf("owned+tbr after copy = %v total=%d", got, total)
	}
	assertStatsParity("2026")
	assertStatsParity("2019")
}
