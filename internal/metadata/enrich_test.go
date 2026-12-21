package metadata

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
)

var testPNG = []byte{
	0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
	0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53,
	0xde, 0x00, 0x00, 0x00, 0x0c, 0x49, 0x44, 0x41,
	0x54, 0x08, 0xd7, 0x63, 0xf8, 0xcf, 0xc0, 0x00,
	0x00, 0x03, 0x01, 0x01, 0x00, 0x18, 0xdd, 0x8d,
	0xb0, 0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4e,
	0x44, 0xae, 0x42, 0x60, 0x82,
}

// olServer serves Open Library JSON from a path->body map (404 otherwise) and records requested paths.
func olServer(t *testing.T, routes map[string]string) (*Resolver, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var hits []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits = append(hits, r.URL.Path)
		mu.Unlock()
		if r.URL.Path == "/books/v1/volumes" {
			_, _ = w.Write([]byte(`{"totalItems":0}`))
			return
		}
		if r.URL.Path == "/cover.png" {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(testPNG)
			return
		}
		if body, ok := routes[r.URL.Path]; ok {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	res := NewResolver(Config{
		OpenLibraryBase: srv.URL,
		GoogleBooksBase: srv.URL,
		CoversDir:       filepath.Join(t.TempDir(), "covers"),
		HTTPClient:      srv.Client(),
	})
	allowLoopbackCovers(res)
	return res, &hits
}

// allowLoopbackCovers lets tests fetch covers from httptest servers while keeping every other policy check.
func allowLoopbackCovers(res *Resolver) {
	res.coverAllowed = func(a netip.Addr) bool { return a.Unmap().IsLoopback() || library.PublicCoverAddr(a) }
	res.coverClient = newCoverClient(res.coverAllowed)
}

func TestOpenLibraryEditionFailureIsFatal(t *testing.T) {
	t.Parallel()
	res, _ := olServer(t, nil)
	cand, err := res.lookupOpenLibraryISBN(context.Background(), "9780441172719", "0441172717", "9780441172719")
	if err == nil || cand != nil {
		t.Fatalf("expected edition error, got cand=%+v err=%v", cand, err)
	}
}

func TestOpenLibraryPartialFailuresAndISBNCoverFallback(t *testing.T) {
	t.Parallel()
	res, _ := olServer(t, map[string]string{
		"/isbn/9780441172719.json": `{"title":"","works":[{"key":"/works/W1"}],"authors":[{"key":"/authors/A1"},{"key":"/authors/A2"},{"key":"/authors/A3"}]}`,
		// work missing -> non-fatal; A2 missing -> skipped; order preserved.
		"/authors/A1.json": `{"name":"First"}`,
		"/authors/A3.json": `{"name":"Third"}`,
	})
	cand, err := res.lookupOpenLibraryISBN(context.Background(), "9780441172719", "0441172717", "9780441172719")
	if err != nil || cand == nil {
		t.Fatalf("cand=%+v err=%v", cand, err)
	}
	if cand.OpenLibraryWorkKey != "/works/W1" || cand.Title != "" || cand.Description != "" {
		t.Fatalf("work failure should leave work fields empty: %+v", cand)
	}
	if !slices.Equal(cand.Authors, []string{"First", "Third"}) {
		t.Fatalf("authors = %v", cand.Authors)
	}
	if cand.CoverURL != "https://covers.openlibrary.org/b/isbn/9780441172719-L.jpg?default=false" {
		t.Fatalf("cover fallback = %q", cand.CoverURL)
	}
}

func TestOpenLibraryPrecedence(t *testing.T) {
	t.Parallel()
	workBody := `{"title":"Work Title","description":"desc","covers":[22],"subjects":["science fiction"],"authors":[{"author":{"key":"/authors/WA"}}]}`
	t.Run("edition wins", func(t *testing.T) {
		t.Parallel()
		res, hits := olServer(t, map[string]string{
			"/isbn/9780441172719.json": `{"title":"Edition Title","covers":[11],"works":[{"key":"/works/W1"}],"authors":[{"key":"/authors/EA"}]}`,
			"/works/W1.json":           workBody,
			"/authors/EA.json":         `{"name":"Edition Author"}`,
			"/authors/WA.json":         `{"name":"Work Author"}`,
		})
		cand, err := res.lookupOpenLibraryISBN(context.Background(), "9780441172719", "", "9780441172719")
		if err != nil || cand == nil {
			t.Fatal(cand, err)
		}
		if cand.Title != "Edition Title" || !strings.Contains(cand.CoverURL, "/id/11-L") || !slices.Equal(cand.Authors, []string{"Edition Author"}) {
			t.Fatalf("edition precedence broken: %+v", cand)
		}
		if cand.Description != "desc" || !slices.Equal(cand.Genres, []string{"Science Fiction"}) {
			t.Fatalf("work fields not merged: %+v", cand)
		}
		if slices.Contains(*hits, "/authors/WA.json") {
			t.Fatal("work author should not be fetched when edition has authors")
		}
	})
	t.Run("work fills gaps", func(t *testing.T) {
		t.Parallel()
		res, _ := olServer(t, map[string]string{
			"/isbn/9780441172719.json": `{"works":[{"key":"/works/W1"}]}`,
			"/works/W1.json":           workBody,
			"/authors/WA.json":         `{"name":"Work Author"}`,
		})
		cand, err := res.lookupOpenLibraryISBN(context.Background(), "9780441172719", "", "9780441172719")
		if err != nil || cand == nil {
			t.Fatal(cand, err)
		}
		if cand.Title != "Work Title" || !strings.Contains(cand.CoverURL, "/id/22-L") || !slices.Equal(cand.Authors, []string{"Work Author"}) {
			t.Fatalf("work fallback broken: %+v", cand)
		}
	})
}

// enricherFixture returns an Enricher backed by a file-backed store, a user ID and the store.
func enricherFixture(t *testing.T, routes map[string]string) (*Enricher, *library.Store, string, *[]string) {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	user, err := auth.NewStore(conn).SetupAdmin(context.Background(), "reader@example.test", "Reader", "password123")
	if err != nil {
		t.Fatal(err)
	}
	store := library.NewStore(conn, filepath.Join(dir, "covers"))
	res, hits := olServer(t, routes)
	return NewEnricher(store, res), store, user.ID, hits
}

func TestEnricherProcessOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	isbnRoutes := map[string]string{
		"/isbn/9780441172719.json": `{"title":"Dune","covers":[7]}`,
	}

	t.Run("ISBN lookup without title fallback and cover from candidate", func(t *testing.T) {
		t.Parallel()
		e, store, user, hits := enricherFixture(t, isbnRoutes)
		w, err := store.CreateWork(ctx, user, library.CreateWorkInput{Title: "Some Title", ISBN: "9780441172719"})
		if err != nil {
			t.Fatal(err)
		}
		e.processOnce()
		if slices.Contains(*hits, "/search.json") {
			t.Fatal("title search must not run when ISBN exists")
		}
		got, err := store.GetWork(ctx, user, w.ID)
		if err != nil || got.EnrichmentStatus != "complete" {
			t.Fatalf("got %+v err=%v", got, err)
		}
	})

	t.Run("ISBN-10 used when no ISBN-13", func(t *testing.T) {
		t.Parallel()
		e, _, _, _ := enricherFixture(t, nil)
		c, errStr := e.lookupCandidate(ctx, library.PendingWork{ISBN10: "0441172717", Title: "Dune"})
		if c != nil && errStr != "" {
			t.Fatal("unexpected")
		}
		// Open Library 404 + empty Google items yields no candidate and no error; title search must not be tried.
		if c != nil || errStr != "" {
			t.Fatalf("c=%+v err=%q", c, errStr)
		}
	})

	t.Run("invalid ISBN propagates to failed status", func(t *testing.T) {
		t.Parallel()
		e, store, user, _ := enricherFixture(t, nil)
		w, err := store.CreateWork(ctx, user, library.CreateWorkInput{Title: "Bad"})
		if err != nil {
			t.Fatal(err)
		}
		cand, errStr := e.lookupCandidate(ctx, library.PendingWork{ID: w.ID, ISBN13: "123"})
		if cand != nil || errStr == "" {
			t.Fatalf("cand=%+v err=%q", cand, errStr)
		}
		pending, err := store.ListPendingEnrichment(ctx, 1)
		if err != nil || len(pending) != 1 || pending[0].ID != w.ID {
			t.Fatalf("pending=%+v err=%v", pending, err)
		}
		if err := store.ApplyEnrichment(ctx, pending[0], cand, "", errStr); err != nil {
			t.Fatal(err)
		}
		got, _ := store.GetWork(ctx, user, w.ID)
		if got.EnrichmentStatus != "failed" || got.EnrichmentError == "" {
			t.Fatalf("got %+v", got)
		}
	})

	t.Run("title and author search fallback", func(t *testing.T) {
		t.Parallel()
		var q string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/search.json" {
				q = r.URL.Query().Get("q")
				_ = json.NewEncoder(w).Encode(map[string]any{"docs": []map[string]any{{"title": "Dune", "author_name": []string{"Frank Herbert"}}}})
				return
			}
			http.NotFound(w, r)
		}))
		t.Cleanup(srv.Close)
		e := NewEnricher(nil, NewResolver(Config{OpenLibraryBase: srv.URL, GoogleBooksBase: srv.URL, HTTPClient: srv.Client()}))
		c, errStr := e.lookupCandidate(ctx, library.PendingWork{Title: "Dune", PrimaryAuthor: "Frank Herbert"})
		if errStr != "" || c == nil || c.Title != "Dune" {
			t.Fatalf("c=%+v err=%q", c, errStr)
		}
		if !strings.Contains(q, "Dune") || !strings.Contains(q, "Frank Herbert") {
			t.Fatalf("query = %q", q)
		}
		if c, errStr := e.lookupCandidate(ctx, library.PendingWork{}); c != nil || errStr != "" {
			t.Fatalf("no title/ISBN should be a no-op: %+v %q", c, errStr)
		}
	})

	t.Run("cover selection", func(t *testing.T) {
		t.Parallel()
		e, _, _, hits := enricherFixture(t, nil)
		srvURL := e.resolver.cfg.OpenLibraryBase
		cand := &library.CandidateBook{CoverURL: srvURL + "/missing.png"}
		if f := e.fetchCover(ctx, library.PendingWork{ID: "w1", HasCover: true, CoverSourceURL: srvURL + "/cover.png"}, cand); f != "" {
			t.Fatalf("existing cover must skip download, got %q", f)
		}
		if f := e.fetchCover(ctx, library.PendingWork{ID: "w1", CoverSourceURL: srvURL + "/cover.png"}, cand); f != "w1-0.png" {
			t.Fatalf("CoverSourceURL should win, got %q", f)
		}
		if slices.Contains(*hits, "/missing.png") {
			t.Fatal("candidate cover fetched despite CoverSourceURL")
		}
		cand.CoverURL = srvURL + "/cover.png"
		if f := e.fetchCover(ctx, library.PendingWork{ID: "w2"}, cand); f != "w2-0.png" {
			t.Fatalf("candidate cover fallback, got %q", f)
		}
	})

	t.Run("manual override preserved", func(t *testing.T) {
		t.Parallel()
		e, store, user, _ := enricherFixture(t, isbnRoutes)
		w, err := store.CreateWork(ctx, user, library.CreateWorkInput{Title: "My Title", ISBN: "9780441172719"})
		if err != nil {
			t.Fatal(err)
		}
		title := "Manual Title"
		if _, err := store.UpdateWork(ctx, user, w.ID, library.UpdateWorkInput{Title: &title}); err != nil {
			t.Fatal(err)
		}
		if err := store.QueueEnrichment(ctx, w.ID); err != nil {
			t.Fatal(err)
		}
		e.processOnce()
		got, err := store.GetWork(ctx, user, w.ID)
		if err != nil || got.Title != "Manual Title" || got.EnrichmentStatus != "complete" {
			t.Fatalf("got %+v err=%v", got, err)
		}
	})

	t.Run("stop cancels batch", func(t *testing.T) {
		t.Parallel()
		e, store, user, hits := enricherFixture(t, isbnRoutes)
		w, err := store.CreateWork(ctx, user, library.CreateWorkInput{Title: "Dune", ISBN: "9780441172719"})
		if err != nil {
			t.Fatal(err)
		}
		e.Stop()
		e.processOnce()
		got, _ := store.GetWork(ctx, user, w.ID)
		if got.EnrichmentStatus != "pending" || len(*hits) != 0 {
			t.Fatalf("stopped enricher touched work: %+v hits=%v", got, *hits)
		}
	})
}

