package metadata

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

func TestLookupAuthorPipelineOpenLibraryWikidataWikipedia(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/search/authors.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"docs": []map[string]any{
					{"key": "OL79034A", "name": "Frank Herbert"},
				},
			})
		case "/authors/OL79034A.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name":       "Frank Herbert",
				"bio":        map[string]string{"value": "OL raw bio"},
				"birth_date": "8 October 1920",
				"death_date": "11 February 1986",
				"photos":     []int{12345},
				"links": []map[string]string{
					{"title": "Amazon", "url": "https://www.amazon.com/frank"},
					{"title": "Bad", "url": "javascript:alert(1)"},
					{"title": "Official", "url": "https://dunenovels.com"},
				},
				"remote_ids": map[string]string{"wikidata": "Q7934"},
			})
		case "/w/api.php":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"entities": map[string]any{
					"Q7934": map[string]any{
						"sitelinks": map[string]any{
							"enwiki": map[string]string{"title": "Frank Herbert"},
						},
						"claims": map[string]any{
							"P856": []map[string]any{
								{"mainsnak": map[string]any{"datavalue": map[string]string{"value": "https://official.dunenovels.com"}}},
							},
						},
					},
				},
			})
		case "/api/rest_v1/page/summary/Frank_Herbert":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type":        "standard",
				"description": "American science fiction author (1920–1986)",
				"extract":     "Franklin Patrick Herbert Jr. was an American science-fiction author.",
				"thumbnail":   map[string]string{"source": "https://upload.wikimedia.org/frank.jpg"},
				"content_urls": map[string]any{
					"mobile": map[string]string{"page": "https://en.m.wikipedia.org/wiki/Frank_Herbert"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	res := NewResolver(Config{
		HTTPClient:      &http.Client{},
		OpenLibraryBase: srv.URL,
		WikidataBase:    srv.URL,
		WikipediaBase:   srv.URL,
	})
	cand, err := res.LookupAuthor(context.Background(), "Frank Herbert", "")
	if err != nil {
		t.Fatalf("LookupAuthor: %v", err)
	}
	if cand == nil {
		t.Fatalf("expected candidate")
	}
	if cand.OpenLibraryAuthorKey != "OL79034A" || cand.WikidataID != "Q7934" {
		t.Fatalf("unexpected IDs: %+v", cand)
	}
	if cand.ShortDescription != "American science fiction author (1920–1986)" {
		t.Fatalf("unexpected short description: %q", cand.ShortDescription)
	}
	if cand.Bio != "Franklin Patrick Herbert Jr. was an American science-fiction author." {
		t.Fatalf("expected Wikipedia extract to win, got %q", cand.Bio)
	}
	if cand.PhotoURL != "https://upload.wikimedia.org/frank.jpg" {
		t.Fatalf("expected Wikipedia portrait, got %q", cand.PhotoURL)
	}
	if cand.WebsiteURL != "https://official.dunenovels.com" {
		t.Fatalf("expected Wikidata P856 website, got %q", cand.WebsiteURL)
	}
	if cand.WikipediaURL != "https://en.m.wikipedia.org/wiki/Frank_Herbert" {
		t.Fatalf("unexpected wikipedia url: %q", cand.WikipediaURL)
	}
}

func TestLookupAuthorNoMatchAndHardcoverFallback(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/search/authors.json":
			_ = json.NewEncoder(w).Encode(map[string]any{"docs": []any{}})
		case "/graphql":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"authors": []map[string]any{
						{"name": "Indie Author", "bio": "Writes indie sci-fi.", "image": map[string]string{"url": "https://cdn.example/indie.jpg"}},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	res := NewResolver(Config{
		HTTPClient:      &http.Client{},
		OpenLibraryBase: srv.URL,
		WikidataBase:    srv.URL,
		WikipediaBase:   srv.URL,
		HardcoverURL:    srv.URL + "/graphql",
		HardcoverToken:  "test-token",
	})
	cand, err := res.LookupAuthor(context.Background(), "Indie Author", "")
	if err != nil {
		t.Fatalf("LookupAuthor: %v", err)
	}
	if cand == nil || cand.Bio != "Writes indie sci-fi." || cand.PhotoURL != "https://cdn.example/indie.jpg" {
		t.Fatalf("unexpected hardcover fallback result: %+v", cand)
	}

	resNoHC := NewResolver(Config{
		HTTPClient:      &http.Client{},
		OpenLibraryBase: srv.URL,
		WikidataBase:    srv.URL,
		WikipediaBase:   srv.URL,
	})
	miss, err := resNoHC.LookupAuthor(context.Background(), "Indie Author", "")
	if err != nil || miss != nil {
		t.Fatalf("expected (nil, nil) on miss, got (%+v, %v)", miss, err)
	}
}

func captureLogOutput(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	orig := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(orig) })
	return &buf
}

