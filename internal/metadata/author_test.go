package metadata

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
		case "/api/rest_v1/page/summary/Indie_Author":
			http.NotFound(w, r)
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
		OpenLibraryBase: srv.URL,
		WikidataBase:    srv.URL,
		WikipediaBase:   srv.URL,
	})
	miss, err := resNoHC.LookupAuthor(context.Background(), "Indie Author", "")
	if err != nil || miss != nil {
		t.Fatalf("expected (nil, nil) on miss, got (%+v, %v)", miss, err)
	}
}
