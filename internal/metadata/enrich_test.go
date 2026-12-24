package metadata

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	transport := res.coverClient.Transport
	res.coverClient.Transport = coverTestTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "covers.openlibrary.org" {
			local, err := http.NewRequestWithContext(req.Context(), req.Method, srv.URL+"/cover.png", nil)
			if err != nil {
				return nil, err
			}
			req = local
		}
		return transport.RoundTrip(req)
	})
	return res, &hits
}

type coverTestTransport func(*http.Request) (*http.Response, error)

func (f coverTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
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
		"/isbn/9780441172719.json": `{"title":"","works":[{"key":"/works/OL1W"}],"authors":[{"key":"/authors/OL1A"},{"key":"/authors/OL2A"},{"key":"/authors/OL3A"}]}`,
		// work missing -> non-fatal; A2 missing -> skipped; order preserved.
		"/authors/OL1A.json": `{"name":"First"}`,
		"/authors/OL3A.json": `{"name":"Third"}`,
	})
	cand, err := res.lookupOpenLibraryISBN(context.Background(), "9780441172719", "0441172717", "9780441172719")
	if err != nil || cand == nil {
		t.Fatalf("cand=%+v err=%v", cand, err)
	}
	if cand.OpenLibraryWorkKey != "/works/OL1W" || cand.Title != "" || cand.Description != "" {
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
	workBody := `{"title":"Work Title","description":"desc","covers":[22],"subjects":["science fiction"],"authors":[{"author":{"key":"/authors/OL6A"}}]}`
	t.Run("edition wins", func(t *testing.T) {
		t.Parallel()
		res, hits := olServer(t, map[string]string{
			"/isbn/9780441172719.json": `{"title":"Edition Title","covers":[11],"works":[{"key":"/works/OL1W"}],"authors":[{"key":"/authors/OL5A"}]}`,
			"/works/OL1W.json":         workBody,
			"/authors/OL5A.json":       `{"name":"Edition Author"}`,
			"/authors/OL6A.json":       `{"name":"Work Author"}`,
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
		if slices.Contains(*hits, "/authors/OL6A.json") {
			t.Fatal("work author should not be fetched when edition has authors")
		}
	})
	t.Run("work fills gaps", func(t *testing.T) {
		t.Parallel()
		res, _ := olServer(t, map[string]string{
			"/isbn/9780441172719.json": `{"works":[{"key":"/works/OL1W"}]}`,
			"/works/OL1W.json":         workBody,
			"/authors/OL6A.json":       `{"name":"Work Author"}`,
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
	coversDir := filepath.Join(dir, "covers")
	store := library.NewStore(conn, coversDir)
	res, hits := olServer(t, routes)
	res.cfg.CoversDir = coversDir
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
		if err != nil || got.EnrichmentStatus != "complete" || !got.HasCover {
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
		if committed, err := store.ApplyEnrichment(ctx, pending[0], cand, "", errStr); !committed || err != nil {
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
		if err := store.QueueEnrichment(ctx, user, w.ID); err != nil {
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
	w, err := store.CreateWork(ctx, user, library.CreateWorkInput{Title: "Failed lookup"})
	if err != nil {
		t.Fatal(err)
	}
	// CreateWork rejects loopback cover URLs, so seed the test server URL directly.
	conn, err := db.Open(filepath.Join(filepath.Dir(e.resolver.cfg.CoversDir), "onshelf.db"))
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
	if _, err := store.GetCoverPath(ctx, user, w.ID); err != nil {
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
	var olHits atomic.Int32
	base := providerServer(t, map[string]http.HandlerFunc{
		"/isbn/9780441172719.json": func(w http.ResponseWriter, r *http.Request) { olHits.Add(1); body(503, "")(w, r) },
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
	// The failed work waits on backoff, so the next pass stays polite.
	NewEnricher(store, res).processOnce()
	if n := olHits.Load(); n != 1 {
		t.Fatalf("open library hits = %d, want 1 during backoff", n)
	}
}

func TestEnricherTimeoutAndStop(t *testing.T) {
	t.Parallel()
	for _, shutdown := range []bool{false, true} {
		t.Run(fmt.Sprintf("shutdown=%t", shutdown), func(t *testing.T) {
			ctx := context.Background()
			e, store, user, _ := enricherFixture(t, nil)
			first, err := store.CreateWork(ctx, user, library.CreateWorkInput{Title: "Slow"})
			if err != nil {
				t.Fatal(err)
			}
			second, err := store.CreateWork(ctx, user, library.CreateWorkInput{Title: "Fast"})
			if err != nil {
				t.Fatal(err)
			}
			conn, err := db.Open(filepath.Join(filepath.Dir(e.resolver.cfg.CoversDir), "onshelf.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			if _, err := conn.Exec("UPDATE works SET updated_at = CASE WHEN id = ? THEN 1 ELSE 2 END", first.ID); err != nil {
				t.Fatal(err)
			}
			started := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("q") == "Slow" {
					close(started)
					<-r.Context().Done()
					return
				}
				_, _ = w.Write([]byte(`{"docs":[]}`))
			}))
			t.Cleanup(srv.Close)
			e.resolver.cfg.OpenLibraryBase = srv.URL
			if shutdown {
				e.workTimeout = 15 * time.Second
				e.Start()
				t.Cleanup(e.Stop)
				select {
				case <-started:
				case <-time.After(5 * time.Second):
					t.Fatal("slow lookup never started")
				}
				stopped := make(chan struct{})
				go func() { e.Stop(); close(stopped) }()
				select {
				case <-stopped:
				case <-time.After(3 * time.Second):
					t.Fatal("Stop did not cancel active lookup")
				}
			} else {
				e.workTimeout = time.Second
				e.processOnce()
			}
			for _, tc := range []struct{ id, status string }{{first.ID, "failed"}, {second.ID, "complete"}} {
				want := tc.status
				if shutdown {
					want = "pending"
				}
				got, err := store.GetWork(ctx, user, tc.id)
				if err != nil || got.EnrichmentStatus != want {
					t.Fatalf("work %s: want %s, got %+v err=%v", tc.id, want, got, err)
				}
				if (want == "failed" && !strings.Contains(got.EnrichmentError, "timeout")) || (want != "failed" && got.EnrichmentError != "") {
					t.Fatalf("status %s error %q", want, got.EnrichmentError)
				}
			}
		})
	}
}

func TestEnricherReclaimsUncommittedCovers(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"stale", "deleted", "rollback", "shutdown", "committed"} {
		t.Run(outcome, func(t *testing.T) {
			ctx := context.Background()
			e, store, user, _ := enricherFixture(t, nil)
			w, err := store.CreateWork(ctx, user, library.CreateWorkInput{Title: "Cover"})
			if err != nil {
				t.Fatal(err)
			}
			pending, err := store.ListPendingEnrichment(ctx, 1)
			if err != nil || len(pending) != 1 {
				t.Fatalf("pending=%v err=%v", pending, err)
			}
			p := pending[0]
			p.CoverSourceURL = e.resolver.cfg.OpenLibraryBase + "/cover.png"
			file := e.fetchCover(ctx, p, nil)
			path := filepath.Join(e.resolver.cfg.CoversDir, file)
			if file == "" {
				t.Fatal("cover download failed")
			}
			if _, err := os.Stat(path); err != nil {
				t.Fatal(err)
			}
			switch outcome {
			case "stale":
				err = store.QueueEnrichment(ctx, user, w.ID)
			case "deleted":
				err = store.DeleteWork(ctx, user, w.ID)
			case "rollback":
				conn, openErr := db.Open(filepath.Join(filepath.Dir(e.resolver.cfg.CoversDir), "onshelf.db"))
				if openErr != nil {
					t.Fatal(openErr)
				}
				t.Cleanup(func() { _ = conn.Close() })
				_, err = conn.Exec(`CREATE TRIGGER reject_cover BEFORE UPDATE OF cover_path ON works
					BEGIN SELECT RAISE(ABORT, 'cover write rejected'); END`)
			case "shutdown":
				e.Stop()
			}
			if err != nil {
				t.Fatal(err)
			}
			e.persistResult(p, nil, file, "")
			if outcome == "committed" {
				got, err := store.GetCoverPath(ctx, user, w.ID)
				if err != nil || got != path {
					t.Fatalf("committed cover = %q, err=%v", got, err)
				}
				if err := store.DeleteWork(ctx, user, w.ID); err != nil {
					t.Fatal(err)
				}
			} else if outcome != "deleted" {
				got, err := store.GetWork(ctx, user, w.ID)
				if err != nil || got.EnrichmentStatus != "pending" || got.HasCover {
					t.Fatalf("uncommitted work %+v err=%v", got, err)
				}
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unreclaimed cover %s: %v", path, err)
			}
		})
	}
}

func TestEnricherReclaimsUncommittedAuthorPhoto(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, store, user, _ := enricherFixture(t, map[string]string{
		"/search/authors.json": `{"docs":[{"key":"/authors/OL1A","name":"Frank Herbert"}]}`,
		"/authors/OL1A.json":   `{"name":"Frank Herbert","bio":"Author of Dune.","photos":[5]}`,
	})
	cfg := &e.resolver.cfg
	cfg.WikipediaBase, cfg.WikidataBase = cfg.OpenLibraryBase, cfg.OpenLibraryBase
	if _, err := store.CreateWork(ctx, user, library.CreateWorkInput{Title: "Dune", Authors: []string{"Frank Herbert"}}); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Open(filepath.Join(filepath.Dir(cfg.CoversDir), "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	pending, err := store.ListPendingAuthorEnrichment(ctx, 1)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending=%+v err=%v", pending, err)
	}

	photoPath := filepath.Join(cfg.CoversDir, "author-"+pending[0].ID+".png")
	var photoWritten bool
	next := e.resolver.coverClient.Transport
	e.resolver.coverClient.Transport = coverTestTransport(func(req *http.Request) (*http.Response, error) {
		resp, err := next.RoundTrip(req)
		if err != nil {
			return nil, err
		}
		// DownloadCover defers resp.Body.Close() until after os.WriteFile finishes,
		// so stopping the enricher here deterministically cancels ApplyAuthorEnrichment.
		resp.Body = &closeHookBody{
			ReadCloser: resp.Body,
			onClose: func() {
				if _, err := os.Stat(photoPath); err == nil {
					photoWritten = true
				}
				e.Stop()
			},
		}
		return resp, nil
	})

	e.enrichAuthor(pending[0])

	if !photoWritten {
		t.Fatalf("expected author photo %s to be written before shutdown cancel", photoPath)
	}
	if _, status, photo := authorState(t, conn, "Frank Herbert"); status != "pending" || photo != "" {
		t.Fatalf("uncommitted author status=%q photo=%q, want pending and empty photo", status, photo)
	}
	if _, err := os.Stat(photoPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unreclaimed author photo %s: %v", photoPath, err)
	}
	entries, err := os.ReadDir(cfg.CoversDir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("covers dir entries=%v err=%v, want empty", entries, err)
	}
}

func TestEnricherNotifiesTagIndexerAfterCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, store, user, _ := enricherFixture(t, map[string]string{
		"/isbn/9780441172719.json": `{"title":"Dune"}`,
	})
	notified := 0
	e.OnCatalogEnriched = func() { notified++ }
	ok, err := store.CreateWork(ctx, user, library.CreateWorkInput{Title: "Dune", ISBN: "9780441172719"})
	if err != nil {
		t.Fatal(err)
	}
	e.processOnce()
	if got, err := store.GetWork(ctx, user, ok.ID); err != nil || got.EnrichmentStatus != "complete" || notified != 1 {
		t.Fatalf("after success: status=%q notified=%d err=%v", got.EnrichmentStatus, notified, err)
	}

	// A failed lookup commits a failure but brings no new metadata to index.
	if err := store.QueueEnrichment(ctx, user, ok.ID); err != nil {
		t.Fatal(err)
	}
	pending, err := store.ListPendingEnrichment(ctx, 1)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending=%+v err=%v", pending, err)
	}
	e.persistResult(pending[0], nil, "", "upstream 503")
	if got, err := store.GetWork(ctx, user, ok.ID); err != nil || got.EnrichmentStatus != "failed" || notified != 1 {
		t.Fatalf("after failure: status=%q notified=%d err=%v", got.EnrichmentStatus, notified, err)
	}
}

// budgetFixture serves Open Library search (titles starting "Slow" hang until the client gives
// up), one author with a photo, and a cover endpoint that drops the connection. Author photos
// from covers.openlibrary.org are routed to a 500 response.
func budgetFixture(t *testing.T) (e *Enricher, store *library.Store, conn *sql.DB, user, srvURL string, slow func() []time.Duration) {
	t.Helper()
	e, store, user, _ = enricherFixture(t, nil)
	var mu sync.Mutex
	var durations []time.Duration
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/search.json" && strings.HasPrefix(r.URL.Query().Get("q"), "Slow"):
			start := time.Now()
			<-r.Context().Done()
			mu.Lock()
			durations = append(durations, time.Since(start))
			mu.Unlock()
		case r.URL.Path == "/search.json":
			_, _ = w.Write([]byte(`{"docs":[]}`))
		case r.URL.Path == "/search/authors.json":
			_, _ = w.Write([]byte(`{"docs":[{"key":"/authors/OL1A","name":"Frank Herbert"}]}`))
		case r.URL.Path == "/authors/OL1A.json":
			_, _ = w.Write([]byte(`{"name":"Frank Herbert","bio":"Author of Dune.","photos":[5]}`))
		case r.URL.Path == "/hangup":
			c, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = c.Close()
			}
		case r.URL.Path == "/broken-photo":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	cfg := &e.resolver.cfg
	cfg.OpenLibraryBase, cfg.GoogleBooksBase, cfg.WikipediaBase, cfg.WikidataBase = srv.URL, srv.URL, srv.URL, srv.URL
	allowLoopbackCovers(e.resolver)
	transport := e.resolver.coverClient.Transport
	e.resolver.coverClient.Transport = coverTestTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "covers.openlibrary.org" {
			local, err := http.NewRequestWithContext(req.Context(), req.Method, srv.URL+"/broken-photo", nil)
			if err != nil {
				return nil, err
			}
			req = local
		}
		return transport.RoundTrip(req)
	})
	conn, err := db.Open(filepath.Join(filepath.Dir(cfg.CoversDir), "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return e, store, conn, user, srv.URL, func() []time.Duration {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(durations)
	}
}

func authorState(t *testing.T, conn *sql.DB, name string) (id, status, photo string) {
	t.Helper()
	if err := conn.QueryRow(`SELECT id, enrichment_status, photo_path FROM authors WHERE name = ?`, name).Scan(&id, &status, &photo); err != nil {
		t.Fatal(err)
	}
	return id, status, photo
}

func TestEnricherIndependentItemBudgets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, store, conn, user, _, slow := budgetFixture(t)
	var slowIDs []string
	for i := range 3 {
		w, err := store.CreateWork(ctx, user, library.CreateWorkInput{Title: fmt.Sprintf("Slow %d", i)})
		if err != nil {
			t.Fatal(err)
		}
		slowIDs = append(slowIDs, w.ID)
	}
	fast, err := store.CreateWork(ctx, user, library.CreateWorkInput{Title: "Fast", Authors: []string{"Frank Herbert"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec("UPDATE works SET updated_at = CASE WHEN id = ? THEN 2 ELSE 1 END", fast.ID); err != nil {
		t.Fatal(err)
	}
	e.workTimeout = 300 * time.Millisecond
	e.processOnce()

	// Every slow work spends its own full budget, then records a genuine timeout.
	if d := slow(); len(d) != len(slowIDs) || slices.Min(d) < e.workTimeout/2 {
		t.Fatalf("slow lookups = %v, want %d full budgets", d, len(slowIDs))
	}
	for _, id := range slowIDs {
		got, err := store.GetWork(ctx, user, id)
		if err != nil || got.EnrichmentStatus != "failed" || got.EnrichmentError != "enrichment network timeout" {
			t.Fatalf("slow work %+v err=%v", got, err)
		}
	}
	if got, err := store.GetWork(ctx, user, fast.ID); err != nil || got.EnrichmentStatus != "complete" || got.EnrichmentError != "" {
		t.Fatalf("fast work %+v err=%v", got, err)
	}
	// The author phase still runs behind the slow works.
	if _, status, _ := authorState(t, conn, "Frank Herbert"); status != "complete" {
		t.Fatalf("author status = %q", status)
	}
}

// A successful lookup followed by a hanging best-effort asset download must still persist as complete.
func TestEnricherAssetTimeoutIsNotLookupFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e, store, conn, user, srvURL, _ := budgetFixture(t)
	next := e.resolver.coverClient.Transport
	e.resolver.coverClient.Transport = coverTestTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "covers.openlibrary.org" || req.URL.Path == "/hang" {
			<-req.Context().Done()
			return nil, req.Context().Err()
		}
		return next.RoundTrip(req)
	})
	w, err := store.CreateWork(ctx, user, library.CreateWorkInput{Title: "Dune", Authors: []string{"Frank Herbert"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`UPDATE works SET cover_source_url = ? WHERE id = ?`, srvURL+"/hang", w.ID); err != nil {
		t.Fatal(err)
	}
	var notified atomic.Int32
	e.OnCatalogEnriched = func() { notified.Add(1) }
	e.workTimeout = 300 * time.Millisecond
	e.processOnce()

	got, err := store.GetWork(ctx, user, w.ID)
	if err != nil || got.EnrichmentStatus != "complete" || got.EnrichmentError != "" || got.HasCover {
		t.Fatalf("work %+v err=%v", got, err)
	}
	if notified.Load() != 1 {
		t.Fatalf("OnCatalogEnriched calls = %d, want 1", notified.Load())
	}
	var attempts int
	if err := conn.QueryRow(`SELECT enrichment_attempts FROM works WHERE id = ?`, w.ID).Scan(&attempts); err != nil || attempts != 0 {
		t.Fatalf("work attempts = %d err=%v", attempts, err)
	}
	if _, status, photo := authorState(t, conn, "Frank Herbert"); status != "complete" || photo != "" {
		t.Fatalf("author status=%q photo=%q", status, photo)
	}
}

// Serial: captures the process-global logger.
func TestEnricherLogsFailedAssetDownloads(t *testing.T) {
	var buf strings.Builder
	var mu sync.Mutex
	log.SetOutput(writerFunc(func(p []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return buf.Write(p) }))
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	ctx := context.Background()
	e, store, conn, user, srvURL, _ := budgetFixture(t)
	w, err := store.CreateWork(ctx, user, library.CreateWorkInput{Title: "Dune", Authors: []string{"Frank Herbert"}})
	if err != nil {
		t.Fatal(err)
	}
	const secret = "s3cret-token"
	if _, err := conn.Exec(`UPDATE works SET cover_source_url = ? WHERE id = ?`, srvURL+"/hangup?token="+secret+"#frag", w.ID); err != nil {
		t.Fatal(err)
	}
	e.processOnce()

	// Best-effort: both entities still complete without an asset.
	if got, err := store.GetWork(ctx, user, w.ID); err != nil || got.EnrichmentStatus != "complete" || got.HasCover {
		t.Fatalf("work %+v err=%v", got, err)
	}
	authorID, status, photo := authorState(t, conn, "Frank Herbert")
	if status != "complete" || photo != "" {
		t.Fatalf("author status=%q photo=%q", status, photo)
	}
	mu.Lock()
	out := buf.String()
	mu.Unlock()
	for _, want := range []string{
		"enricher: cover download failed for " + w.ID + ": Get " + srvURL + "/hangup: ",
		"enricher: author photo download failed for " + authorID + ": cover status 500",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("log missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, secret) || strings.Contains(out, "frag") {
		t.Fatalf("log leaks URL query/fragment:\n%s", out)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

type closeHookBody struct {
	io.ReadCloser
	onClose func()
}

func (b *closeHookBody) Close() error {
	err := b.ReadCloser.Close()
	if b.onClose != nil {
		b.onClose()
	}
	return err
}

func TestEnricherSafeAssetError(t *testing.T) {
	t.Parallel()
	nested := fmt.Errorf("invalid cover URL: %w", &url.Error{Op: "parse", URL: "https://u:p@x.test/a?sig=1", Err: &url.Error{Op: "Get", URL: "%zz?k=v", Err: errors.New("boom")}})
	if got, want := safeAssetError(nested), "invalid cover URL: parse https://x.test/a: Get [unparseable URL]: boom"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
