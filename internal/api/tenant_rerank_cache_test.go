package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/llm"
	"github.com/jduncan-rva/onshelf/internal/tenant"
)

func TestTenantRerankCache(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var in struct{ Documents []string }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
			return
		}
		results := make([]map[string]any, len(in.Documents))
		for i := range results {
			results[i] = map[string]any{"index": i, "relevance_score": float64(i)}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	}))
	t.Cleanup(provider.Close)
	f := newRouterFixture(t, nil)
	master := testMasterKey(t)
	f.router.cfg.Family = func(_ context.Context, familyID string, lease *tenant.Lease) (Config, error) {
		store, err := llm.NewFamilyRerankerStore(lease.DB, familyID, master)
		return Config{Library: library.NewStore(lease.DB, lease.CoversDir), Reranker: store}, err
	}
	a := f.signIn("/api/v1/auth/setup", "reader@example.test", "password123", "Reader")
	key := f.apiKey(a)
	for _, title := range []string{"Space Alpha", "Space Beta"} {
		f.want(http.StatusCreated, "POST", "/api/v1/works", a, map[string]any{"title": title})
	}
	f.want(http.StatusOK, "PUT", "/api/v1/household/reranker", a, map[string]any{"enabled": true, "base_url": provider.URL + "/v1", "model_id": "model"})
	var pages []string
	for _, offset := range []string{"0", "1"} {
		var page rerankPage
		body := f.want(http.StatusOK, "GET", "/api/v1/works?q=space&limit=1&offset="+offset, reqAuth{bearer: key}, nil)
		if err := json.Unmarshal(body, &page); err != nil || page.Reranked == nil || !*page.Reranked || len(page.Works) != 1 {
			t.Fatalf("page: %s (%v)", body, err)
		}
		pages = append(pages, page.Works[0].Title)
	}
	m := &mcpFixture{t: t, url: f.url}
	var page rerankPage
	m.ok(key, "search_library", map[string]any{"q": "space"}, &page)
	if page.Reranked == nil || !*page.Reranked || !slices.Equal(pages, page.titles()) || calls.Load() != 1 {
		t.Fatalf("pages %v MCP %v calls %d", pages, page.titles(), calls.Load())
	}
}
