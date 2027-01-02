package metadata

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/library"
)

type hcGraphQLReq struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables"`
}

func newHardcoverTestServer(t *testing.T, token string, handle func(t *testing.T, w http.ResponseWriter, r *http.Request, req hcGraphQLReq)) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if got := r.Header.Get("Authorization"); got != "Bearer "+token {
			t.Errorf("Authorization = %q, want Bearer %s", got, token)
		}
		var req hcGraphQLReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode graphql request: %v", err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		handle(t, w, r, req)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func newHardcoverTestResolver(url, token string, disabled bool) *Resolver {
	return NewResolver(Config{
		HardcoverURL:   url,
		HardcoverToken: token,
		Disabled:       disabled,
		HTTPClient:     &http.Client{},
	})
}

func TestLookupHardcoverFallbackSkipsWithoutTokenOrWhenDisabled(t *testing.T) {
	t.Parallel()
	const token = "hc-skip-secret"
	srv, hits := newHardcoverTestServer(t, token, func(t *testing.T, w http.ResponseWriter, _ *http.Request, _ hcGraphQLReq) {
		http.Error(w, "must not be called", http.StatusInternalServerError)
	})

	cases := []struct {
		name     string
		token    string
		disabled bool
		asin     string
		title    string
		author   string
	}{
		{name: "no token", token: "", asin: "B00123456X", title: "Dune", author: "Frank Herbert"},
		{name: "disabled", token: token, disabled: true, asin: "B00123456X", title: "Dune", author: "Frank Herbert"},
		{name: "title only without author", token: token, asin: "", title: "Dune", author: "   "},
		{name: "author only without title", token: token, asin: "bad-asin", title: "!!!", author: "Frank Herbert"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := newHardcoverTestResolver(srv.URL, tc.token, tc.disabled)
			cand, err := res.LookupHardcoverFallback(context.Background(), tc.asin, tc.title, tc.author)
			if err != nil || cand != nil {
				t.Fatalf("LookupHardcoverFallback() = (%+v, %v), want (nil, nil)", cand, err)
			}
		})
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("unexpected Hardcover request count: %d, want 0", got)
	}
}

