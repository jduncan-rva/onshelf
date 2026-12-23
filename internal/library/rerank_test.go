package library

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
)

// fakeReranker scores each passage by the first matching keyword weight.
type fakeReranker struct {
	weights map[string]float64
	err     error
	calls   int
	seen    []RerankCandidate
}

func (f *fakeReranker) Rerank(ctx context.Context, _ string, cands []RerankCandidate) ([]float64, error) {
	f.calls++
	f.seen = append(f.seen, cands...)
	if f.err != nil {
		return nil, f.err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	scores := make([]float64, len(cands))
	for i, c := range cands {
		for word, w := range f.weights {
			if strings.Contains(c.Text, word) {
				scores[i] = w
			}
		}
	}
	return scores, nil
}

func TestSearchWorksRerank(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user := catalogFixture(t)
	other, err := auth.NewStore(store.db).CreateUser(ctx, "other@example.test", "Other", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	var jobs []EmbeddingJob
	var vecs [][]float32
	add := func(owner string, in CreateWorkInput, vec []float32) string {
		t.Helper()
		w, err := store.CreateWork(ctx, owner, in)
		if err != nil {
			t.Fatal(err)
		}
		jobs = append(jobs, EmbeddingJob{WorkID: w.ID, ContentHash: "h"})
		vecs = append(vecs, vec)
		return w.ID
	}
	add(user, CreateWorkInput{Title: "Dragon", Description: "Plain.", Owned: true}, []float32{0, 1, 0})
	add(user, CreateWorkInput{Title: "Dragon Kitchen", Description: "Recipes.", Owned: true, ISBN: "9780316129084"}, []float32{0, 1, 0})
	add(user, CreateWorkInput{Title: "Dragon Republic", Description: "An epic fantasy war.", Owned: true}, []float32{0, 1, 0})
	notes := add(user, CreateWorkInput{Title: "Dragon Notes", Description: "A diary.", Status: "tbr", Tags: []string{"privatetag"}}, []float32{0, 1, 0})
	add(user, CreateWorkInput{Title: "Wyrm Saga", Description: "Scaled beasts.", Owned: true}, []float32{1, 0, 0})
	add(other.ID, CreateWorkInput{Title: "Dragon Hidden", Description: "Fantasy.", Owned: true}, []float32{1, 0, 0})
	if err := store.SaveWorkEmbeddings(ctx, "m", jobs, vecs); err != nil {
		t.Fatal(err)
	}
	reflection := "secretreflection"
	if _, err := store.UpsertUserState(ctx, user, notes, UserStateInput{Reflection: &reflection}); err != nil {
		t.Fatal(err)
	}
	search := func(p SearchProviders, f ListFilter) SearchResult {
		t.Helper()
		res, err := store.SearchWorks(ctx, user, f, p)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	titles := func(res SearchResult) []string {
		out := make([]string, len(res.Works))
		for i, w := range res.Works {
			out[i] = w.Title
		}
		return out
	}
	dragon := ListFilter{Query: "dragon"}
	pre := search(SearchProviders{}, dragon)
	if pre.Reranked || pre.Total != 4 || pre.Works[0].Title != "Dragon" {
		t.Fatalf("pre-rerank = %+v", titles(pre))
	}

	// Lexical-only: scores reorder the pool, the exact title stays pinned, and
	// opposite scores give the opposite order.
	up := &fakeReranker{weights: map[string]float64{"fantasy": 0.9, "beasts": 0.7, "diary": 0.5, "Recipes": 0.1}}
	res := search(SearchProviders{Reranker: up}, dragon)
	if want := []string{"Dragon", "Dragon Republic", "Dragon Notes", "Dragon Kitchen"}; !res.Reranked || res.SearchMode != SearchModeLexical ||
		res.Total != 4 || res.SearchWarning != "" || !slices.Equal(titles(res), want) {
		t.Fatalf("reranked = %+v %v", res, titles(res))
	}
	down := &fakeReranker{weights: map[string]float64{"fantasy": 0.1, "diary": 0.5, "Recipes": 0.9}}
	if want := []string{"Dragon", "Dragon Kitchen", "Dragon Notes", "Dragon Republic"}; !slices.Equal(titles(search(SearchProviders{Reranker: down}, dragon)), want) {
		t.Fatal("opposite scores did not reverse the order")
	}
	for _, c := range append(up.seen, down.seen...) {
		if strings.Contains(c.Text, "Dragon Hidden") || strings.Contains(c.Text, "secretreflection") || strings.Contains(c.Text, "privatetag") || c.Text == "" {
			t.Fatalf("passage leaks or is empty: %q", c.Text)
		}
		if strings.HasPrefix(c.Text, "Title: Dragon\n") {
			t.Fatal("exact-title pin was sent for rescoring")
		}
	}
	tie := &fakeReranker{}
	if got := search(SearchProviders{Reranker: tie}, dragon); !got.Reranked || !slices.Equal(titles(got), titles(pre)) {
		t.Fatalf("ties = %v, want pre-rerank %v", titles(got), titles(pre))
	}
	owned := search(SearchProviders{Reranker: up}, ListFilter{Query: "dragon", Ownership: "owned", Limit: 1, Offset: 1})
	if owned.Total != 3 || !slices.Equal(titles(owned), []string{"Dragon Republic"}) {
		t.Fatalf("owned page 2 = %d %v", owned.Total, titles(owned))
	}

	// Hybrid: the fused list (including a semantic-only hit) is reranked.
	emb := &fakeQueryEmbedder{vec: []float32{1, 0, 0}}
	hybrid := search(SearchProviders{Embedder: emb, Reranker: up}, dragon)
	if want := []string{"Dragon", "Dragon Republic", "Wyrm Saga", "Dragon Notes", "Dragon Kitchen"}; hybrid.SearchMode != SearchModeHybrid ||
		!hybrid.Reranked || hybrid.Total != 5 || !slices.Equal(titles(hybrid), want) {
		t.Fatalf("hybrid = %+v %v", hybrid, titles(hybrid))
	}

	// No reranker calls for browsing, ISBN lookups, explicit or queue order.
	idle := &fakeReranker{}
	if err := store.AddToUpNext(ctx, user, notes, nil); err != nil {
		t.Fatal(err)
	}
	for _, f := range []ListFilter{{}, {Query: "978-0-316-12908-4"}, {Query: "dragon", Sort: "title"}, {Query: "dragon", ReadingState: "up_next"}} {
		if res := search(SearchProviders{Reranker: idle}, f); res.Reranked {
			t.Fatalf("%+v reranked", f)
		}
	}
	if idle.calls != 0 {
		t.Fatalf("idle queries made %d rerank calls", idle.calls)
	}

	// Off is silent; failures degrade to pre-rerank order with a combined warning.
	if res := search(SearchProviders{Reranker: &fakeReranker{err: ErrRerankOff}}, dragon); res.Reranked || res.SearchMode != SearchModeLexical ||
		res.SearchWarning != "" || !slices.Equal(titles(res), titles(pre)) {
		t.Fatalf("off = %+v", res)
	}
	failing := &fakeReranker{err: errors.New("reranker server timed out after 5s")}
	res = search(SearchProviders{Reranker: failing}, dragon)
	if res.Reranked || res.SearchMode != SearchModeDegraded || !strings.Contains(res.SearchWarning, "timed out") || !slices.Equal(titles(res), titles(pre)) {
		t.Fatalf("failure = %+v", res)
	}
	res = search(SearchProviders{Embedder: &fakeQueryEmbedder{err: errors.New("embedding down")}, Reranker: failing}, dragon)
	if res.SearchMode != SearchModeDegraded || !strings.Contains(res.SearchWarning, "Semantic search") || !strings.Contains(res.SearchWarning, "Reranking") {
		t.Fatalf("combined warning = %q", res.SearchWarning)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := store.SearchWorks(cctx, user, dragon, SearchProviders{Reranker: &fakeReranker{}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled = %v", err)
	}
	if _, total, err := store.ListWorks(ctx, user, dragon); err != nil || total != 4 {
		t.Fatalf("ListWorks = %d %v", total, err)
	}
}

func TestSearchWorksRerankPoolBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user := catalogFixture(t)
	for i := range rerankPoolSize + 2 {
		if _, err := store.CreateWork(ctx, user, CreateWorkInput{Title: fmt.Sprintf("Saga %02d", i), Owned: true}); err != nil {
			t.Fatal(err)
		}
	}
	f := ListFilter{Query: "saga", Limit: 100}
	pre, err := store.SearchWorks(ctx, user, f, SearchProviders{})
	if err != nil {
		t.Fatal(err)
	}
	last := pre.Works[rerankPoolSize-1].Title // lowest in the pool: score it highest
	rr := &fakeReranker{weights: map[string]float64{last: 1}}
	res, err := store.SearchWorks(ctx, user, f, SearchProviders{Reranker: rr})
	if err != nil {
		t.Fatal(err)
	}
	if len(rr.seen) != rerankPoolSize || res.Total != rerankPoolSize+2 || res.Works[0].Title != last {
		t.Fatalf("pool = %d, total = %d, first = %q", len(rr.seen), res.Total, res.Works[0].Title)
	}
	for i := rerankPoolSize; i < len(pre.Works); i++ {
		if res.Works[i].ID != pre.Works[i].ID {
			t.Fatalf("work %d beyond the pool moved", i)
		}
	}
}
