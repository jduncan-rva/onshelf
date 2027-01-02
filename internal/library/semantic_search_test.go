package library

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
)

type fakeQueryEmbedder struct {
	calls  int
	vec    []float32
	err    error
	onCall func()
}

func (f *fakeQueryEmbedder) EmbedQuery(context.Context, string) (string, []float32, error) {
	f.calls++
	if f.onCall != nil {
		f.onCall()
	}
	return "m", f.vec, f.err
}

func TestSearchWorksHybrid(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user := catalogFixture(t)
	other, err := auth.NewStore(store.db).CreateUser(ctx, "other@example.test", "Other", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	var jobs []EmbeddingJob
	var vecs [][]float32
	add := func(owner, title string, in CreateWorkInput, vec []float32) {
		t.Helper()
		in.Title = title
		w, err := store.CreateWork(ctx, owner, in)
		if err != nil {
			t.Fatal(err)
		}
		ids[title] = w.ID
		jobs = append(jobs, EmbeddingJob{WorkID: w.ID, ContentHash: "h"})
		vecs = append(vecs, vec)
	}
	add(user, "Leviathan Wakes", CreateWorkInput{Owned: true, ISBN: "9780316129084"}, []float32{1, 0, 0})
	add(user, "Expanse Wishlist", CreateWorkInput{Status: "tbr"}, []float32{0.9, 0.1, 0})
	add(user, "Galaxy Cookbook", CreateWorkInput{Owned: true}, []float32{0.5, 0, 0.866})
	add(user, "Kitchen Confidential", CreateWorkInput{Owned: true}, []float32{0.2, 0, 0.98}) // below the floor
	add(user, "The Dragon Republic", CreateWorkInput{Owned: true}, []float32{0, 1, 0})
	add(other.ID, "Hidden Space Saga", CreateWorkInput{Owned: true}, []float32{1, 0, 0}) // invisible to user
	if err := store.SaveWorkEmbeddings(ctx, "m", jobs, vecs); err != nil {
		t.Fatal(err)
	}
	titles := func(res SearchResult) []string {
		out := make([]string, len(res.Works))
		for i, w := range res.Works {
			out[i] = w.Title
		}
		return out
	}
	search := func(emb QueryEmbedder, f ListFilter) SearchResult {
		t.Helper()
		res, err := store.SearchWorks(ctx, user, f, SearchProviders{Embedder: emb})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	emb := &fakeQueryEmbedder{vec: []float32{1, 0, 0}}
	for _, q := range []string{"", "  ", "978-0-316-12908-4"} {
		if res := search(emb, ListFilter{Query: q}); res.SearchMode != SearchModeLexical || res.SearchWarning != "" {
			t.Fatalf("q=%q: mode=%q warning=%q", q, res.SearchMode, res.SearchWarning)
		}
	}
	if emb.calls != 0 {
		t.Fatalf("browse and ISBN queries embedded %d times", emb.calls)
	}

	// Semantic recall with no keyword overlap; floor, visibility, and filters hold.
	res := search(emb, ListFilter{Query: "interstellar voyages"})
	if want := []string{"Leviathan Wakes", "Expanse Wishlist", "Galaxy Cookbook"}; res.SearchMode != SearchModeHybrid || res.Total != 3 || !slices.Equal(titles(res), want) {
		t.Fatalf("hybrid = %q total=%d %v", res.SearchMode, res.Total, titles(res))
	}
	res = search(emb, ListFilter{Query: "interstellar voyages", Ownership: "owned", Limit: 1, Offset: 1})
	if res.Total != 2 || !slices.Equal(titles(res), []string{"Galaxy Cookbook"}) {
		t.Fatalf("owned page 2 = total %d %v", res.Total, titles(res))
	}

	// Lexical matches are always kept, exact titles first, explicit sort wins.
	res = search(emb, ListFilter{Query: "Kitchen Confidential"})
	if got := titles(res); res.Total != 4 || got[0] != "Kitchen Confidential" {
		t.Fatalf("exact title = total %d %v", res.Total, got)
	}
	res = search(emb, ListFilter{Query: "dragon", Sort: "title"})
	if want := []string{"The Dragon Republic", "Expanse Wishlist", "Galaxy Cookbook", "Leviathan Wakes"}; !slices.Equal(titles(res), want) {
		t.Fatalf("title sort = %v", titles(res))
	}

	// Disabled is plain lexical; failures and bad vectors degrade loudly.
	off := &fakeQueryEmbedder{err: ErrSemanticSearchOff}
	if res := search(off, ListFilter{Query: "interstellar voyages"}); res.SearchMode != SearchModeLexical || res.SearchWarning != "" || res.Total != 0 {
		t.Fatalf("off = %+v", res)
	}
	for name, bad := range map[string]*fakeQueryEmbedder{
		"provider error": {err: errors.New("embedding server timed out after 8s")},
		"dimensions":     {vec: []float32{1, 0}},
		"zero vector":    {vec: []float32{0, 0, 0}},
	} {
		res := search(bad, ListFilter{Query: "leviathan"})
		if res.SearchMode != SearchModeDegraded || res.SearchWarning == "" || !slices.Equal(titles(res), []string{"Leviathan Wakes"}) {
			t.Fatalf("%s: %+v", name, res)
		}
	}
	// Caller cancellation after the embedder is entered propagates without fallback.
	cctx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	canceledEmb := &fakeQueryEmbedder{
		err:    errors.New("embedding server timed out after 8s"),
		onCall: cancel,
	}
	got, err := store.SearchWorks(cctx, user, ListFilter{Query: "leviathan"}, SearchProviders{Embedder: canceledEmb})
	if canceledEmb.calls != 1 || !errors.Is(err, context.Canceled) || len(got.Works) != 0 || got.Total != 0 || got.SearchWarning != "" {
		t.Fatalf("canceled embed = calls=%d err=%v res=%+v", canceledEmb.calls, err, got)
	}
	if _, total, err := store.ListWorks(ctx, user, ListFilter{Query: "interstellar voyages"}); err != nil || total != 0 {
		t.Fatalf("ListWorks stays lexical: total=%d err=%v", total, err)
	}
}
