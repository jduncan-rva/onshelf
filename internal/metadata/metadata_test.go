package metadata

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestOpenLibraryLookupAndCoverCache(t *testing.T) {
	t.Parallel()
	// Minimal valid 1x1 PNG bytes.
	pngBytes := []byte{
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

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("User-Agent"); got != "OnShelf/0.1 (https://onshelf.cc)" {
			t.Errorf("%s User-Agent = %q", r.URL.Path, got)
		}
		switch r.URL.Path {
		case "/isbn/9780441172719.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"title":"Dune","number_of_pages":658,"publishers":["Ace"],"publish_date":"1965","works":[{"key":"/works/OL893415W"}],"authors":[{"key":"/authors/OL79034A"}]}`))
		case "/works/OL893415W.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"title":"Dune","description":{"value":"Arrakis, desert planet."}}`))
		case "/authors/OL79034A.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"Frank Herbert"}`))
		case "/cover.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		case "/bad.html":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html>not an image</html>`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	coversDir := filepath.Join(t.TempDir(), "covers")
	res := NewResolver(Config{
		OpenLibraryBase: srv.URL,
		GoogleBooksBase: srv.URL,
		CoversDir:       coversDir,
		HTTPClient:      srv.Client(),
	})
	allowLoopbackCovers(res)

	cand, err := res.LookupISBN(context.Background(), "978-0-441-17271-9")
	if err != nil {
		t.Fatalf("lookup isbn: %v", err)
	}
	if cand == nil || cand.Title != "Dune" || cand.OpenLibraryWorkKey != "/works/OL893415W" || len(cand.Authors) != 1 || cand.Authors[0] != "Frank Herbert" {
		t.Fatalf("unexpected candidate: %+v", cand)
	}
	if cand.Description != "Arrakis, desert planet." || cand.PageCount == nil || *cand.PageCount != 658 {
		t.Fatalf("missing work/edition fields: %+v", cand)
	}

	name, err := res.DownloadCover(context.Background(), "work123", srv.URL+"/cover.png")
	if err != nil || name != "work123.png" {
		t.Fatalf("expected work123.png, got %q (err=%v)", name, err)
	}
	if _, err := res.DownloadCover(context.Background(), "workbad", srv.URL+"/bad.html"); err == nil {
		t.Fatal("expected non-image cover to be rejected")
	}
}

func TestGenreExtractionSourcesAndHardcoverPrecedence(t *testing.T) {
	t.Parallel()
	var hcGenres string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/isbn/9780441172719.json":
			_, _ = w.Write([]byte(`{"title":"Dune","works":[{"key":"/works/OL893415W"}]}`))
		case "/works/OL893415W.json":
			_, _ = w.Write([]byte(`{"title":"Dune","subjects":["Accessible book","Protected DAISY","In library","Lending library","Large type books","OverDrive","Open Library Staff Picks","Fiction: science fiction","Award=Hugo","Desert -- Ecology","813.54","PS3558.E63","a very long subject with five words","science fiction","sci-fi","Space Opera"]}`))
		case "/books/v1/volumes":
			if strings.Contains(r.URL.RawQuery, "9780553293357") {
				_, _ = w.Write([]byte(`{"items":[{"volumeInfo":{"title":"Foundation","categories":["Fiction / Science Fiction / General","Fiction / Space Opera"]}}]}`))
				return
			}
			http.NotFound(w, r)
		case "/graphql":
			_, _ = w.Write([]byte(`{"data":{"editions":[{"book":{"id":42,"title":"Dune","cached_tags":` + hcGenres + `}}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	res := NewResolver(Config{
		OpenLibraryBase: srv.URL,
		GoogleBooksBase: srv.URL,
		HardcoverURL:    srv.URL + "/graphql",
		HardcoverToken:  "hc-test",
		HTTPClient:      srv.Client(),
	})

	// Hardcover Genre tags empty -> keep cleaned OL subjects.
	hcGenres = `{"Mood":[{"tag":"Tense"}]}`
	cand, err := res.LookupISBN(context.Background(), "9780441172719")
	if err != nil || cand == nil {
		t.Fatalf("OL lookup: cand=%+v err=%v", cand, err)
	}
	wantOL := []string{"Science Fiction", "Sci-Fi", "Space Opera"}
	if !slices.Equal(cand.Genres, wantOL) {
		t.Fatalf("OL genres = %#v, want %#v", cand.Genres, wantOL)
	}

	// Hardcover Genre tags present -> prefer Hardcover top 5 in order.
	hcGenres = `{"Genre":[{"tag":"Science Fiction"},{"tag":"Fantasy"},{"tag":"Classic"},{"tag":"Space Opera"},{"tag":"Adventure"},{"tag":"Sixth Ignored"}]}`
	cand, err = res.LookupISBN(context.Background(), "9780441172719")
	if err != nil || cand == nil {
		t.Fatalf("HC lookup: cand=%+v err=%v", cand, err)
	}
	wantHC := []string{"Science Fiction", "Fantasy", "Classic", "Space Opera", "Adventure"}
	if !slices.Equal(cand.Genres, wantHC) {
		t.Fatalf("HC genres = %#v, want %#v", cand.Genres, wantHC)
	}

	// Google Books fallback splits on " / " and drops "General".
	hcGenres = `null`
	cand, err = res.LookupISBN(context.Background(), "9780553293357")
	if err != nil || cand == nil {
		t.Fatalf("Google lookup: cand=%+v err=%v", cand, err)
	}
	wantGoogle := []string{"Fiction", "Science Fiction", "Space Opera"}
	if !slices.Equal(cand.Genres, wantGoogle) {
		t.Fatalf("Google genres = %#v, want %#v", cand.Genres, wantGoogle)
	}
}

// providerServer serves Open Library, Google Books and Hardcover responses from per-path handlers.
func providerServer(t *testing.T, routes map[string]http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h, ok := routes[r.URL.Path]; ok {
			h(w, r)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func body(code int, s string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = w.Write([]byte(s))
	}
}

func TestLookupISBNOutagesFallbacksAndRedaction(t *testing.T) {
	t.Parallel()
	const isbnPath = "/isbn/9780441172719.json"
	const gbKey, hcToken = "gb-secret/key+1", "hc-secret-token"
	olHit := body(200, `{"title":"Dune"}`)
	gbHit := body(200, `{"items":[{"volumeInfo":{"title":"Dune GB"}}]}`)
	gbEmpty := body(200, `{"totalItems":0}`)
	hcEmpty := body(200, `{"data":{"editions":[]}}`)
	cases := []struct {
		name      string
		routes    map[string]http.HandlerFunc
		hardcover bool
		wantTitle string
		wantErr   string
	}{
		{"open library hit", map[string]http.HandlerFunc{isbnPath: olHit}, false, "Dune", ""},
		{"open library 404 is a no-match", map[string]http.HandlerFunc{"/books/v1/volumes": gbEmpty}, false, "", ""},
		{"empty hardcover editions is a no-match", map[string]http.HandlerFunc{"/books/v1/volumes": gbEmpty, "/graphql": hcEmpty}, true, "", ""},
		{"google fallback after open library outage", map[string]http.HandlerFunc{isbnPath: body(502, ""), "/books/v1/volumes": gbHit}, false, "Dune GB", ""},
		{"hardcover outage with candidate", map[string]http.HandlerFunc{isbnPath: olHit, "/graphql": body(500, "")}, true, "Dune", ""},
		{"open library outage unresolved", map[string]http.HandlerFunc{isbnPath: body(503, ""), "/books/v1/volumes": gbEmpty}, false, "", "upstream 503"},
		{"open library decode failure", map[string]http.HandlerFunc{isbnPath: body(200, "{"), "/books/v1/volumes": gbEmpty}, false, "", "decode"},
		{"google outage unresolved", map[string]http.HandlerFunc{"/books/v1/volumes": body(500, "")}, false, "", "google books: upstream 500"},
		{"google decode failure", map[string]http.HandlerFunc{"/books/v1/volumes": body(200, "nope")}, false, "", "google books: decode"},
		{"hardcover graphql errors", map[string]http.HandlerFunc{"/books/v1/volumes": gbEmpty, "/graphql": body(200, `{"errors":[{"message":"invalid token `+hcToken+`"}]}`)}, true, "", "hardcover graphql errors: invalid token [REDACTED]"},
		{"hardcover missing editions", map[string]http.HandlerFunc{"/books/v1/volumes": gbEmpty, "/graphql": body(200, `{"data":null}`)}, true, "", "missing editions"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := providerServer(t, tc.routes)
			cfg := Config{OpenLibraryBase: base, GoogleBooksBase: base, GoogleBooksKey: gbKey, HTTPClient: &http.Client{}}
			if tc.hardcover {
				cfg.HardcoverURL, cfg.HardcoverToken = base+"/graphql", hcToken
			}
			cand, err := NewResolver(cfg).LookupISBN(context.Background(), "9780441172719")
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if got := ""; cand != nil {
					got = cand.Title
					if got != tc.wantTitle {
						t.Fatalf("title = %q, want %q", got, tc.wantTitle)
					}
				} else if tc.wantTitle != "" {
					t.Fatalf("no candidate, want %q", tc.wantTitle)
				}
				return
			}
			if err == nil || cand != nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("cand=%+v err=%v, want error containing %q", cand, err, tc.wantErr)
			}
			assertNoSecrets(t, err.Error(), gbKey, hcToken)
		})
	}
}

func TestLookupISBNTransportFailureRedactsKey(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.NotFoundHandler())
	base := srv.URL
	srv.Close()
	const key = "gb-secret-key"
	res := NewResolver(Config{OpenLibraryBase: base, GoogleBooksBase: base, GoogleBooksKey: key, HTTPClient: &http.Client{}})
	cand, err := res.LookupISBN(context.Background(), "9780441172719")
	if err == nil || cand != nil || !strings.Contains(err.Error(), "open library") || !strings.Contains(err.Error(), "google books") {
		t.Fatalf("cand=%+v err=%v", cand, err)
	}
	assertNoSecrets(t, err.Error(), key)
}

func assertNoSecrets(t *testing.T, msg string, secrets ...string) {
	t.Helper()
	for _, s := range secrets {
		if strings.Contains(msg, s) || strings.Contains(msg, url.QueryEscape(s)) {
			t.Fatalf("error leaks secret %q: %s", s, msg)
		}
	}
}

func TestDownloadCoverDestinationPolicy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cover.png":
			_, _ = w.Write(testPNG)
		case "/moved":
			http.Redirect(w, r, "/cover.png", http.StatusFound)
		case "/to-metadata":
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data", http.StatusFound)
		case "/to-localhost":
			http.Redirect(w, r, "http://localhost:1/cover.png", http.StatusFound)
		case "/to-file":
			http.Redirect(w, r, "file:///etc/passwd", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	port := srv.Listener.Addr().(*net.TCPAddr).Port

	// Default policy: the loopback test server itself is unreachable, literally or via DNS.
	coversDir := filepath.Join(t.TempDir(), "covers")
	strict := NewResolver(Config{CoversDir: coversDir})
	for _, u := range []string{
		"file:///etc/passwd",
		"ftp://example.com/cover.png",
		"gopher://example.com/",
		"http://user:pw@example.com/cover.png",
		srv.URL + "/cover.png",
		fmt.Sprintf("http://localhost:%d/cover.png", port),
		fmt.Sprintf("http://[::1]:%d/cover.png", port),
		fmt.Sprintf("http://[::ffff:127.0.0.1]:%d/cover.png", port),
		"http://10.1.2.3/cover.png",
		"http://192.168.1.1/cover.png",
		"http://169.254.169.254/latest/meta-data",
		"http://100.64.0.1/cover.png",
		"http://0.0.0.0/cover.png",
		"http://224.0.0.1/cover.png",
		"http://[fe80::1]/cover.png",
		"http://[fd00::1]/cover.png",
	} {
		if name, err := strict.DownloadCover(ctx, "w", u); err == nil || name != "" {
			t.Errorf("%s: expected rejection, got %q", u, name)
		}
	}
	// A hostname resolving to loopback is refused at dial time, not just by static URL checks.
	resp, err := strict.coverClient.Get(fmt.Sprintf("http://localhost:%d/cover.png", port))
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected DNS-resolved loopback to be refused")
	}
	if !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("unexpected dial error: %v", err)
	}

	// Loopback allowed for the test server: legitimate fetches and redirects work, prohibited redirects do not.
	allowLoopbackCovers(strict)
	if name, err := strict.DownloadCover(ctx, "ok", srv.URL+"/moved"); err != nil || name != "ok.png" {
		t.Fatalf("legit redirect: name=%q err=%v", name, err)
	}
	for _, p := range []string{"/to-metadata", "/to-localhost", "/to-file"} {
		if name, err := strict.DownloadCover(ctx, "bad", srv.URL+p); err == nil || name != "" {
			t.Errorf("%s: expected redirect rejection, got %q", p, name)
		}
	}
	if _, err := os.Stat(filepath.Join(coversDir, "bad.png")); !os.IsNotExist(err) {
		t.Fatalf("rejected cover written: %v", err)
	}
}

// Every hop is permitted, so only the redirect count stops the chain: the hop beyond maxCoverRedirects is never contacted.
func TestDownloadCoverRedirectLimit(t *testing.T) {
	t.Parallel()
	var beyondHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/hop/"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if n == maxCoverRedirects {
			beyondHits.Add(1)
			_, _ = w.Write(testPNG)
			return
		}
		http.Redirect(w, r, fmt.Sprintf("/hop/%d", n+1), http.StatusFound)
	}))
	t.Cleanup(srv.Close)

	coversDir := filepath.Join(t.TempDir(), "covers")
	res := NewResolver(Config{CoversDir: coversDir})
	allowLoopbackCovers(res)

	name, err := res.DownloadCover(context.Background(), "w", srv.URL+"/hop/0")
	if err == nil || !strings.Contains(err.Error(), "too many cover redirects") || name != "" {
		t.Fatalf("expected redirect limit failure, got name=%q err=%v", name, err)
	}
	if hits := beyondHits.Load(); hits != 0 {
		t.Fatalf("hop beyond redirect limit contacted %d times", hits)
	}
	if entries, err := os.ReadDir(coversDir); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	} else if len(entries) != 0 {
		t.Fatalf("covers dir has %d unexpected entries", len(entries))
	}
}

// Serial: swaps the process-global log output.
func TestLookupISBNLogsOptionalOpenLibraryFailures(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	base := providerServer(t, map[string]http.HandlerFunc{
		"/isbn/9780441172719.json": body(200, `{"title":"Dune","works":[{"key":"/works/OL1W"}],"authors":[{"key":"/authors/OL2A"},{"key":"/authors/OL3A"}]}`),
		"/works/OL1W.json":         body(500, ""),
		"/authors/OL3A.json":       body(500, ""),
	})
	cand, err := NewResolver(Config{OpenLibraryBase: base, HTTPClient: &http.Client{}}).LookupISBN(context.Background(), "9780441172719")
	if err != nil || cand == nil {
		t.Fatalf("cand=%+v err=%v, want usable edition despite optional failures", cand, err)
	}
	if cand.Title != "Dune" || cand.CoverURL != "https://covers.openlibrary.org/b/isbn/9780441172719-L.jpg?default=false" {
		t.Fatalf("cand = %+v, want edition title and ISBN cover fallback", cand)
	}
	for _, want := range []string{"/works/OL1W", "OL2A", "OL3A"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("logs %q missing %q", logs.String(), want)
		}
	}
}
