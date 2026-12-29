package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/llm"
)

// conceptVector embeds text by concept so related works share no keywords with queries.
func conceptVector(text string) []float32 {
	v := []float32{0, 0, 0, 0.05}
	text = strings.ToLower(text)
	for dim, words := range [][]string{{"space", "starship", "interstellar"}, {"wizard", "magic"}, {"recipe", "kitchen"}} {
		for _, w := range words {
			if strings.Contains(text, w) {
				v[dim] = 1
			}
		}
	}
	return v
}

type searchPage struct {
	Works         []library.WorkSummary `json:"works"`
	Total         int                   `json:"total"`
	SearchMode    string                `json:"search_mode"`
	SearchWarning *string               `json:"search_warning"`
}

func TestHybridSearchRESTAndMCP(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	var calls atomic.Int32
	var fail atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if fail.Load() {
			http.Error(w, `{"error":"sk-upstream-secret overloaded"}`, http.StatusServiceUnavailable)
			return
		}
		var in struct{ Input []string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		type item struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		out := struct {
			Data []item `json:"data"`
		}{}
		for i, text := range in.Input {
			out.Data = append(out.Data, item{i, conceptVector(text)})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(upstream.Close)
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	embeddings, err := llm.NewEmbeddingStore(conn, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewServer(newTestServer(Config{Auth: auth.NewStore(conn), Library: lib, Embeddings: embeddings}))
	t.Cleanup(hs.Close)
	f := &mcpFixture{t: t, url: hs.URL, conn: conn}

	res, body := f.rest("POST", "/api/v1/auth/setup", nil, map[string]string{"email": "alex@example.test", "display_name": "Alex Reader", "password": "password123"})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("setup = %d: %s", res.StatusCode, body)
	}
	f.adminCookie = res.Cookies()[0]
	key := f.createKey(f.adminCookie)
	if res, body := f.rest("POST", "/api/v1/users", f.adminCookie, map[string]string{"email": "sam@example.test", "display_name": "Sam", "password": "password123"}); res.StatusCode != http.StatusCreated {
		t.Fatalf("create member = %d: %s", res.StatusCode, body)
	}
	res, _ = f.rest("POST", "/api/v1/auth/login", nil, map[string]string{"email": "sam@example.test", "password": "password123"})
	member := res.Cookies()[0]

	f.createWork(map[string]any{"title": "Leviathan Wakes", "description": "A space opera.", "isbn": "9780316129084", "owned": true})
	f.createWork(map[string]any{"title": "Ender's Game", "description": "Children train aboard a starship.", "status": "tbr"})
	f.createWork(map[string]any{"title": "A Wizard of Earthsea", "description": "A school of magic.", "owned": true})
	if res, body := f.rest("POST", "/api/v1/works", member, map[string]any{"title": "Hidden Saga", "description": "Space war.", "owned": true}); res.StatusCode != http.StatusCreated {
		t.Fatalf("member work = %d: %s", res.StatusCode, body)
	}
	if _, err := embeddings.Save(ctx, llm.EmbeddingUpdate{Enabled: true, BaseURL: upstream.URL + "/v1", ModelID: "concepts"}); err != nil {
		t.Fatal(err)
	}
	llm.NewEmbeddingIndexer(lib, embeddings).RunOnce(ctx)
	indexed := calls.Load()

	get := func(query url.Values) searchPage {
		t.Helper()
		req, _ := http.NewRequest("GET", hs.URL+"/api/v1/works?"+query.Encode(), nil)
		req.Header.Set("Authorization", "Bearer "+key)
		res, body := f.do(req)
		var page searchPage
		if res.StatusCode != http.StatusOK || json.Unmarshal(body, &page) != nil {
			t.Fatalf("GET works %v = %d: %s", query, res.StatusCode, body)
		}
		return page
	}
	newCalls := func() int32 { return calls.Load() - indexed }

	for _, q := range []string{"", "9780316129084"} {
		if p := get(url.Values{"q": {q}}); p.SearchMode != "lexical" || p.SearchWarning != nil {
			t.Fatalf("q=%q: %+v", q, p)
		}
	}
	if n := newCalls(); n != 0 {
		t.Fatalf("browse and ISBN queries made %d embedding calls", n)
	}

	const q = "interstellar voyages"
	p := get(url.Values{"q": {q}, "limit": {"1"}})
	if p.SearchMode != "hybrid" || p.Total != 2 || len(p.Works) != 1 || p.SearchWarning != nil {
		t.Fatalf("hybrid page 1 = %+v", p)
	}
	page2 := get(url.Values{"q": {q}, "limit": {"1"}, "offset": {"1"}})
	if page2.Total != 2 || len(page2.Works) != 1 || page2.Works[0].ID == p.Works[0].ID {
		t.Fatalf("hybrid page 2 = %+v", page2)
	}
	if owned := get(url.Values{"q": {q}, "ownership": {"owned"}}); owned.Total != 1 || owned.Works[0].Title != "Leviathan Wakes" {
		t.Fatalf("owned filter = %+v", owned)
	}
	var mcpPage searchPage
	f.ok(key, "search_library", map[string]any{"q": q}, &mcpPage)
	if mcpPage.SearchMode != "hybrid" || mcpPage.Total != 2 {
		t.Fatalf("mcp hybrid = %+v", mcpPage)
	}
	if n := newCalls(); n != 1 {
		t.Fatalf("paging, filters, and MCP should reuse one query embedding, got %d calls", n)
	}

	fail.Store(true)
	degraded := get(url.Values{"q": {"leviathan"}})
	f.ok(key, "search_library", map[string]any{"q": "leviathan"}, &mcpPage)
	for _, d := range []searchPage{degraded, mcpPage} {
		if d.SearchMode != "degraded" || d.SearchWarning == nil || *d.SearchWarning == "" || strings.Contains(*d.SearchWarning, "secret") ||
			d.Total != 1 || d.Works[0].Title != "Leviathan Wakes" {
			t.Fatalf("degraded = %+v", d)
		}
	}

	if _, err := embeddings.Save(ctx, llm.EmbeddingUpdate{Enabled: false, BaseURL: upstream.URL + "/v1", ModelID: "concepts"}); err != nil {
		t.Fatal(err)
	}
	before := calls.Load()
	if off := get(url.Values{"q": {q}}); off.SearchMode != "lexical" || off.SearchWarning != nil || off.Total != 0 || calls.Load() != before {
		t.Fatalf("disabled = %+v", off)
	}
}