func TestLookupAuthorSkipsUnverifiedWikipediaFallback(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var wikiPaths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/search/authors.json":
			if r.URL.Query().Get("q") == "Unrelated Page Only" {
				_ = json.NewEncoder(w).Encode(map[string]any{"docs": []any{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"docs": []map[string]any{
					{"key": "OL123A", "name": "Other Author"},
					{"key": "/authors/OL555A/", "name": "Ada  Lovelace"},
				},
			})
		case "/authors/OL555A.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "Different OL Name",
				"bio":  "OL bio without Wikidata ID.",
				"links": []map[string]string{
					{"title": "Site", "url": "https://ol.example.com"},
				},
			})
		case "/api/rest_v1/page/summary/Ada_Lovelace", "/api/rest_v1/page/summary/Unrelated_Page_Only":
			mu.Lock()
			wikiPaths = append(wikiPaths, r.URL.Path)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type":        "standard",
				"description": "Unrelated place",
				"extract":     "Unrelated article extract.",
				"thumbnail":   map[string]string{"source": "https://upload.wikimedia.org/unrelated.jpg"},
				"content_urls": map[string]any{
					"desktop": map[string]string{"page": "https://en.wikipedia.org/wiki/" + strings.TrimPrefix(r.URL.Path, "/api/rest_v1/page/summary/")},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	res := NewResolver(Config{
		HTTPClient:      &http.Client{},
		OpenLibraryBase: srv.URL,
		WikidataBase:    srv.URL,
		WikipediaBase:   srv.URL,
	})

	cand, err := res.LookupAuthor(context.Background(), "Ada Lovelace", "")
	if err != nil || cand == nil {
		t.Fatalf("LookupAuthor(Ada Lovelace) = (%+v, %v), want candidate", cand, err)
	}
	if cand.OpenLibraryAuthorKey != "OL555A" {
		t.Fatalf("unexpected identity: %+v", cand)
	}
	if cand.Bio != "OL bio without Wikidata ID." || cand.WebsiteURL != "https://ol.example.com" {
		t.Fatalf("expected OL fields preserved, got %+v", cand)
	}
	if cand.ShortDescription != "" || cand.PhotoURL != "" || cand.WikipediaURL != "" {
		t.Fatalf("expected no unverified Wikipedia fields, got %+v", cand)
	}

	miss, err := res.LookupAuthor(context.Background(), "Unrelated Page Only", "")
	if err != nil || miss != nil {
		t.Fatalf("LookupAuthor(Unrelated Page Only) = (%+v, %v), want (nil, nil)", miss, err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(wikiPaths) != 0 {
		t.Fatalf("expected no name-based Wikipedia requests, got %v", wikiPaths)
	}
}

func TestLookupAuthorHardcoverFillsRemainingGaps(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/authors/OL700A.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "Partial Author",
				"bio":  "Existing OL bio.",
			})
		case "/graphql":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"authors": []map[string]any{
						{
							"name":  "Partial Author",
							"bio":   "Hardcover bio should not overwrite OL.",
							"image": map[string]string{"url": "https://cdn.example/partial.jpg"},
						},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	res := NewResolver(Config{
		HTTPClient:      &http.Client{},
		OpenLibraryBase: srv.URL,
		WikidataBase:    srv.URL,
		WikipediaBase:   srv.URL,
		HardcoverURL:    srv.URL + "/graphql",
		HardcoverToken:  "test-token",
	})
	cand, err := res.LookupAuthor(context.Background(), "Partial Author", "OL700A")
	if err != nil || cand == nil {
		t.Fatalf("LookupAuthor = (%+v, %v), want candidate", cand, err)
	}
	if cand.Bio != "Existing OL bio." || cand.PhotoURL != "https://cdn.example/partial.jpg" {
		t.Fatalf("unexpected merged candidate: %+v", cand)
	}
}

func TestLookupAuthorJoinedRedactedFailures(t *testing.T) {
	t.Parallel()
	const secret = "hc-secret/token+1"
	var mu sync.Mutex
	var wikiCalled bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search/authors.json":
			http.Error(w, "boom", http.StatusInternalServerError)
		case "/api/rest_v1/page/summary/Broken_Author":
			mu.Lock()
			wikiCalled = true
			mu.Unlock()
			http.Error(w, "bad gateway", http.StatusBadGateway)
		case "/graphql":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"errors": []map[string]string{
					{"message": "bad token " + secret + " and " + url.QueryEscape(secret)},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	res := NewResolver(Config{
		HTTPClient:      &http.Client{},
		OpenLibraryBase: srv.URL,
		WikidataBase:    srv.URL,
		WikipediaBase:   srv.URL,
		HardcoverURL:    srv.URL + "/graphql",
		HardcoverToken:  secret,
	})
	cand, err := res.LookupAuthor(context.Background(), "Broken Author", "")
	if cand != nil || err == nil {
		t.Fatalf("expected (nil, err), got (%+v, %v)", cand, err)
	}
	msg := err.Error()
	for _, want := range []string{"open library author", "hardcover author", "[REDACTED]"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("expected %q in joined error %q", want, msg)
		}
	}
	if strings.Contains(msg, secret) || strings.Contains(msg, url.QueryEscape(secret)) {
		t.Fatalf("secret leaked in error %q", msg)
	}
	mu.Lock()
	defer mu.Unlock()
	if wikiCalled {
		t.Fatalf("expected no name-based Wikipedia request when Open Library failed")
	}
}

func TestLookupAuthorPartialFailuresLoggedAndDataRetained(t *testing.T) {
	// Not parallel: captures process-global log output.
	const secret = "hc-partial/secret"

	t.Run("wikipedia failure retains wikidata website and OL data", func(t *testing.T) {
		logs := captureLogOutput(t)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/authors/OL79034A.json":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name":       "Frank Herbert",
					"bio":        "OL bio",
					"photos":     []int{99},
					"links":      []map[string]string{{"title": "Old", "url": "https://old.example.com"}},
					"remote_ids": map[string]string{"wikidata": "Q7934"},
				})
			case "/w/api.php":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"entities": map[string]any{
						"Q7934": map[string]any{
							"sitelinks": map[string]any{"enwiki": map[string]string{"title": "Frank Herbert"}},
							"claims": map[string]any{
								"P856": []map[string]any{
									{"mainsnak": map[string]any{"datavalue": map[string]string{"value": "https://official.example.com"}}},
								},
							},
						},
					},
				})
			case "/api/rest_v1/page/summary/Frank_Herbert":
				http.Error(w, "wikipedia outage", http.StatusInternalServerError)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		res := NewResolver(Config{
			HTTPClient:      &http.Client{},
			OpenLibraryBase: srv.URL,
			WikidataBase:    srv.URL,
			WikipediaBase:   srv.URL,
		})
		cand, err := res.LookupAuthor(context.Background(), "Frank Herbert", "OL79034A")
		if err == nil || cand == nil {
			t.Fatalf("LookupAuthor = (%+v, %v), want candidate and error", cand, err)
		}
		if cand.WebsiteURL != "https://official.example.com" {
			t.Fatalf("expected Wikidata P856 website to override OL, got %q", cand.WebsiteURL)
		}
		if cand.Bio != "OL bio" {
			t.Fatalf("expected OL bio retained, got %+v", cand)
		}
		logText := logs.String()
		if !strings.Contains(logText, "wikidata/wikipedia") || !strings.Contains(logText, "wikipedia") || !strings.Contains(logText, "500") {
			t.Fatalf("expected Wikipedia partial failure logged, got %q", logText)
		}
	})

	t.Run("hardcover failure logged redacted when OL matches", func(t *testing.T) {
		logs := captureLogOutput(t)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/authors/OL777A.json":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name": "Surviving Author",
					"bio":  "Survived via OL.",
				})
			case "/graphql":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"errors": []map[string]string{{"message": "auth failed for " + secret}},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		res := NewResolver(Config{
			HTTPClient:      &http.Client{},
			OpenLibraryBase: srv.URL,
			WikidataBase:    srv.URL,
			WikipediaBase:   srv.URL,
			HardcoverURL:    srv.URL + "/graphql",
			HardcoverToken:  secret,
		})
		cand, err := res.LookupAuthor(context.Background(), "Surviving Author", "OL777A")
		if err == nil || cand == nil {
			t.Fatalf("LookupAuthor = (%+v, %v), want candidate and error", cand, err)
		}
		if cand.Bio != "Survived via OL." {
			t.Fatalf("unexpected surviving candidate: %+v", cand)
		}
		logText := logs.String()
		for _, want := range []string{"hardcover author", "[REDACTED]"} {
			if !strings.Contains(logText, want) {
				t.Fatalf("expected %q in log output %q", want, logText)
			}
		}
		if strings.Contains(logText, secret) {
			t.Fatalf("secret leaked in log output %q", logText)
		}
	})

	t.Run("OL failure logged when hardcover matches", func(t *testing.T) {
		logs := captureLogOutput(t)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/search/authors.json":
				http.Error(w, "ol down", http.StatusInternalServerError)
			case "/graphql":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"authors": []map[string]any{
							{"name": "Surviving Author", "bio": "Survived via Hardcover."},
						},
					},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		res := NewResolver(Config{
			HTTPClient:      &http.Client{},
			OpenLibraryBase: srv.URL,
			WikidataBase:    srv.URL,
			WikipediaBase:   srv.URL,
			HardcoverURL:    srv.URL + "/graphql",
			HardcoverToken:  secret,
		})
		cand, err := res.LookupAuthor(context.Background(), "Surviving Author", "")
		if err == nil || cand == nil {
			t.Fatalf("LookupAuthor = (%+v, %v), want candidate and error", cand, err)
		}
		if cand.Bio != "Survived via Hardcover." {
			t.Fatalf("unexpected surviving candidate: %+v", cand)
		}
		logText := logs.String()
		if !strings.Contains(logText, "open library author") || !strings.Contains(logText, "500") {
			t.Fatalf("expected OL partial failure logged, got %q", logText)
		}
	})

	t.Run("not found and invalid wikidata website do not log or clobber OL", func(t *testing.T) {
		logs := captureLogOutput(t)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/authors/OL888A.json":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name":       "Clean Author",
					"bio":        "OL bio",
					"links":      []map[string]string{{"title": "Official", "url": "https://clean.example.com"}},
					"remote_ids": map[string]string{"wikidata": "Q888"},
				})
			case "/w/api.php":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"entities": map[string]any{
						"Q888": map[string]any{
							"sitelinks": map[string]any{"enwiki": map[string]string{"title": "Clean Author"}},
							"claims": map[string]any{
								"P856": []map[string]any{
									{"mainsnak": map[string]any{"datavalue": map[string]string{"value": "javascript:alert(1)"}}},
								},
							},
						},
					},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		res := NewResolver(Config{
			HTTPClient:      &http.Client{},
			OpenLibraryBase: srv.URL,
			WikidataBase:    srv.URL,
			WikipediaBase:   srv.URL,
		})
		cand, err := res.LookupAuthor(context.Background(), "Clean Author", "OL888A")
		if err != nil || cand == nil {
			t.Fatalf("LookupAuthor = (%+v, %v), want candidate", cand, err)
		}
		if cand.WebsiteURL != "https://clean.example.com" {
			t.Fatalf("expected invalid Wikidata URL not to clobber OL website, got %q", cand.WebsiteURL)
		}
		if logs.Len() != 0 {
			t.Fatalf("expected no error log on 404, got %q", logs.String())
		}
	})
}