func TestLookupHardcoverFallbackASINHit(t *testing.T) {
	t.Parallel()
	const token = "hc-asin-secret"
	srv, hits := newHardcoverTestServer(t, token, func(t *testing.T, w http.ResponseWriter, _ *http.Request, req hcGraphQLReq) {
		if !strings.Contains(req.Query, "editions(where: {asin: {_eq: $asin}}, limit: 1)") {
			t.Errorf("unexpected query: %s", req.Query)
		}
		if req.Variables["asin"] != "B00123456X" {
			t.Errorf("asin variable = %v, want B00123456X", req.Variables["asin"])
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"editions":[{"isbn_10":"0441172717","isbn_13":"9780441172719","book":{"id":42,"title":"Dune","pages":412,"description":"Arrakis.","book_series":[{"position":1,"series":{"name":"Dune"}}],"contributions":[{"author":{"name":"Frank Herbert"}}]}}]}}`))
	})

	cand, err := newHardcoverTestResolver(srv.URL, token, false).LookupHardcoverFallback(context.Background(), " b00123456x ", "Ignored Title", "Ignored Author")
	if err != nil {
		t.Fatalf("LookupHardcoverFallback() error = %v", err)
	}
	if cand == nil {
		t.Fatal("LookupHardcoverFallback() = nil, want candidate")
	}
	if cand.HardcoverBookID == nil || *cand.HardcoverBookID != 42 {
		t.Fatalf("HardcoverBookID = %v, want 42", cand.HardcoverBookID)
	}
	if cand.SeriesName != "Dune" || cand.SeriesPosition == nil || *cand.SeriesPosition != 1 {
		t.Fatalf("Series = (%q, %v), want (Dune, 1)", cand.SeriesName, cand.SeriesPosition)
	}
	if cand.Description != "Arrakis." {
		t.Fatalf("Description = %q, want Arrakis.", cand.Description)
	}
	if cand.PageCount != nil {
		t.Fatalf("PageCount = %v, want nil on fallback match", *cand.PageCount)
	}
	if hits.Load() != 1 {
		t.Fatalf("request count = %d, want 1 (should stop after ASIN hit)", hits.Load())
	}
}

func TestLookupHardcoverFallbackASINMissFallsBackToExactTitleAuthor(t *testing.T) {
	t.Parallel()
	const token = "hc-fallback-secret"
	var sawASIN, sawBooks bool
	srv, hits := newHardcoverTestServer(t, token, func(t *testing.T, w http.ResponseWriter, _ *http.Request, req hcGraphQLReq) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(req.Query, "editions(where: {asin:"):
			sawASIN = true
			_, _ = w.Write([]byte(`{"data":{"editions":[]}}`))
		case strings.Contains(req.Query, "books(where: {title:"):
			sawBooks = true
			if !strings.Contains(req.Query, "contributions { author { name } }") {
				t.Errorf("title query missing contributions: %s", req.Query)
			}
			if req.Variables["title"] != "Dune: Messiah!" {
				t.Errorf("title variable = %v, want %q", req.Variables["title"], "Dune: Messiah!")
			}
			_, _ = w.Write([]byte(`{"data":{"books":[
				{"id":10,"title":"Dune: Messiah!","pages":999,"book_series":[{"position":2,"series":{"name":"Dune"}}],"contributions":[{"author":{"name":"Other Author"}}]},
				{"id":43,"title":"dune   messiah","pages":256,"book_series":[{"position":2,"series":{"name":"Dune"}}],"contributions":[null,{"author":{"name":"Brian Herbert"}},{"author":{"name":"Frank  Herbert."}}]},
				{"id":43,"title":"Dune Messiah","pages":256,"book_series":[{"position":2,"series":{"name":"Dune"}}],"contributions":[{"author":{"name":"Frank Herbert"}}]}
			]}}`))
		default:
			t.Errorf("unexpected query: %s", req.Query)
			http.Error(w, "unexpected query", http.StatusBadRequest)
		}
	})

	cand, err := newHardcoverTestResolver(srv.URL, token, false).LookupHardcoverFallback(context.Background(), "B00123456X", "  Dune: Messiah!  ", "frank herbert")
	if err != nil {
		t.Fatalf("LookupHardcoverFallback() error = %v", err)
	}
	if !sawASIN || !sawBooks || hits.Load() != 2 {
		t.Fatalf("sawASIN=%v sawBooks=%v hits=%d, want true true 2", sawASIN, sawBooks, hits.Load())
	}
	if cand != nil && cand.PageCount != nil {
		t.Fatalf("PageCount = %v, want nil on fallback match", *cand.PageCount)
	}
	assertCandidateSeries(t, cand, 43, "Dune", 2)
}

func assertCandidateSeries(t *testing.T, cand *library.CandidateBook, wantID int, wantSeries string, wantPos float64) {
	t.Helper()
	if cand == nil {
		t.Fatal("candidate = nil, want match")
	}
	if cand.HardcoverBookID == nil || *cand.HardcoverBookID != wantID {
		t.Fatalf("HardcoverBookID = %v, want %d", cand.HardcoverBookID, wantID)
	}
	if cand.SeriesName != wantSeries || cand.SeriesPosition == nil || *cand.SeriesPosition != wantPos {
		t.Fatalf("Series = (%q, %v), want (%q, %v)", cand.SeriesName, cand.SeriesPosition, wantSeries, wantPos)
	}
	if cand.Source != "hardcover" {
		t.Fatalf("Source = %q, want hardcover", cand.Source)
	}
}

func TestLookupHardcoverFallbackRejectsNonExactOrAmbiguousMatches(t *testing.T) {
	t.Parallel()
	const token = "hc-reject-secret"

	cases := []struct {
		name  string
		title string
		body  string
	}{
		{
			name:  "author mismatch",
			title: "Dune",
			body:  `{"data":{"books":[{"id":1,"title":"Dune","book_series":[{"position":1,"series":{"name":"Dune"}}],"contributions":[{"author":{"name":"Someone Else"}}]}]}}`,
		},
		{
			name:  "missing contributions",
			title: "Dune",
			body:  `{"data":{"books":[{"id":1,"title":"Dune","book_series":[{"position":1,"series":{"name":"Dune"}}]}]}}`,
		},
		{
			name:  "near-miss subtitle",
			title: "Dune",
			body:  `{"data":{"books":[{"id":1,"title":"Dune Messiah","book_series":[{"position":2,"series":{"name":"Dune"}}],"contributions":[{"author":{"name":"Frank Herbert"}}]}]}}`,
		},
		{
			name:  "near-miss leading article",
			title: "Dune",
			body:  `{"data":{"books":[{"id":1,"title":"The Dune","contributions":[{"author":{"name":"Frank Herbert"}}]}]}}`,
		},
		{
			name:  "ambiguous distinct matches",
			title: "Dune",
			body:  `{"data":{"books":[{"id":1,"title":"Dune","book_series":[{"position":1,"series":{"name":"Dune"}}],"contributions":[{"author":{"name":"Frank Herbert"}}]},{"id":2,"title":"dune!","book_series":[{"position":1,"series":{"name":"Dune Alt"}}],"contributions":[{"author":{"name":"Frank Herbert"}}]}]}}`,
		},
		{
			name:  "empty books list",
			title: "Dune",
			body:  `{"data":{"books":[]}}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, _ := newHardcoverTestServer(t, token, func(t *testing.T, w http.ResponseWriter, _ *http.Request, _ hcGraphQLReq) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			})
			cand, err := newHardcoverTestResolver(srv.URL, token, false).LookupHardcoverFallback(context.Background(), "", tc.title, "Frank Herbert")
			if err != nil {
				t.Fatalf("LookupHardcoverFallback() error = %v, want nil", err)
			}
			if cand != nil {
				t.Fatalf("LookupHardcoverFallback() = %+v, want nil", cand)
			}
		})
	}
}

