package library

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/db"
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

func TestCheckPunctuationOnlyQueryNeverMatches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)
	aliceWork, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Dune", Authors: []string{"Frank Herbert"}, Owned: true, Format: "ebook"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddContentWarning(ctx, alice, aliceWork.ID, ContentWarningInput{Label: "Gore", Severity: "graphic"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateWork(ctx, bob, CreateWorkInput{Title: "Emma", Authors: []string{"Jane Austen"}, Owned: true, Format: "ebook"}); err != nil {
		t.Fatal(err)
	}

	for _, q := range []string{"!!!", "?!", "--"} {
		r := &recordingResolver{found: []CandidateBook{{Title: "Brand New Book", Authors: []string{"Someone"}, OpenLibraryWorkKey: "/works/new"}}}
		c, err := s.CheckBook(ctx, alice, q, r)
		if err != nil {
			t.Fatalf("%q: %v", q, err)
		}
		if c.Verdict != "not_in_library" || c.MatchedBy != "none" || c.Work != nil || c.Matches != nil ||
			c.Candidates != nil || c.Candidate != nil || len(c.ContentWarnings) != 0 || c.HouseholdActivity != nil {
			t.Fatalf("%q: %+v", q, c)
		}
		if r.calls != 0 || r.searches != 0 {
			t.Fatalf("%q reached resolver: calls=%d searches=%d", q, r.calls, r.searches)
		}
	}
}

func TestSearchStrictFirstTypoFallbackParity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user := catalogFixture(t)
	add := func(in CreateWorkInput, vec []float32) (EmbeddingJob, []float32) {
		t.Helper()
		w, err := store.CreateWork(ctx, user, in)
		if err != nil {
			t.Fatal(err)
		}
		return EmbeddingJob{WorkID: w.ID, ContentHash: "h"}, vec
	}
	j1, v1 := add(CreateWorkInput{Title: "Dune", Owned: true, Format: "physical"}, []float32{0, 1, 0})
	j2, v2 := add(CreateWorkInput{Title: "Dume", Owned: true, Format: "audiobook"}, []float32{0, 1, 0})
	j3, v3 := add(CreateWorkInput{Title: "Arrakis Guide", Owned: true, Format: "audiobook"}, []float32{1, 0, 0})
	if err := store.SaveWorkEmbeddings(ctx, "m", []EmbeddingJob{j1, j2, j3}, [][]float32{v1, v2, v3}); err != nil {
		t.Fatal(err)
	}

	titles := func(res SearchResult) []string {
		out := make([]string, len(res.Works))
		for i, w := range res.Works {
			out[i] = w.Title
		}
		return out
	}
	modes := []struct {
		name      string
		providers SearchProviders
		mode      string
		reranked  bool
	}{
		{"plain", SearchProviders{}, SearchModeLexical, false},
		{"degraded", SearchProviders{Embedder: &fakeQueryEmbedder{err: errors.New("embedding down")}}, SearchModeDegraded, false},
		{"rerank", SearchProviders{Reranker: &fakeReranker{}}, SearchModeLexical, false},
		{"hybrid", SearchProviders{Embedder: &fakeQueryEmbedder{vec: []float32{1, 0, 0}}}, SearchModeHybrid, false},
	}

	for _, tc := range []struct {
		name        string
		f           ListFilter
		wantLex     []string
		lexTotal    int
		wantHybrid  []string
		hybridTotal int
		sortHybrid  bool
	}{
		{
			name:        "strict hit at offset 0 suppresses typo",
			f:           ListFilter{Query: "Dune", Limit: 2, Offset: 0},
			wantLex:     []string{"Dune"},
			lexTotal:    1,
			wantHybrid:  []string{"Dune", "Arrakis Guide"},
			hybridTotal: 2,
		},
		{
			name:        "offset past last strict hit returns empty page without typo",
			f:           ListFilter{Query: "Dune", Limit: 2, Offset: 1},
			wantLex:     []string{},
			lexTotal:    1,
			wantHybrid:  []string{"Arrakis Guide"},
			hybridTotal: 2,
		},
		{
			name:        "filtered strict hit offset past end stays empty in all modes",
			f:           ListFilter{Query: "Dune", Format: "physical", Limit: 2, Offset: 1},
			wantLex:     []string{},
			lexTotal:    1,
			wantHybrid:  []string{},
			hybridTotal: 1,
		},
		{
			name:        "zero eligible strict hits triggers typo fallback in all modes",
			f:           ListFilter{Query: "Dune", Format: "audiobook", Limit: 10, Offset: 0},
			wantLex:     []string{"Dume"},
			lexTotal:    1,
			wantHybrid:  []string{"Arrakis Guide", "Dume"},
			hybridTotal: 2,
			sortHybrid:  true,
		},
		{
			name:        "offset past typo fallback hits returns empty page",
			f:           ListFilter{Query: "Dune", Format: "audiobook", Limit: 2, Offset: 2},
			wantLex:     []string{},
			lexTotal:    1,
			wantHybrid:  []string{},
			hybridTotal: 2,
		},
	} {
		for _, m := range modes {
			res, err := store.SearchWorks(ctx, user, tc.f, m.providers)
			if err != nil {
				t.Fatalf("%s/%s: %v", tc.name, m.name, err)
			}
			got := titles(res)
			want, wantTotal := tc.wantLex, tc.lexTotal
			if m.mode == SearchModeHybrid {
				want, wantTotal = tc.wantHybrid, tc.hybridTotal
				if tc.sortHybrid {
					slices.Sort(got)
				}
			}
			if res.SearchMode != m.mode || res.Reranked != m.reranked || res.Total != wantTotal || !slices.Equal(got, want) {
				t.Fatalf("%s/%s: mode=%q reranked=%v total=%d titles=%v; want mode=%q reranked=%v total=%d titles=%v",
					tc.name, m.name, res.SearchMode, res.Reranked, res.Total, got, m.mode, m.reranked, wantTotal, want)
			}
		}
	}
}

