package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/llm"
	"github.com/jduncan-rva/onshelf/internal/metadata"
)

func TestPooledWorkerWakes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	key := testMasterKey(t)
	llmStore, err := llm.NewStore(conn, key)
	if err != nil {
		t.Fatal(err)
	}
	embStore, err := llm.NewEmbeddingStore(conn, key)
	if err != nil {
		t.Fatal(err)
	}
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	srv := newTestServer(Config{
		Auth:       auth.NewStore(conn),
		Library:    lib,
		Resolver:   metadata.NewResolver(metadata.Config{}),
		LLM:        llmStore,
		Embeddings: embStore,
	})

	var wakes atomic.Int32
	do := func(method, path, contentType, body string, cookie *http.Cookie, bound bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		if bound {
			req = req.WithContext(WithWorkerWake(req.Context(), func() {
				wakes.Add(1)
			}))
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}
	setup := do("POST", "/api/v1/auth/setup", "application/json", `{"email":"a@example.test","display_name":"A","password":"password123"}`, nil, true)
	if setup.Code != http.StatusCreated {
		t.Fatalf("setup = %d: %s", setup.Code, setup.Body.String())
	}
	cookie := setup.Result().Cookies()[0]

	if rec := do("POST", "/api/v1/works", "application/json", `{}`, cookie, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid create = %d: %s", rec.Code, rec.Body.String())
	}
	if w := wakes.Load(); w != 0 {
		t.Fatalf("rejected request woke %d times", w)
	}

	rec := do("POST", "/api/v1/works", "application/json", `{"title":"Wake Me","isbn":"9780306406157","authors":["Ada Lovelace"],"series_name":"Analytical"}`, cookie, true)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body.String())
	}
	var created library.WorkDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if w := wakes.Swap(0); w != 1 {
		t.Fatalf("create wakes = %d, want 1", w)
	}

	// Unbound requests remain a no-op.
	if rec := do("POST", "/api/v1/works", "application/json", `{"title":"Unbound","isbn":"9780140449136"}`, cookie, false); rec.Code != http.StatusCreated {
		t.Fatalf("unbound create = %d: %s", rec.Code, rec.Body.String())
	}
	if w := wakes.Load(); w != 0 {
		t.Fatalf("unbound request woke %d times, want 0", w)
	}

	// Every other triggering handler wakes via the single context hook.
	cases := []struct {
		name        string
		method      string
		path        string
		contentType string
		body        string
		wantCode    int
	}{
		{"update work", "PATCH", "/api/v1/works/" + created.ID, "application/json", `{"isbn":"9780143127550"}`, http.StatusOK},
		{"enrich work", "POST", "/api/v1/works/" + created.ID + "/enrich", "", "", http.StatusAccepted},
		{"enrich author", "POST", "/api/v1/authors/" + created.Authors[0].ID + "/enrich", "", "", http.StatusAccepted},
		{"enrich series", "POST", "/api/v1/series/" + created.Series[0].ID + "/enrich", "", "", http.StatusAccepted},
		{"discover refresh", "POST", "/api/v1/discover/refresh", "", "", http.StatusAccepted},
		{"storygraph import", "POST", "/api/v1/import/storygraph", "text/csv", "Title,Authors,Read Status,ISBN/UID\nSG Wake,Writer,read,9780385472579\n", http.StatusOK},
		{"isbn import", "POST", "/api/v1/import/isbns?format=paperback", "text/plain", "9780525559474\n", http.StatusOK},
		{"llm settings", "PUT", "/api/v1/household/llm", "application/json", `{"enabled":true,"base_url":"https://llm.example.test/v1","model_id":"m"}`, http.StatusOK},
		{"embedding settings", "PUT", "/api/v1/household/embeddings", "application/json", `{"enabled":true,"base_url":"https://emb.example.test/v1","model_id":"e"}`, http.StatusOK},
		{"embedding backfill", "POST", "/api/v1/household/embeddings/backfill", "", "", http.StatusAccepted},
		{"index work tags", "POST", "/api/v1/works/" + created.ID + "/tags/index", "", "", http.StatusAccepted},
		{"backfill work tags", "POST", "/api/v1/works/tags/backfill", "", "", http.StatusAccepted},
	}
	for _, tc := range cases {
		rec := do(tc.method, tc.path, tc.contentType, tc.body, cookie, true)
		if rec.Code != tc.wantCode {
			t.Fatalf("%s = %d (want %d): %s", tc.name, rec.Code, tc.wantCode, rec.Body.String())
		}
		if w := wakes.Swap(0); w != 1 {
			t.Fatalf("%s wakes = %d, want 1", tc.name, w)
		}
	}
}