func TestLookupHardcoverFallbackErrorsAreRedacted(t *testing.T) {
	t.Parallel()
	const token = "hc-super-secret-token"

	cases := []struct {
		name    string
		asin    string
		handle  func(w http.ResponseWriter, r *http.Request)
		wantErr string
	}{
		{
			name: "graphql error on title search",
			handle: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"errors":[{"message":"bad bearer ` + token + `"}]}`))
			},
			wantErr: "hardcover graphql errors: bad bearer [REDACTED]",
		},
		{
			name: "missing books field",
			handle: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"data":null}`))
			},
			wantErr: "missing books",
		},
		{
			name: "http error with token in URL",
			asin: "B00123456X",
			handle: func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "upstream failure", http.StatusInternalServerError)
			},
			wantErr: "upstream 500",
		},
		{
			name: "redirect refused on credentialed request",
			handle: func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "/other", http.StatusFound)
			},
			wantErr: "redirect refused",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, _ := newHardcoverTestServer(t, token, func(_ *testing.T, w http.ResponseWriter, r *http.Request, _ hcGraphQLReq) {
				tc.handle(w, r)
			})
			targetURL := srv.URL + "/graphql?debug=" + token
			cand, err := newHardcoverTestResolver(targetURL, token, false).LookupHardcoverFallback(context.Background(), tc.asin, "Dune", "Frank Herbert")
			if cand != nil {
				t.Fatalf("LookupHardcoverFallback() candidate = %+v, want nil", cand)
			}
			if err == nil {
				t.Fatal("LookupHardcoverFallback() error = nil, want error")
			}
			msg := err.Error()
			if strings.Contains(msg, token) {
				t.Fatalf("error leaked token: %q", msg)
			}
			if !strings.Contains(msg, tc.wantErr) {
				t.Fatalf("error = %q, want substring %q", msg, tc.wantErr)
			}
		})
	}
}

func TestLookupHardcoverQueryPagesScope(t *testing.T) {
	t.Parallel()
	const token = "hc-pages-scope-secret"
	var isbnQuery, titleQuery string
	srv, _ := newHardcoverTestServer(t, token, func(t *testing.T, w http.ResponseWriter, _ *http.Request, req hcGraphQLReq) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(req.Query, "editions(where: {isbn_13:"):
			isbnQuery = req.Query
			_, _ = w.Write([]byte(`{"data":{"editions":[{"book":{"id":42,"title":"Dune","pages":412,"contributions":[]}}]}}`))
		case strings.Contains(req.Query, "books(where: {title:"):
			titleQuery = req.Query
			_, _ = w.Write([]byte(`{"data":{"books":[{"id":42,"title":"Dune","pages":412,"contributions":[{"author":{"name":"Frank Herbert"}}]}]}}`))
		default:
			t.Errorf("unexpected query: %s", req.Query)
		}
	})
	res := newHardcoverTestResolver(srv.URL, token, false)

	isbnCand, err := res.lookupHardcoverISBN(context.Background(), "9780441172719")
	if err != nil || isbnCand == nil || isbnCand.PageCount == nil || *isbnCand.PageCount != 412 {
		t.Fatalf("lookupHardcoverISBN() = (%+v, %v), want PageCount 412", isbnCand, err)
	}
	if !strings.Contains(isbnQuery, "pages") {
		t.Fatalf("ISBN query omits pages: %s", isbnQuery)
	}

	cand, err := res.LookupHardcoverFallback(context.Background(), "", "Dune", "Frank Herbert")
	if err != nil || cand == nil || cand.HardcoverBookID == nil || *cand.HardcoverBookID != 42 {
		t.Fatalf("LookupHardcoverFallback() = (%+v, %v), want match 42", cand, err)
	}
	if cand.PageCount != nil {
		t.Fatalf("PageCount = %v, want nil on fallback match", *cand.PageCount)
	}
	if strings.Contains(titleQuery, "pages") {
		t.Fatalf("title/author query requests pages: %s", titleQuery)
	}
}

