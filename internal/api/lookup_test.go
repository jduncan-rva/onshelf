package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/metadata"
)

// lookupFixture returns an authenticated GET helper for a server whose resolver talks to upstream.
func lookupFixture(t *testing.T, cfg metadata.Config) func(path string) map[string]any {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	authStore := auth.NewStore(conn)
	user, err := authStore.SetupAdmin(ctx, "reader@example.test", "Reader", "password123")
	if err != nil {
		t.Fatal(err)
	}
	_, key, err := authStore.CreateAPIKey(ctx, user.ID, "test")
	if err != nil {
		t.Fatal(err)
	}
	cfg.HTTPClient = &http.Client{}
	srv := NewServer(Config{Auth: authStore, Library: library.NewStore(conn, filepath.Join(dir, "covers")), Resolver: metadata.NewResolver(cfg)})
	return func(path string) map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d body %s", path, rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
}

func TestLookupAndCheckSurfaceUpstreamOutages(t *testing.T) {
	t.Parallel()
	const gbKey, hcToken = "gb-secret-key", "hc-secret-token"
	var olStatus int
	var hcBody string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/isbn/9780441172719.json":
			w.WriteHeader(olStatus)
			if olStatus == http.StatusOK {
				_, _ = w.Write([]byte(`{"title":"Dune"}`))
			}
		case "/books/v1/volumes":
			_, _ = w.Write([]byte(`{"totalItems":0}`))
		case "/graphql":
			_, _ = w.Write([]byte(hcBody))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(upstream.Close)
	get := lookupFixture(t, metadata.Config{
		OpenLibraryBase: upstream.URL, GoogleBooksBase: upstream.URL, GoogleBooksKey: gbKey,
		HardcoverURL: upstream.URL + "/graphql", HardcoverToken: hcToken,
	})
	noSecrets := func(out map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(out)
		if strings.Contains(string(raw), gbKey) || strings.Contains(string(raw), hcToken) {
			t.Fatalf("response leaks credentials: %s", raw)
		}
	}

	// Genuine no-match: Open Library 404, empty Google items, empty Hardcover editions.
	olStatus, hcBody = http.StatusNotFound, `{"data":{"editions":[]}}`
	if out := get("/api/v1/lookup?q=9780441172719"); out["error"] != nil || len(out["candidates"].([]any)) != 0 {
		t.Fatalf("no-match lookup = %v", out)
	}
	if out := get("/api/v1/check?q=9780441172719"); out["lookup_error"] != nil || out["verdict"] == nil {
		t.Fatalf("no-match check = %v", out)
	}

	// Successful Open Library hit survives a Hardcover GraphQL error.
	olStatus, hcBody = http.StatusOK, `{"errors":[{"message":"bad token `+hcToken+`"}]}`
	if out := get("/api/v1/lookup?q=9780441172719"); out["error"] != nil || len(out["candidates"].([]any)) != 1 {
		t.Fatalf("fallback lookup = %v", out)
	}

	// Unresolved outage: Open Library 503 and Hardcover GraphQL error with no candidate.
	olStatus = http.StatusServiceUnavailable
	out := get("/api/v1/lookup?q=9780441172719")
	if msg, _ := out["error"].(string); !strings.Contains(msg, "upstream 503") || !strings.Contains(msg, "hardcover graphql errors") {
		t.Fatalf("outage lookup = %v", out)
	}
	noSecrets(out)
	out = get("/api/v1/check?q=9780441172719")
	if msg, _ := out["lookup_error"].(string); !strings.Contains(msg, "upstream 503") {
		t.Fatalf("outage check = %v", out)
	}
	noSecrets(out)
}
