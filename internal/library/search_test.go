package library

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestRelevanceAndTypoSearch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)
	create := func(user string, in CreateWorkInput) string {
		t.Helper()
		w, err := s.CreateWork(ctx, user, in)
		if err != nil {
			t.Fatal(err)
		}
		return w.ID
	}
	dune := create(alice, CreateWorkInput{Title: "Dune", Authors: []string{"Frank Herbert"}, Owned: true})
	messiah := create(alice, CreateWorkInput{Title: "Dune Messiah", Authors: []string{"Frank Herbert"}, Owned: true, Format: "audiobook"})
	create(alice, CreateWorkInput{Title: "Children of Dune", Authors: []string{"Frank Herbert"}, Status: "tbr"})
	create(alice, CreateWorkInput{Title: "Emma", Authors: []string{"Jane Austen"}, Owned: true})
	// Bob's invisible catalog entry and private tag must never surface for Alice.
	create(bob, CreateWorkInput{Title: "Dnue Hidden", Authors: []string{"Hidden Writer"}, Status: "tbr"})
	create(bob, CreateWorkInput{Title: "Mars Trilogy", Owned: true, Tags: []string{"secretdune"}})
	if _, err := s.db.ExecContext(ctx, `UPDATE works SET updated_at = updated_at + 100000 WHERE id = ?`, messiah); err != nil {
		t.Fatal(err)
	}

	list := func(f ListFilter) ([]string, int) {
		t.Helper()
		works, total, err := s.ListWorks(ctx, alice, f)
		if err != nil {
			t.Fatal(err)
		}
		titles := make([]string, len(works))
		for i, w := range works {
			titles[i] = w.Title
		}
		return titles, total
	}
	for _, tc := range []struct {
		name string
		f    ListFilter
		want []string
	}{
		{"exact title beats newer sequel", ListFilter{Query: "Dune"}, []string{"Dune", "Dune Messiah", "Children of Dune"}},
		{"explicit sort wins", ListFilter{Query: "dune", Sort: "title"}, []string{"Children of Dune", "Dune", "Dune Messiah"}},
		{"title typo", ListFilter{Query: "Dnue"}, []string{"Dune", "Dune Messiah", "Children of Dune"}},
		{"author typo", ListFilter{Query: "messiah herbrt"}, []string{"Dune Messiah"}},
		{"typo respects filters", ListFilter{Query: "Dnue", Filter: "owned", Format: "physical"}, []string{"Dune"}},
		{"typo never consults tags", ListFilter{Query: "secretdnue"}, []string{}},
		{"strict ignores other users' tags", ListFilter{Query: "secretdune"}, []string{}},
		{"short terms stay strict", ListFilter{Query: "Emm"}, []string{"Emma"}},
		{"short typo finds nothing", ListFilter{Query: "Ema"}, []string{}},
		{"distant typo finds nothing", ListFilter{Query: "Dxnxe"}, []string{}},
	} {
		got, total := list(tc.f)
		if !reflect.DeepEqual(got, tc.want) || total != len(tc.want) {
			t.Fatalf("%s: got %v total %d; want %v", tc.name, got, total, tc.want)
		}
	}

	// Totals are computed before paging and pages keep the relevance order.
	for _, q := range []string{"dune", "dnue"} {
		var got []string
		for offset := 0; offset < 3; offset += 2 {
			page, total := list(ListFilter{Query: q, Limit: 2, Offset: offset})
			if total != 3 {
				t.Fatalf("%q offset %d total %d", q, offset, total)
			}
			got = append(got, page...)
		}
		if want := []string{"Dune", "Dune Messiah", "Children of Dune"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("%q paged = %v", q, got)
		}
	}

	// Text checks share the ranking and the typo fallback without calling upstream.
	r := &recordingResolver{}
	for _, q := range []string{"Dune", "Dnue"} {
		c, err := s.CheckBook(ctx, alice, q, r)
		if err != nil || c.Work == nil || c.Work.ID != dune || c.MatchedBy != "search" || r.calls != 0 || r.searches != 0 {
			t.Fatalf("check %q: %+v %v calls=%d searches=%d", q, c, err, r.calls, r.searches)
		}
	}
}

func TestTypoSearchEditDistance(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		a, b string
		want int
	}{{"dune", "dune", 0}, {"dnue", "dune", 1}, {"herbrt", "herbert", 1}, {"", "abc", 3}, {"brontë", "bronte", 1}} {
		if got := editDistance(tc.a, tc.b); got != tc.want {
			t.Fatalf("editDistance(%q,%q)=%d want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestCheckTextMissReturnsUpstreamCandidates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)
	dune, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Dune", Authors: []string{"Frank Herbert"}, Owned: true, Format: "audiobook", OpenLibraryWorkKey: "/works/dune"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateWork(ctx, bob, CreateWorkInput{Title: "Hidden", Authors: []string{"Secret"}, Status: "tbr", OpenLibraryWorkKey: "/works/hidden"}); err != nil {
		t.Fatal(err)
	}
	const q = "arrakis chronicles"

	if c, err := s.CheckBook(ctx, alice, q, nil); err != nil || c.Candidates != nil || c.Candidate != nil || c.Verdict != "not_in_library" {
		t.Fatalf("disabled metadata: %+v %v", c, err)
	}

	r := &recordingResolver{found: []CandidateBook{
		{Title: "Dune (Deluxe)", Authors: []string{"Frank Herbert"}, OpenLibraryWorkKey: "/works/dune", ISBN13: "9780593099322", CoverURL: "https://covers.example/dune.jpg"},
		{Title: "Hidden", Authors: []string{"Secret"}, OpenLibraryWorkKey: "/works/hidden"},
		{Title: "Brand New Book", Authors: []string{"Someone"}, OpenLibraryWorkKey: "/works/new"},
	}}
	c, err := s.CheckBook(ctx, alice, q, r)
	if err != nil || r.searches != 1 || r.calls != 0 || len(c.Candidates) != 3 {
		t.Fatalf("candidates: %+v %v searches=%d", c, err, r.searches)
	}
	owned := c.Candidates[0]
	if owned.Candidate.ISBN13 != "9780593099322" || owned.Work == nil || owned.Work.ID != dune.ID ||
		owned.MatchedBy != "work_openlibrary_work_key" || owned.Verdict != "owned_unread" {
		t.Fatalf("owned candidate: %+v", owned)
	}
	for _, cc := range c.Candidates[1:] {
		if cc.Work != nil || cc.Verdict != "not_in_library" || cc.MatchedBy != "none" || cc.HouseholdActivity != nil {
			t.Fatalf("unmatched or invisible candidate leaked: %+v", cc)
		}
	}
	if c.Candidate == nil || c.Candidate.Title != "Dune (Deluxe)" || c.Work == nil || c.Work.ID != dune.ID || c.Verdict != owned.Verdict || c.Headline != owned.Headline {
		t.Fatalf("initial choice: %+v", c)
	}

	r = &recordingResolver{}
	if c, err := s.CheckBook(ctx, alice, q, r); err != nil || r.searches != 1 || c.Candidates != nil || c.LookupError != "" || c.Verdict != "not_in_library" {
		t.Fatalf("no match: %+v %v", c, err)
	}
	r = &recordingResolver{searchErr: errors.New("open library search: upstream 503")}
	if c, err := s.CheckBook(ctx, alice, q, r); err != nil || c.Candidates != nil || c.LookupError != "open library search: upstream 503" {
		t.Fatalf("outage: %+v %v", c, err)
	}
}