func TestLookupHardcoverDirectRetainsPageCount(t *testing.T) {
	t.Parallel()
	const token = "hc-direct-pages-secret"
	olSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	t.Cleanup(olSrv.Close)

	hcSrv, _ := newHardcoverTestServer(t, token, func(t *testing.T, w http.ResponseWriter, _ *http.Request, req hcGraphQLReq) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(req.Query, "editions(where: {isbn_13:"):
			_, _ = w.Write([]byte(`{"data":{"editions":[{"book":{"id":42,"title":"Dune","pages":412,"contributions":[{"author":{"name":"Frank Herbert"}}]}}]}}`))
		case strings.Contains(req.Query, "editions(where: {asin:"):
			_, _ = w.Write([]byte(`{"data":{"editions":[{"isbn_13":"9780441172719","book":{"id":42,"title":"Dune","pages":500,"contributions":[{"author":{"name":"Frank Herbert"}}]}}]}}`))
		default:
			t.Errorf("unexpected query: %s", req.Query)
		}
	})

	res := NewResolver(Config{
		OpenLibraryBase: olSrv.URL,
		GoogleBooksBase: olSrv.URL,
		HardcoverURL:    hcSrv.URL,
		HardcoverToken:  token,
		HTTPClient:      &http.Client{},
	})

	isbnCand, err := res.LookupISBN(context.Background(), "9780441172719")
	if err != nil || isbnCand == nil || isbnCand.PageCount == nil || *isbnCand.PageCount != 412 {
		t.Fatalf("LookupISBN() = (%+v, %v), want PageCount 412", isbnCand, err)
	}
	asinCand, err := res.LookupASIN(context.Background(), "B00123456X")
	if err != nil || asinCand == nil || asinCand.PageCount == nil || *asinCand.PageCount != 500 {
		t.Fatalf("LookupASIN() = (%+v, %v), want PageCount 500", asinCand, err)
	}
}

func TestEnricherHardcoverFallbackPreservesNullPageCount(t *testing.T) {
	t.Parallel()
	const token = "hc-fallback-pagecount-secret"

	cases := []struct {
		name      string
		isbn      string
		asin      string
		title     string
		wantID    int
		wantPos   float64
		realPages int
	}{
		{
			name:      "cross-edition ASIN fallback then ISBN match",
			isbn:      "9780441172719",
			asin:      "B00123456X",
			title:     "Dune",
			wantID:    42,
			wantPos:   1,
			realPages: 412,
		},
		{
			name:      "title and author fallback then ISBN match",
			isbn:      "9780441172726",
			title:     "Dune Messiah",
			wantID:    43,
			wantPos:   2,
			realPages: 256,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			e, store, user, _ := enricherFixture(t, nil)
			var allowISBN atomic.Bool
			var sawFallback atomic.Bool
			srv, _ := newHardcoverTestServer(t, token, func(t *testing.T, w http.ResponseWriter, _ *http.Request, req hcGraphQLReq) {
				w.Header().Set("Content-Type", "application/json")
				replyHardcoverPageCountCase(t, w, req, tc.asin, tc.title, tc.wantID, tc.wantPos, tc.realPages, allowISBN.Load(), &sawFallback)
			})
			e.resolver.cfg.HardcoverURL = srv.URL
			e.resolver.cfg.HardcoverToken = token

			w, err := store.CreateWork(ctx, user, library.CreateWorkInput{
				Title:   tc.title,
				Authors: []string{"Frank Herbert"},
				ISBN:    tc.isbn,
			})
			if err != nil {
				t.Fatal(err)
			}
			if tc.asin != "" {
				w2, err := store.CreateWork(ctx, user, library.CreateWorkInput{
					Title:    tc.title,
					Authors:  []string{"Frank Herbert"},
					ASIN:     tc.asin,
					Format:   "ebook",
					Provider: "kindle",
					Owned:    true,
				})
				if err != nil {
					t.Fatal(err)
				}
				if w2.ID != w.ID || len(w2.Editions) != 2 {
					t.Fatalf("expected ASIN edition attached to work %s with 2 editions, got work %s with %d", w.ID, w2.ID, len(w2.Editions))
				}
			}

			e.RunOnce(context.Background())
			if !sawFallback.Load() {
				t.Fatal("expected Hardcover fallback lookup to run")
			}
			got, err := store.GetWork(ctx, user, w.ID)
			if err != nil {
				t.Fatal(err)
			}
			assertFallbackWorkMetadata(t, got, tc.isbn, tc.wantID, tc.wantPos, nil)

			allowISBN.Store(true)
			if err := store.QueueEnrichment(ctx, user, w.ID); err != nil {
				t.Fatal(err)
			}
			e.RunOnce(context.Background())
			got, err = store.GetWork(ctx, user, w.ID)
			if err != nil {
				t.Fatal(err)
			}
			assertFallbackWorkMetadata(t, got, tc.isbn, tc.wantID, tc.wantPos, &tc.realPages)
		})
	}
}

