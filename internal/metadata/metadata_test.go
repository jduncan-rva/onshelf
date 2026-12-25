package metadata

import (
	"bytes"
	"context"
	"encoding/json"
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

func TestLookupASINProvidersAndMerge(t *testing.T) {
	t.Parallel()
	const (
		rawASIN = " b00b7npry8 "
		asin    = "B00B7NPRY8"
		hcToken = "hc-asin-secret"
	)
	olHit := `{"docs":[{"key":"/works/OL893415W","title":"Dune","author_name":["Frank Herbert"],"first_publish_year":1965,"isbn":["9780441172719"],"number_of_pages_median":658,"cover_i":12345}]}`
	olSparse := `{"docs":[{"key":"/works/OL893415W","title":"Dune"}]}`
	olEmpty := `{"docs":[]}`
	hcHit := `{"data":{"editions":[{"isbn_10":"0441172717","isbn_13":"9780441172719","book":{"id":42,"title":"Dune HC","description":"Desert planet.","pages":658,"release_year":1965,"cached_tags":{"Genre":[{"tag":"Science Fiction"}]},"image":{"url":"https://hc.example/dune.jpg"},"book_series":[{"position":1,"series":{"name":"Dune"}}],"contributions":[{"author":{"name":" Frank Herbert "}},{"author":null},{"author":{"name":"   "}},{"author":{"name":"Frank Herbert"}},{"author":{"name":"Brian Herbert"}}]}}]}}`
	hcEmpty := `{"data":{"editions":[]}}`

	cases := []struct {
		name        string
		ol          http.HandlerFunc
		hc          http.HandlerFunc
		useHC       bool
		wantNil     bool
		wantSource  string
		wantTitle   string
		wantAuthors []string
		wantISBN13  string
		wantISBN10  string
		wantSeries  string
		wantDesc    string
		wantWorkKey string
		wantHCID    int
		wantErr     string
	}{
		{name: "open library id_amazon hit", ol: body(200, olHit), wantSource: "openlibrary", wantTitle: "Dune", wantAuthors: []string{"Frank Herbert"}, wantISBN13: "9780441172719", wantISBN10: "0441172717", wantWorkKey: "/works/OL893415W"},
		{name: "hardcover hit with authors and isbns", ol: body(200, olEmpty), hc: body(200, hcHit), useHC: true, wantSource: "hardcover", wantTitle: "Dune HC", wantAuthors: []string{"Frank Herbert", "Brian Herbert"}, wantISBN13: "9780441172719", wantISBN10: "0441172717", wantSeries: "Dune", wantDesc: "Desert planet.", wantHCID: 42},
		{name: "merged open library and hardcover hit", ol: body(200, olSparse), hc: body(200, hcHit), useHC: true, wantSource: "openlibrary", wantTitle: "Dune", wantAuthors: []string{"Frank Herbert", "Brian Herbert"}, wantISBN13: "9780441172719", wantISBN10: "0441172717", wantSeries: "Dune", wantDesc: "Desert planet.", wantWorkKey: "/works/OL893415W", wantHCID: 42},
		{name: "no match empty docs and editions", ol: body(200, olEmpty), hc: body(200, hcEmpty), useHC: true, wantNil: true},
		{name: "no match ol 404 and empty editions", ol: body(404, ""), hc: body(200, hcEmpty), useHC: true, wantNil: true},
		{name: "hardcover fallback after ol outage", ol: body(503, ""), hc: body(200, hcHit), useHC: true, wantSource: "hardcover", wantTitle: "Dune HC", wantAuthors: []string{"Frank Herbert", "Brian Herbert"}, wantISBN13: "9780441172719", wantISBN10: "0441172717", wantSeries: "Dune", wantDesc: "Desert planet.", wantHCID: 42},
		{name: "hardcover outage with ol candidate", ol: body(200, olHit), hc: body(500, ""), useHC: true, wantSource: "openlibrary", wantTitle: "Dune", wantAuthors: []string{"Frank Herbert"}, wantISBN13: "9780441172719", wantISBN10: "0441172717", wantWorkKey: "/works/OL893415W"},
		{name: "ol outage unresolved", ol: body(503, ""), wantErr: "open library: upstream 503"},
		{name: "hardcover graphql error redacted", ol: body(200, olEmpty), hc: body(200, `{"errors":[{"message":"bad `+hcToken+`"}]}`), useHC: true, wantErr: "hardcover graphql errors: bad [REDACTED]"},
		{name: "hardcover missing editions", ol: body(200, olEmpty), hc: body(200, `{"data":null}`), useHC: true, wantErr: "missing editions"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var googleHits, olHits, hcHits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/search.json":
					olHits.Add(1)
					if q, lim := r.URL.Query().Get("q"), r.URL.Query().Get("limit"); q != "id_amazon:"+asin || lim != "1" {
						t.Errorf("search query = (%q, limit=%q), want (id_amazon:%s, limit=1)", q, lim, asin)
					}
					tc.ol(w, r)
				case "/graphql":
					hcHits.Add(1)
					if got := r.Header.Get("Authorization"); got != "Bearer "+hcToken {
						t.Errorf("Authorization = %q", got)
					}
					var req struct {
						Query     string         `json:"query"`
						Variables map[string]any `json:"variables"`
					}
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
						t.Errorf("decode graphql request: %v", err)
					} else {
						for _, part := range []string{"editions(where: {asin: {_eq: $asin}}, limit: 1)", "isbn_10", "isbn_13", "contributions { author { name } }"} {
							if !strings.Contains(req.Query, part) {
								t.Errorf("graphql query %q missing %q", req.Query, part)
							}
						}
						if req.Variables["asin"] != asin {
							t.Errorf("graphql asin = %v, want %q", req.Variables["asin"], asin)
						}
					}
					tc.hc(w, r)
				case "/books/v1/volumes":
					googleHits.Add(1)
					http.Error(w, "google must not be called", http.StatusInternalServerError)
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(srv.Close)

			cfg := Config{OpenLibraryBase: srv.URL, GoogleBooksBase: srv.URL, GoogleBooksKey: "gb-never", HTTPClient: &http.Client{}}
			if tc.useHC {
				cfg.HardcoverURL, cfg.HardcoverToken = srv.URL+"/graphql", hcToken
			}
			cand, err := NewResolver(cfg).LookupASIN(context.Background(), rawASIN)
			if hits := googleHits.Load(); hits != 0 {
				t.Fatalf("Google Books called %d times", hits)
			}
			if olHits.Load() != 1 || (tc.useHC && hcHits.Load() != 1) || (!tc.useHC && hcHits.Load() != 0) {
				t.Fatalf("unexpected hit counts: ol=%d hc=%d useHC=%v", olHits.Load(), hcHits.Load(), tc.useHC)
			}
			if tc.wantErr != "" {
				if err == nil || cand != nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("cand=%+v err=%v, want error containing %q", cand, err, tc.wantErr)
				}
				assertNoSecrets(t, err.Error(), hcToken, "gb-never")
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantNil {
				if cand != nil {
					t.Fatalf("got cand=%+v, want nil", cand)
				}
				return
			}
			if cand == nil || cand.ASIN != asin || cand.Format != "ebook" || cand.Source != tc.wantSource || cand.Title != tc.wantTitle {
				t.Fatalf("cand = %+v", cand)
			}
			if !slices.Equal(cand.Authors, tc.wantAuthors) || cand.ISBN13 != tc.wantISBN13 || cand.ISBN10 != tc.wantISBN10 {
				t.Fatalf("authors/isbns mismatch: %+v", cand)
			}
			if cand.SeriesName != tc.wantSeries || cand.Description != tc.wantDesc || cand.OpenLibraryWorkKey != tc.wantWorkKey {
				t.Fatalf("metadata mismatch: %+v", cand)
			}
			if tc.wantHCID > 0 && (cand.HardcoverBookID == nil || *cand.HardcoverBookID != tc.wantHCID) {
				t.Fatalf("HardcoverBookID = %v, want %d", cand.HardcoverBookID, tc.wantHCID)
			}
		})
	}
}

