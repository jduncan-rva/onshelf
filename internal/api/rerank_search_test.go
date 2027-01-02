package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/llm"
)

type rerankPage struct {
	searchPage
	Reranked *bool `json:"reranked"`
}

func (p rerankPage) titles() []string {
	out := make([]string, len(p.Works))
	for i, w := range p.Works {
		out[i] = w.Title
	}
	return out
}

func TestRerankedSearchRESTAndMCP(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	embedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Input []string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		type item struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		var out struct {
			Data []item `json:"data"`
		}
		for i, text := range in.Input {
			out.Data = append(out.Data, item{i, conceptVector(text)})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(embedSrv.Close)
	var rerankCalls atomic.Int32
	var mode atomic.Value // "ok", "fail", "malformed"
	mode.Store("ok")
	rerankSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rerankCalls.Add(1)
		var in struct{ Documents []string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		switch mode.Load() {
		case "fail":
			http.Error(w, `{"error":"sk-upstream-secret overloaded"}`, http.StatusServiceUnavailable)
			return
		case "malformed":
			_, _ = w.Write([]byte(`{"results":[{"index":7,"relevance_score":1}]}`))
			return
		}
		type result struct {
			Index int     `json:"index"`
			Score float64 `json:"relevance_score"`
		}
		var out struct {
			Results []result `json:"results"`
		}
		for i, doc := range in.Documents {
			score := 0.1
			for word, s := range map[string]float64{"starship": 0.95, "Leviathan": 0.9} {
				if strings.Contains(doc, word) {
					score = s
				}
			}
			out.Results = append(out.Results, result{i, score})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(rerankSrv.Close)

	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	embeddings, err := llm.NewFamilyEmbeddingStore(conn, fixtureFamilyID, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	reranker, err := llm.NewFamilyRerankerStore(conn, fixtureFamilyID, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewServer(newTestServer(t, Config{Auth: auth.NewStore(conn), Library: lib, Embeddings: embeddings, Reranker: reranker}))
	t.Cleanup(hs.Close)
	f := &mcpFixture{t: t, url: hs.URL, conn: conn}
	store := auth.NewStore(conn)
	admin, err := store.SetupAdmin(t.Context(), "alex@example.test", "Alex Reader", "password123")
	if err != nil {
		t.Fatalf("setup admin: %v", err)
	}
	f.adminCookie = sessionCookieFor(t, store, admin.ID)
	key := f.createKey(f.adminCookie)
	f.createWork(map[string]any{"title": "Space Wizards", "description": "Magic among the stars.", "owned": true})
	f.createWork(map[string]any{"title": "Leviathan Wakes", "description": "A space opera.", "isbn": "9780316129084", "owned": true})
	f.createWork(map[string]any{"title": "Ender's Game", "description": "Children train aboard a starship.", "status": "tbr"})

	get := func(query url.Values) rerankPage {
		t.Helper()
		req, _ := http.NewRequest("GET", hs.URL+"/api/v1/works?"+query.Encode(), nil)
		req.Header.Set("Authorization", "Bearer "+key)
		res, body := f.do(req)
		var page rerankPage
		if res.StatusCode != http.StatusOK || json.Unmarshal(body, &page) != nil || page.Reranked == nil {
			t.Fatalf("GET works %v = %d: %s", query, res.StatusCode, body)
		}
		return page
	}
	mcpSearch := func(args map[string]any) rerankPage {
		t.Helper()
		var page rerankPage
		f.ok(key, "search_library", args, &page)
		if page.Reranked == nil {
			t.Fatalf("mcp search_library %v missing reranked", args)
		}
		return page
	}
	saveReranker := func(enabled bool) {
		t.Helper()
		if _, err := reranker.Save(ctx, llm.RerankerUpdate{Enabled: enabled, BaseURL: rerankSrv.URL + "/v1", ModelID: "qwen3-reranker"}); err != nil {
			t.Fatal(err)
		}
	}
	space := url.Values{"q": {"space"}}

	// Disabled is silent; that order is the pre-rerank baseline.
	pre := get(space)
	if *pre.Reranked || pre.SearchMode != "lexical" || pre.SearchWarning != nil || pre.Total != 2 || pre.titles()[0] != "Space Wizards" {
		t.Fatalf("disabled = %+v", pre)
	}

	// Failure and malformed payloads degrade to pre-rerank order with a redacted warning.
	saveReranker(true)
	for _, m := range []string{"fail", "malformed"} {
		mode.Store(m)
		for _, p := range []rerankPage{get(space), mcpSearch(map[string]any{"q": "space"})} {
			if *p.Reranked || p.SearchMode != "degraded" || p.SearchWarning == nil || !strings.Contains(*p.SearchWarning, "eranker") ||
				strings.Contains(*p.SearchWarning, "secret") || p.Total != 2 || !slices.Equal(p.titles(), pre.titles()) {
				t.Fatalf("%s = %+v", m, p)
			}
		}
	}

	// Lexical-only relevance is reordered by score.
	mode.Store("ok")
	if p := get(space); !*p.Reranked || p.SearchMode != "lexical" || p.SearchWarning != nil || p.Total != 2 ||
		!slices.Equal(p.titles(), []string{"Leviathan Wakes", "Space Wizards"}) {
		t.Fatalf("lexical reranked = %+v", p)
	}

	// Hybrid: fused list reranked; paging, filters and MCP reuse one call.
	if _, err := embeddings.Save(ctx, llm.EmbeddingUpdate{Enabled: true, BaseURL: embedSrv.URL + "/v1", ModelID: "concepts"}); err != nil {
		t.Fatal(err)
	}
	llm.NewEmbeddingIndexer(lib, embeddings).RunOnce(ctx)
	before := rerankCalls.Load()
	want := []string{"Ender's Game", "Leviathan Wakes", "Space Wizards"}
	var paged []string
	for _, off := range []string{"0", "1", "2"} {
		p := get(url.Values{"q": {"space"}, "limit": {"1"}, "offset": {off}})
		if !*p.Reranked || p.SearchMode != "hybrid" || p.Total != 3 || len(p.Works) != 1 {
			t.Fatalf("hybrid page %s = %+v", off, p)
		}
		paged = append(paged, p.Works[0].Title)
	}
	if !slices.Equal(paged, want) {
		t.Fatalf("hybrid pages = %v, want %v", paged, want)
	}
	if p := mcpSearch(map[string]any{"q": "space"}); !*p.Reranked || p.SearchMode != "hybrid" || !slices.Equal(p.titles(), want) {
		t.Fatalf("mcp hybrid = %+v", p)
	}
	if n := rerankCalls.Load() - before; n != 1 {
		t.Fatalf("paging and MCP should reuse one rerank call, got %d", n)
	}
	if p := get(url.Values{"q": {"space"}, "ownership": {"owned"}}); !*p.Reranked || p.Total != 2 || !slices.Equal(p.titles(), want[1:]) {
		t.Fatalf("owned filter = %+v", p)
	}

	// Browsing, ISBN lookups, explicit sorts and Up Next order never rerank.
	before = rerankCalls.Load()
	for _, q := range []url.Values{{}, {"q": {"9780316129084"}}, {"q": {"space"}, "sort": {"title"}}, {"q": {"space"}, "reading_state": {"up_next"}}} {
		if p := get(q); *p.Reranked {
			t.Fatalf("%v reranked", q)
		}
	}
	if p := mcpSearch(map[string]any{"q": "space", "sort": "title"}); *p.Reranked {
		t.Fatal("mcp explicit sort reranked")
	}
	if n := rerankCalls.Load() - before; n != 0 {
		t.Fatalf("non-relevance queries made %d rerank calls", n)
	}

	// Switching endpoints (same model) never serves the old provider's cached scores.
	mode.Store("ok")
	if _, err := reranker.Save(ctx, llm.RerankerUpdate{Enabled: true, BaseURL: rerankSrv.URL + "/v1", ModelID: "qwen3-reranker"}); err != nil {
		t.Fatal(err)
	}
	get(space) // warm the cache
	saveReranker(false)
	preHybrid := get(space).titles() // pre-rerank order with embeddings still on
	if _, err := reranker.Save(ctx, llm.RerankerUpdate{Enabled: true, BaseURL: rerankSrv.URL + "/v1", ModelID: "qwen3-reranker"}); err != nil {
		t.Fatal(err)
	}
	reverseSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Documents []string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		type result struct {
			Index int     `json:"index"`
			Score float64 `json:"relevance_score"`
		}
		var out struct {
			Results []result `json:"results"`
		}
		for i := range in.Documents {
			out.Results = append(out.Results, result{i, float64(len(in.Documents) - i)})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(reverseSrv.Close)
	saveEndpoint := func(base string) {
		t.Helper()
		if _, err := reranker.Save(ctx, llm.RerankerUpdate{Enabled: true, BaseURL: base + "/v1", ModelID: "qwen3-reranker"}); err != nil {
			t.Fatal(err)
		}
	}
	saveEndpoint(reverseSrv.URL)
	for _, p := range []rerankPage{get(space), mcpSearch(map[string]any{"q": "space"})} {
		if !*p.Reranked || !slices.Equal(p.titles(), preHybrid) || slices.Equal(p.titles(), want) {
			t.Fatalf("new endpoint should reorder away from the old scores: %+v", p)
		}
	}
	saveEndpoint(rerankSrv.URL)
	get(space) // warm again
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"sk-new-endpoint-secret"}`, http.StatusServiceUnavailable)
	}))
	t.Cleanup(failSrv.Close)
	saveEndpoint(failSrv.URL)
	for _, p := range []rerankPage{get(space), mcpSearch(map[string]any{"q": "space"})} {
		if *p.Reranked || p.SearchMode != "degraded" || p.SearchWarning == nil || strings.Contains(*p.SearchWarning, "secret") || !slices.Equal(p.titles(), preHybrid) {
			t.Fatalf("failing new endpoint = %+v", p)
		}
	}

	// Read-time authority: an allowed exact query reverses the pre-rerank order
	// and warms the cache; replaying the identical request under denial or an
	// authority error keeps the baseline order with no provider call.
	saveEndpoint(rerankSrv.URL)
	var authority atomic.Value // "allow", "deny", "error"
	authority.Store("allow")
	reranker.SetProviderAuthority(func(context.Context) (bool, error) {
		switch authority.Load() {
		case "deny":
			return false, nil
		case "error":
			return false, errors.New("sk-authority-secret store unavailable")
		}
		return true, nil
	})
	mode.Store("ok")
	if p := get(space); !*p.Reranked || p.SearchMode != "hybrid" || p.SearchWarning != nil || !slices.Equal(p.titles(), want) || slices.Equal(preHybrid, want) {
		t.Fatalf("allowed authority = %+v", p)
	}
	before = rerankCalls.Load()
	authority.Store("deny")
	if p := get(space); *p.Reranked || p.SearchMode != "hybrid" || p.SearchWarning != nil || !slices.Equal(p.titles(), preHybrid) {
		t.Fatalf("denied authority = %+v", p)
	}
	authority.Store("error")
	if p := get(space); *p.Reranked || p.SearchMode != "degraded" || p.SearchWarning == nil || !strings.Contains(*p.SearchWarning, "eranker") ||
		strings.Contains(*p.SearchWarning, "secret") || !slices.Equal(p.titles(), preHybrid) {
		t.Fatalf("authority error = %+v", p)
	}
	if n := rerankCalls.Load() - before; n != 0 {
		t.Fatalf("denied or errored authority made %d rerank calls", n)
	}
}