func TestLookupAuthorIgnoresNonStringLinkTitles(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/authors/OL901A.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"bio": "OL bio",
				"links": []map[string]any{
					{"title": 42, "url": "https://www.amazon.com/author"},
					{"title": map[string]string{"en": "Bad"}, "url": "javascript:alert(1)"},
					{"title": map[string]any{"value": "Official"}, "url": "https://author.example.com"},
					{"url": "https://fallback.example.com"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	res := NewResolver(Config{
		HTTPClient:      &http.Client{},
		OpenLibraryBase: srv.URL,
		WikidataBase:    srv.URL,
		WikipediaBase:   srv.URL,
	})
	cand, err := res.LookupAuthor(context.Background(), "Example Author", "OL901A")
	if err != nil {
		t.Fatalf("LookupAuthor: %v", err)
	}
	if cand == nil {
		t.Fatalf("expected candidate")
	}
	if cand.WebsiteURL != "https://author.example.com" {
		t.Fatalf("WebsiteURL = %q, want %q", cand.WebsiteURL, "https://author.example.com")
	}
}

func TestIsSkippedAuthorLink(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		url  string
		want bool
	}{
		// Exact skipped hosts
		{"goodreads exact", "https://goodreads.com/author", true},
		{"bookshop exact", "https://bookshop.org/shop/author", true},
		{"barnesandnoble exact", "https://barnesandnoble.com/w/book", true},
		{"twitter exact", "https://twitter.com/author", true},
		{"x exact", "https://x.com/author", true},
		{"facebook exact", "https://facebook.com/author", true},
		{"instagram exact", "https://instagram.com/author", true},
		{"tiktok exact", "https://tiktok.com/@author", true},
		{"wikipedia exact", "https://wikipedia.org/wiki/Author", true},
		{"wikidata exact", "https://wikidata.org/wiki/Q123", true},
		{"openlibrary exact", "https://openlibrary.org/authors/OL1A", true},
		// Subdomains of skipped hosts
		{"twitter subdomain", "https://www.twitter.com/author", true},
		{"x subdomain", "https://mobile.x.com/author", true},
		{"goodreads subdomain", "https://www.goodreads.com/author/show/1", true},
		{"wikipedia subdomain", "https://en.wikipedia.org/wiki/Author", true},
		{"facebook subdomain", "https://m.facebook.com/author", true},
		// Regional Amazon TLDs and subdomains
		{"amazon com", "https://amazon.com/dp/123", true},
		{"amazon www com", "https://www.amazon.com/author", true},
		{"amazon co uk", "https://amazon.co.uk/dp/123", true},
		{"amazon www de", "https://www.amazon.de/author", true},
		{"amazon smile co jp", "https://smile.amazon.co.jp/dp/123", true},
		{"amazon com au", "https://amazon.com.au/author", true},
		{"amazon fr", "https://amazon.fr/author", true},
		// Case and trailing dot normalization
		{"uppercase trailing dot", "https://WWW.X.COM./author", true},
		{"amazon mixed case trailing dot", "https://Amazon.Co.UK./author", true},
		// Kept substring-lookalike author domains
		{"alex.com", "https://alex.com", false},
		{"felix.com", "https://felix.com", false},
		{"max.com", "https://max.com", false},
		{"phoenix.com", "https://phoenix.com", false},
		{"mygoodreads.company", "https://mygoodreads.company", false},
		{"mygoodreads.com", "https://mygoodreads.com", false},
		{"notamazon.com", "https://notamazon.com", false},
		{"amazon.example.com", "https://amazon.example.com", false},
		{"myopenlibrary.org", "https://myopenlibrary.org", false},
		{"dunenovels.com", "https://dunenovels.com", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isSkippedAuthorLink(tc.url); got != tc.want {
				t.Errorf("isSkippedAuthorLink(%q) = %v, want %v", tc.url, got, tc.want)
			}
		})
	}
}

