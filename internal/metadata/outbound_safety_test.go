package metadata

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type hitLog struct {
	mu    sync.Mutex
	paths []string
}

func (h *hitLog) add(p string) { h.mu.Lock(); h.paths = append(h.paths, p); h.mu.Unlock() }
func (h *hitLog) all() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.paths...)
}

func TestMalformedKeysNeverReachUpstream(t *testing.T) {
	t.Parallel()
	hits := &hitLog{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.add(r.URL.RequestURI())
		switch r.URL.Path {
		case "/isbn/9780441172719.json":
			fmt.Fprint(w, `{"title":"T","works":[{"key":"/works/../../evil"}],"authors":[{"key":"@host/x"},{"key":"/authors/../x"},{"key":"OL1A"},{"key":"https://evil/authors/OL2A"}]}`)
		case "/authors/OL1A.json":
			fmt.Fprint(w, `{"name":"Bare Key"}`)
		case "/authors/OL9A.json":
			fmt.Fprint(w, `{"name":"Prof","remote_ids":{"wikidata":"Q1/../x"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	res := NewResolver(Config{OpenLibraryBase: srv.URL, WikidataBase: srv.URL, WikipediaBase: srv.URL, HTTPClient: &http.Client{}})
	cand, err := res.LookupISBN(context.Background(), "9780441172719")
	if err != nil || cand == nil {
		t.Fatalf("LookupISBN = %v, %v", cand, err)
	}
	if len(cand.Authors) != 1 || cand.Authors[0] != "Bare Key" || cand.OpenLibraryWorkKey != "" {
		t.Fatalf("unexpected candidate %+v", cand)
	}
	if _, err := res.LookupAuthor(context.Background(), "", "OL9A"); err != nil {
		t.Fatal(err)
	}
	for _, p := range hits.all() {
		if strings.Contains(p, "..") || strings.Contains(p, "@") || strings.Contains(p, "evil") || strings.Contains(p, "wbgetentities") {
			t.Fatalf("malformed key reached upstream: %s", p)
		}
	}
	for _, in := range []string{"@h/OL1A", "OL1A/../x", "OLxA", "/authors/OL1A/extra", ""} {
		if got := normalizeOLAuthorKey(in); got != "" {
			t.Errorf("normalizeOLAuthorKey(%q) = %q", in, got)
		}
	}
	if normalizeOLAuthorKey("/authors/OL123A") != "OL123A" || normalizeOLAuthorKey("OL123A") != "OL123A" {
		t.Fatal("valid author keys rejected")
	}
}

func TestWikipediaDotSlugsRejected(t *testing.T) {
	t.Parallel()
	hits := &hitLog{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.add(r.URL.Path); http.NotFound(w, r) }))
	defer srv.Close()
	res := NewResolver(Config{WikipediaBase: srv.URL, HTTPClient: &http.Client{}})
	for _, s := range []string{".", ".."} {
		if c, err := res.lookupWikipediaSummary(context.Background(), s); c != nil || err != nil {
			t.Fatalf("slug %q = %v, %v", s, c, err)
		}
	}
	if len(hits.all()) != 0 {
		t.Fatalf("dot slug reached upstream: %v", hits.all())
	}
}

func TestAuthorFanOutCapped(t *testing.T) {
	t.Parallel()
	hits := &hitLog{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/authors/") {
			hits.add(r.URL.Path)
			fmt.Fprint(w, `{"name":"A"}`)
			return
		}
		var keys []string
		for i := 1; i <= 20; i++ {
			keys = append(keys, fmt.Sprintf(`{"key":"/authors/OL%dA"}`, i))
		}
		fmt.Fprintf(w, `{"title":"T","authors":[%s]}`, strings.Join(keys, ","))
	}))
	defer srv.Close()
	res := NewResolver(Config{OpenLibraryBase: srv.URL, HTTPClient: &http.Client{}})
	if _, err := res.lookupOpenLibraryISBN(context.Background(), "9780441172719", "", "9780441172719"); err != nil {
		t.Fatal(err)
	}
	if n := len(hits.all()); n != maxAuthorKeys {
		t.Fatalf("author fetches = %d, want %d", n, maxAuthorKeys)
	}
}

func TestRedirectPolicy(t *testing.T) {
	t.Parallel()
	var leaked sync.Map
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked.Store("hit", r.URL.String()+"|"+r.Header.Get("Authorization"))
		fmt.Fprint(w, `{}`)
	}))
	defer evil.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/isbn/9780441172719.json":
			http.Redirect(w, r, "/books/OL1M.json", http.StatusFound)
		case "/books/OL1M.json":
			fmt.Fprint(w, `{"title":"Followed"}`)
		case "/isbn/9780306406157.json":
			http.Redirect(w, r, evil.URL+"/x", http.StatusFound)
		default:
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		}
	}))
	defer srv.Close()
	res := NewResolver(Config{OpenLibraryBase: srv.URL, GoogleBooksBase: srv.URL, GoogleBooksKey: "gb-secret", HardcoverURL: srv.URL + "/graphql", HardcoverToken: "hc-secret", HTTPClient: &http.Client{}})

	cand, err := res.lookupOpenLibraryISBN(context.Background(), "9780441172719", "", "9780441172719")
	if err != nil || cand.Title != "Followed" {
		t.Fatalf("same-host redirect not followed: %v %v", cand, err)
	}
	if _, err := res.lookupOpenLibraryISBN(context.Background(), "9780306406157", "", ""); err == nil {
		t.Fatal("cross-host redirect followed")
	}
	if _, err := res.lookupGoogleBooksISBN(context.Background(), "9780441172719", "", ""); err == nil {
		t.Fatal("google books redirect followed")
	}
	if _, err := res.lookupHardcoverISBN(context.Background(), "9780441172719"); err == nil {
		t.Fatal("hardcover redirect followed")
	}
	if v, ok := leaked.Load("hit"); ok {
		t.Fatalf("redirect target contacted: %v", v)
	}
}

func TestDefaultClientRefusesLoopback(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) }))
	defer srv.Close()
	res := NewResolver(Config{OpenLibraryBase: srv.URL})
	if _, err := res.Search(context.Background(), "dune"); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("default client dialed loopback: %v", err)
	}
}

func TestErrorsNeverLeakCredentials(t *testing.T) {
	t.Parallel()
	const key, token = "gb+secret/key&1", "hc-tok/en+2"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/books/v1/volumes":
			http.Redirect(w, r, r.URL.String()+"x", http.StatusFound)
		case "/graphql":
			fmt.Fprintf(w, `{"errors":[{"message":"bad %s"}]}`, token)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	res := NewResolver(Config{OpenLibraryBase: srv.URL, GoogleBooksBase: srv.URL, GoogleBooksKey: key, HardcoverURL: srv.URL + "/graphql", HardcoverToken: token, HTTPClient: &http.Client{}})
	_, err := res.LookupISBN(context.Background(), "9780441172719")
	if err == nil {
		t.Fatal("expected error")
	}
	for e := error(err); e != nil; e = errors.Unwrap(e) {
		for _, s := range []string{key, token, "gb%2Bsecret", "hc-tok%2Fen"} {
			if strings.Contains(e.Error(), s) {
				t.Fatalf("credential %q leaked in %q", s, e.Error())
			}
		}
	}
}

func TestLookupASINRedirectAndCredentialSafety(t *testing.T) {
	t.Parallel()
	const gbKey, hcToken = "gb+asin/key&1", "hc-asin/tok+2"
	var leaked sync.Map
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked.Store("hit", r.URL.String()+"|"+r.Header.Get("Authorization"))
		fmt.Fprint(w, `{}`)
	}))
	defer evil.Close()

	var googleHits sync.Map
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search.json":
			http.Redirect(w, r, evil.URL+"/x", http.StatusFound)
		case "/graphql":
			http.Redirect(w, r, evil.URL+"/hc", http.StatusFound)
		case "/books/v1/volumes":
			googleHits.Store("hit", true)
			http.Error(w, "unexpected", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	res := NewResolver(Config{
		OpenLibraryBase: srv.URL,
		GoogleBooksBase: srv.URL,
		GoogleBooksKey:  gbKey,
		HardcoverURL:    srv.URL + "/graphql",
		HardcoverToken:  hcToken,
		HTTPClient:      &http.Client{},
	})
	cand, err := res.LookupASIN(context.Background(), "B00B7NPRY8")
	if err == nil || cand != nil {
		t.Fatalf("LookupASIN = (%+v, %v), want error", cand, err)
	}
	if _, ok := leaked.Load("hit"); ok {
		t.Fatal("redirect target contacted")
	}
	if _, ok := googleHits.Load("hit"); ok {
		t.Fatal("Google Books contacted")
	}
	for e := error(err); e != nil; e = errors.Unwrap(e) {
		for _, s := range []string{gbKey, hcToken, "gb%2Basin", "hc-asin%2Ftok"} {
			if strings.Contains(e.Error(), s) {
				t.Fatalf("credential %q leaked in %q", s, e.Error())
			}
		}
	}
}