func TestSearchPunctuatedTitlePrefix(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user := catalogFixture(t)
	add := func(in CreateWorkInput) *WorkDetail {
		t.Helper()
		w, err := store.CreateWork(ctx, user, in)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	exact := add(CreateWorkInput{
		Title:   "Spider-Man",
		Authors: []string{"Stan Lee"},
		Owned:   true,
	})
	prefix := add(CreateWorkInput{
		Title:       "Spider-Man: Blue",
		Authors:     []string{"Jeph Loeb"},
		Description: strings.Repeat("nostalgia photography college rooftop memory ", 20),
		Owned:       true,
	})
	bm25Hit := add(CreateWorkInput{
		Title:       "Webs of Destiny",
		Authors:     []string{"Spider-Man Archive"},
		SeriesName:  "Spider-Man Chronicles",
		Description: strings.Repeat("Spider-Man ", 6),
		Owned:       true,
	})
	midTitle := add(CreateWorkInput{
		Title:   "The Amazing Spider-Man",
		Authors: []string{"Steve Ditko"},
		Owned:   true,
	})

	// Confirm the BM25-only synopsis/author hit actually outscores the prefix title
	// under FTS5 BM25 (lower/more negative score is better), so only the title-prefix
	// tier can place "Spider-Man: Blue" ahead of "Webs of Destiny".
	scores := map[string]float64{}
	rows, err := store.db.QueryContext(ctx, `
		SELECT work_id, bm25(works_fts, 0.0, 10.0, 4.0, 2.0, 1.0, 2.0, 3.0, 1.0)
		FROM works_fts WHERE works_fts MATCH ?`, db.FTSQuery("Spider-Man"))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var score float64
		if err := rows.Scan(&id, &score); err != nil {
			t.Fatal(err)
		}
		scores[id] = score
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !(scores[bm25Hit.ID] < scores[prefix.ID]) {
		t.Fatalf("expected BM25-only hit (%s score %f) to outscore prefix hit (%s score %f)",
			bm25Hit.Title, scores[bm25Hit.ID], prefix.Title, scores[prefix.ID])
	}

	titles := func(res SearchResult) []string {
		out := make([]string, len(res.Works))
		for i, w := range res.Works {
			out[i] = w.Title
		}
		return out
	}

	for _, tc := range []struct {
		q    string
		want []string
	}{
		// Exact title stays tier 0, punctuated prefix is tier 1, BM25-only stays tier 2.
		{"Spider-Man", []string{exact.Title, prefix.Title, midTitle.Title, bm25Hit.Title}},
		{"spider man", []string{exact.Title, prefix.Title, midTitle.Title, bm25Hit.Title}},
		{"Spider-Man:", []string{exact.Title, prefix.Title, midTitle.Title, bm25Hit.Title}},
	} {
		res, err := store.SearchWorks(ctx, user, ListFilter{Query: tc.q}, SearchProviders{})
		if err != nil {
			t.Fatalf("%q: %v", tc.q, err)
		}
		got := titles(res)
		if !slices.Equal(got, tc.want) {
			t.Fatalf("%q: got %v; want %v (scores: %+v)", tc.q, got, tc.want, scores)
		}
	}
}