func TestLookupHardcoverAuthor(t *testing.T) {
	t.Parallel()
	const token = "hc-author-secret"

	t.Run("success", func(t *testing.T) {
		var gotAuth, gotQuery, gotVarName string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotAuth = r.Header.Get("Authorization")
			var req struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			gotQuery = req.Query
			if v, ok := req.Variables["name"].(string); ok {
				gotVarName = v
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"authors": []map[string]any{
						{
							"name":  "Octavia  Butler",
							"bio":   "  Science fiction author.  ",
							"image": map[string]string{"url": "https://cdn.example/octavia.jpg"},
						},
					},
				},
			})
		}))
		defer srv.Close()

		res := NewResolver(Config{
			HTTPClient:     &http.Client{},
			HardcoverURL:   srv.URL + "/graphql",
			HardcoverToken: token,
		})
		cand, err := res.lookupHardcoverAuthor(context.Background(), "octavia butler")
		if err != nil {
			t.Fatalf("lookupHardcoverAuthor error: %v", err)
		}
		if cand == nil {
			t.Fatalf("expected candidate")
		}
		if cand.Bio != "Science fiction author." || cand.PhotoURL != "https://cdn.example/octavia.jpg" {
			t.Fatalf("unexpected candidate: %+v", cand)
		}
		if gotAuth != "Bearer "+token {
			t.Errorf("Authorization = %q, want Bearer token", gotAuth)
		}
		if !strings.Contains(gotQuery, "authors(where: {name: {_ilike: $name}}, limit: 1)") || gotVarName != "octavia butler" {
			t.Errorf("unexpected GraphQL request: query=%q name=%q", gotQuery, gotVarName)
		}
	})

	t.Run("name mismatch returns nil", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"authors": []map[string]any{
						{"name": "Different Author", "bio": "Wrong match."},
					},
				},
			})
		}))
		defer srv.Close()

		res := NewResolver(Config{
			HTTPClient:     &http.Client{},
			HardcoverURL:   srv.URL + "/graphql",
			HardcoverToken: token,
		})
		cand, err := res.lookupHardcoverAuthor(context.Background(), "Octavia Butler")
		if err != nil || cand != nil {
			t.Fatalf("expected (nil, nil), got (%+v, %v)", cand, err)
		}
	})

	t.Run("graphql error scrubbed", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"errors": []map[string]string{
					{"message": "invalid token " + token},
				},
			})
		}))
		defer srv.Close()

		res := NewResolver(Config{
			HTTPClient:     &http.Client{},
			HardcoverURL:   srv.URL + "/graphql",
			HardcoverToken: token,
		})
		cand, err := res.lookupHardcoverAuthor(context.Background(), "Octavia Butler")
		if cand != nil || err == nil {
			t.Fatalf("expected (nil, err), got (%+v, %v)", cand, err)
		}
		if strings.Contains(err.Error(), token) {
			t.Fatalf("token leaked in error: %q", err.Error())
		}
		if !strings.Contains(err.Error(), "hardcover graphql errors") {
			t.Fatalf("unexpected error: %q", err.Error())
		}
	})

	t.Run("transport error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		srv.Close()

		res := NewResolver(Config{
			HTTPClient:     &http.Client{},
			HardcoverURL:   srv.URL + "/graphql",
			HardcoverToken: token,
		})
		cand, err := res.lookupHardcoverAuthor(context.Background(), "Octavia Butler")
		if cand != nil || err == nil {
			t.Fatalf("expected (nil, err), got (%+v, %v)", cand, err)
		}
	})
}