func replyHardcoverPageCountCase(t *testing.T, w http.ResponseWriter, req hcGraphQLReq, asin, title string, id int, pos float64, realPages int, allowISBN bool, sawFallback *atomic.Bool) {
	t.Helper()
	switch {
	case strings.HasPrefix(req.Query, "query SeriesBibliography"):
		_, _ = w.Write([]byte(`{"data":{"series":[]}}`))
	case strings.Contains(req.Query, "authors(where:"):
		if req.Variables["name"] != "Frank Herbert" {
			t.Errorf("author name = %v, want Frank Herbert", req.Variables["name"])
		}
		_, _ = w.Write([]byte(`{"data":{"authors":[]}}`))
	case strings.Contains(req.Query, "editions(where: {asin:"):
		if asin == "" {
			t.Errorf("unexpected ASIN query for title-only case: %s", req.Query)
		}
		sawFallback.Store(true)
		writeHCJSON(t, w, map[string]any{
			"data": map[string]any{
				"editions": []map[string]any{{"book": hcBookMap(id, title, 500, pos)}},
			},
		})
	case strings.Contains(req.Query, "editions(where: {isbn_13:"):
		if !allowISBN {
			_, _ = w.Write([]byte(`{"data":{"editions":[]}}`))
			return
		}
		writeHCJSON(t, w, map[string]any{
			"data": map[string]any{
				"editions": []map[string]any{{"book": hcBookMap(id, title, realPages, pos)}},
			},
		})
	case strings.Contains(req.Query, "books(where: {title:"):
		if asin != "" {
			t.Errorf("unexpected title query after ASIN hit: %s", req.Query)
		}
		sawFallback.Store(true)
		writeHCJSON(t, w, map[string]any{
			"data": map[string]any{
				"books": []map[string]any{hcBookMap(id, title, 320, pos)},
			},
		})
	default:
		t.Errorf("unexpected query: %s", req.Query)
	}
}

func hcBookMap(id int, title string, pages int, pos float64) map[string]any {
	return map[string]any{
		"id":            id,
		"title":         title,
		"pages":         pages,
		"book_series":   []map[string]any{{"position": pos, "series": map[string]any{"name": "Dune"}}},
		"contributions": []map[string]any{{"author": map[string]any{"name": "Frank Herbert"}}},
	}
}

func writeHCJSON(t *testing.T, w http.ResponseWriter, payload any) {
	t.Helper()
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		t.Errorf("encode hardcover test response: %v", err)
	}
}

func assertFallbackWorkMetadata(t *testing.T, got *library.WorkDetail, isbn string, wantID int, wantPos float64, wantPages *int) {
	t.Helper()
	if got.EnrichmentStatus != "complete" {
		t.Fatalf("EnrichmentStatus = %q, want complete (error=%q)", got.EnrichmentStatus, got.EnrichmentError)
	}
	if got.HardcoverBookID == nil || *got.HardcoverBookID != wantID {
		t.Fatalf("HardcoverBookID = %v, want %d", got.HardcoverBookID, wantID)
	}
	if len(got.Series) != 1 || got.Series[0].Name != "Dune" || got.Series[0].Position == nil || *got.Series[0].Position != wantPos {
		t.Fatalf("Series = %+v, want Dune #%v", got.Series, wantPos)
	}
	for _, ed := range got.Editions {
		if ed.ISBN13 != isbn {
			continue
		}
		if wantPages == nil && ed.PageCount != nil {
			t.Fatalf("ISBN edition %s PageCount = %d, want nil", isbn, *ed.PageCount)
		}
		if wantPages != nil && (ed.PageCount == nil || *ed.PageCount != *wantPages) {
			t.Fatalf("ISBN edition %s PageCount = %v, want %d", isbn, ed.PageCount, *wantPages)
		}
		return
	}
	t.Fatalf("ISBN edition %s not found in %+v", isbn, got.Editions)
}
