package api

import (
	"context"
	"encoding/json"
	"fmt"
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
	"github.com/jduncan-rva/onshelf/internal/tenant"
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
	embeddings, err := llm.NewFamilyEmbeddingStore(conn, fixtureFamilyID, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewServer(newTestServer(t, Config{Auth: auth.NewStore(conn), Library: lib, Embeddings: embeddings}))
	t.Cleanup(hs.Close)
	f := &mcpFixture{t: t, url: hs.URL, conn: conn}

	store := auth.NewStore(conn)
	admin, err := store.SetupAdmin(ctx, "alex@example.test", "Alex Reader", "password123")
	if err != nil {
		t.Fatalf("setup admin: %v", err)
	}
	sam, err := store.CreateUser(ctx, "sam@example.test", "Sam", "password123", "member")
	if err != nil {
		t.Fatalf("create member: %v", err)
	}
	f.adminCookie = sessionCookieFor(t, store, admin.ID)
	key := f.createKey(f.adminCookie)
	member := sessionCookieFor(t, store, sam.ID)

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

func TestTenantRouterQueryEmbedCache(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var in struct{ Input []string }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
			return
		}
		// Distinct vector per family key proves cross-family cache isolation on values too.
		vec := []float32{1, 0, 0, 0}
		if r.Header.Get("Authorization") == "Bearer key-b" {
			vec = []float32{0, 1, 0, 0}
		}
		type item struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		out := struct {
			Data []item `json:"data"`
		}{}
		for i, text := range in.Input {
			if strings.Contains(strings.ToLower(text), "shared") {
				out.Data = append(out.Data, item{i, vec})
			} else {
				out.Data = append(out.Data, item{i, conceptVector(text)})
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(provider.Close)

	f := newRouterFixture(t, nil)
	master := testMasterKey(t)
	var denyFamilyA atomic.Bool
	var familyAID string
	f.router.cfg.Family = func(_ context.Context, familyID string, lease *tenant.Lease) (Config, error) {
		embStore, err := llm.NewFamilyEmbeddingStore(lease.DB, familyID, master)
		if err != nil {
			return Config{}, err
		}
		if familyID == familyAID {
			embStore.SetProviderAuthority(func(context.Context) (bool, error) {
				return !denyFamilyA.Load(), nil
			})
		}
		return Config{Library: library.NewStore(lease.DB, lease.CoversDir), Embeddings: embStore}, nil
	}

	famA := f.signIn("/api/v1/auth/setup", "a@example.test", "password123", "Alice")
	keyA := f.apiKey(famA)
	families, err := f.control.ListFamilies(t.Context())
	if err != nil || len(families) != 1 {
		t.Fatalf("list families = %v, %v", families, err)
	}
	familyAID = families[0].ID

	famBID := f.addFamily("Family B", "b@example.test", "password123")
	famB := f.signIn("/api/v1/auth/login", "b@example.test", "password123", "")
	keyB := f.apiKey(famB)

	f.want(http.StatusCreated, "POST", "/api/v1/works", famA, map[string]any{"title": "Alpha Space", "description": "A space opera.", "owned": true})
	f.want(http.StatusCreated, "POST", "/api/v1/works", famA, map[string]any{"title": "Beta Space", "description": "A starship saga.", "status": "tbr"})
	f.want(http.StatusOK, "PUT", "/api/v1/household/embeddings", famA, map[string]any{
		"enabled": true, "base_url": provider.URL + "/v1", "model_id": "m1", "api_key": "key-a",
	})

	f.want(http.StatusCreated, "POST", "/api/v1/works", famB, map[string]any{"title": "Gamma Magic", "description": "A school of magic.", "owned": true})

	indexFamily := func(id, apiKey string) {
		t.Helper()
		lease, err := f.pool.Acquire(id)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = lease.Release() }()
		embStore, err := llm.NewFamilyEmbeddingStore(lease.DB, id, master)
		if err != nil {
			t.Fatal(err)
		}
		if apiKey != "" {
			if _, err := embStore.Save(t.Context(), llm.EmbeddingUpdate{
				Enabled: true, BaseURL: provider.URL + "/v1", ModelID: "m1", APIKey: &apiKey,
			}); err != nil {
				t.Fatal(err)
			}
		}
		llm.NewEmbeddingIndexer(library.NewStore(lease.DB, lease.CoversDir), embStore).RunOnce(t.Context())
	}
	indexFamily(familyAID, "")
	indexFamily(famBID, "key-b")
	indexed := calls.Load()
	newCalls := func() int32 { return calls.Load() - indexed }

	search := func(bearer string, q url.Values) searchPage {
		t.Helper()
		var page searchPage
		body := f.want(http.StatusOK, "GET", "/api/v1/works?"+q.Encode(), reqAuth{bearer: bearer}, nil)
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatalf("decode works: %v (%s)", err, body)
		}
		return page
	}

	const q = "shared query"
	// Paging, filter changes, and MCP search_library across separate TenantRouter requests share one embed call.
	p1 := search(keyA, url.Values{"q": {q}, "limit": {"1"}})
	p2 := search(keyA, url.Values{"q": {q}, "limit": {"1"}, "offset": {"1"}})
	owned := search(keyA, url.Values{"q": {q}, "ownership": {"owned"}})
	var mcpPage searchPage
	(&mcpFixture{t: t, url: f.url}).ok(keyA, "search_library", map[string]any{"q": "  Shared   Query "}, &mcpPage)
	if p1.SearchMode != "hybrid" || p1.Total != 2 || p2.Total != 2 || owned.Total != 1 || mcpPage.SearchMode != "hybrid" || mcpPage.Total != 2 {
		t.Fatalf("family A hybrid results: p1=%+v p2=%+v owned=%+v mcp=%+v", p1, p2, owned, mcpPage)
	}
	if n := newCalls(); n != 1 {
		t.Fatalf("family A repeated requests made %d embed calls, want 1", n)
	}

	// Second family with the exact same space and query embeds separately and receives its own vector.
	bPage := search(keyB, url.Values{"q": {q}})
	if bPage.SearchMode != "hybrid" || bPage.Total != 1 || bPage.Works[0].Title != "Gamma Magic" {
		t.Fatalf("family B hybrid result = %+v", bPage)
	}
	if n := newCalls(); n != 2 {
		t.Fatalf("two families made %d embed calls, want 2", n)
	}

	// Family A still hits its own cached entry.
	if p := search(keyA, url.Values{"q": {q}}); p.Total != 2 || newCalls() != 2 {
		t.Fatalf("family A should stay cached: page=%+v calls=%d", p, newCalls())
	}

	// Model change invalidates the embedding space and re-embeds.
	f.want(http.StatusOK, "PUT", "/api/v1/household/embeddings", famA, map[string]any{
		"enabled": true, "base_url": provider.URL + "/v1", "model_id": "m2",
	})
	if p := search(keyA, url.Values{"q": {q}}); p.SearchMode != "hybrid" || newCalls() != 3 {
		t.Fatalf("model change should re-embed: mode=%s calls=%d", p.SearchMode, newCalls())
	}

	// Authority denial prevents serving a cached vector.
	denyFamilyA.Store(true)
	if p := search(keyA, url.Values{"q": {q}}); p.SearchMode != "lexical" || newCalls() != 3 {
		t.Fatalf("unauthorized family should skip cache: mode=%s calls=%d", p.SearchMode, newCalls())
	}
	denyFamilyA.Store(false)

	// Cache stays bounded at 256 entries: inserting 257 distinct queries evicts the oldest.
	beforeBound := calls.Load()
	for i := range 257 {
		search(keyA, url.Values{"q": {fmt.Sprintf("lru-%d", i)}})
	}
	if got := calls.Load() - beforeBound; got != 257 {
		t.Fatalf("distinct queries made %d calls, want 257", got)
	}
	search(keyA, url.Values{"q": {"lru-256"}})
	if got := calls.Load() - beforeBound; got != 257 {
		t.Fatalf("newest entry should hit cache: calls=%d", got)
	}
	search(keyA, url.Values{"q": {"lru-0"}})
	if got := calls.Load() - beforeBound; got != 258 {
		t.Fatalf("oldest entry should be evicted and re-embed: calls=%d", got)
	}
}