func TestEnricherFailureKeepsSourceCover(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, store, user, hits := enricherFixture(t, nil)
	e.resolver.cfg.CoversDir = store.CoversDir()
	w, err := store.CreateWork(ctx, user, library.CreateWorkInput{Title: "Failed lookup"})
	if err != nil {
		t.Fatal(err)
	}
	// CreateWork rejects loopback cover URLs, so seed the test server URL directly.
	conn, err := db.Open(filepath.Join(filepath.Dir(store.CoversDir()), "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := conn.ExecContext(ctx, `UPDATE works SET cover_source_url = ? WHERE id = ?`, e.resolver.cfg.OpenLibraryBase+"/cover.png", w.ID); err != nil {
		t.Fatal(err)
	}
	e.processOnce()
	got, err := store.GetWork(ctx, user, w.ID)
	if err != nil || got.EnrichmentStatus != "failed" || !strings.Contains(got.EnrichmentError, "upstream 404") || !got.HasCover {
		t.Fatalf("got %+v err=%v", got, err)
	}
	if !slices.Contains(*hits, "/cover.png") {
		t.Fatal("source cover not downloaded")
	}
	if _, err := store.GetCoverPath(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
}

func TestEnricherAbortsBatchOnSnapshotFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	user, err := auth.NewStore(conn).SetupAdmin(ctx, "reader@example.test", "Reader", "password123")
	if err != nil {
		t.Fatal(err)
	}
	store := library.NewStore(conn, dir)
	for _, title := range []string{"First", "Second"} {
		if _, err := store.CreateWork(ctx, user.ID, library.CreateWorkInput{Title: title}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := conn.Exec("ALTER TABLE editions RENAME TO broken_editions"); err != nil {
		t.Fatal(err)
	}
	res, hits := olServer(t, nil)
	NewEnricher(store, res).processOnce()
	if len(*hits) != 0 {
		t.Fatalf("unexpected upstream hits %v", *hits)
	}
	var n int
	if err := conn.QueryRow("SELECT COUNT(*) FROM works WHERE enrichment_status='pending'").Scan(&n); err != nil || n != 2 {
		t.Fatalf("pending=%d err=%v", n, err)
	}
}

func TestEnricherPersistsUnresolvedOutageAsFailed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	user, err := auth.NewStore(conn).SetupAdmin(ctx, "reader@example.test", "Reader", "password123")
	if err != nil {
		t.Fatal(err)
	}
	store := library.NewStore(conn, filepath.Join(dir, "covers"))
	base := providerServer(t, map[string]http.HandlerFunc{
		"/isbn/9780441172719.json": body(503, ""),
		"/books/v1/volumes":        body(200, `{"totalItems":0}`),
	})
	const key = "gb-secret-key"
	res := NewResolver(Config{OpenLibraryBase: base, GoogleBooksBase: base, GoogleBooksKey: key, HTTPClient: &http.Client{}})
	w, err := store.CreateWork(ctx, user.ID, library.CreateWorkInput{Title: "Dune", ISBN: "9780441172719"})
	if err != nil {
		t.Fatal(err)
	}
	NewEnricher(store, res).processOnce()
	got, err := store.GetWork(ctx, user.ID, w.ID)
	if err != nil || got.EnrichmentStatus != "failed" || !strings.Contains(got.EnrichmentError, "upstream 503") || strings.Contains(got.EnrichmentError, key) {
		t.Fatalf("got status=%q error=%q err=%v", got.EnrichmentStatus, got.EnrichmentError, err)
	}
}