func TestLookupASINDisabledAndInvalid(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	base := providerServer(t, map[string]http.HandlerFunc{
		"/search.json":      func(w http.ResponseWriter, _ *http.Request) { hits.Add(1) },
		"/graphql":          func(w http.ResponseWriter, _ *http.Request) { hits.Add(1) },
		"/books/v1/volumes": func(w http.ResponseWriter, _ *http.Request) { hits.Add(1) },
	})
	disabled := NewResolver(Config{OpenLibraryBase: base, GoogleBooksBase: base, HardcoverURL: base + "/graphql", HardcoverToken: "tok", Disabled: true, HTTPClient: &http.Client{}})
	if cand, err := disabled.LookupASIN(context.Background(), "B00B7NPRY8"); cand != nil || err != nil {
		t.Fatalf("disabled LookupASIN = (%+v, %v), want (nil, nil)", cand, err)
	}
	enabled := NewResolver(Config{OpenLibraryBase: base, GoogleBooksBase: base, HardcoverURL: base + "/graphql", HardcoverToken: "tok", HTTPClient: &http.Client{}})
	for _, bad := range []string{"", "not-an-asin", "0441172717", "https://www.amazon.com/dp/B00B7NPRY8"} {
		if cand, err := enabled.LookupASIN(context.Background(), bad); cand != nil || err == nil {
			t.Fatalf("LookupASIN(%q) = (%+v, %v), want error", bad, cand, err)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("unexpected outbound hits: %d", hits.Load())
	}
}
