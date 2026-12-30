package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/metadata"
)

// lookupRequest returns an authenticated GET helper returning the HTTP status and decoded JSON body.
func lookupRequest(t *testing.T, resolver *metadata.Resolver) func(path string) (int, map[string]any) {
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
	srv := newTestServer(t, Config{Auth: authStore, Library: library.NewStore(conn, filepath.Join(dir, "covers")), Resolver: resolver})
	return func(path string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s: status %d invalid JSON %q: %v", path, rec.Code, rec.Body.String(), err)
		}
		return rec.Code, out
	}
}

// lookupFixture returns an authenticated GET helper for a server whose resolver talks to upstream.
func lookupFixture(t *testing.T, cfg metadata.Config) func(path string) map[string]any {
	t.Helper()
	cfg.HTTPClient = &http.Client{}
	do := lookupRequest(t, metadata.NewResolver(cfg))
	return func(path string) map[string]any {
		t.Helper()
		code, out := do(path)
		if code != http.StatusOK {
			t.Fatalf("%s: status %d body %v", path, code, out)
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

func TestLookupAndCheckTextCandidatesRESTAndMCP(t *testing.T) {
	t.Parallel()
	var searchStatus atomic.Int32
	searchStatus.Store(http.StatusOK)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search.json" || r.URL.Query().Get("q") != "le guin winter novel" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(int(searchStatus.Load()))
		_, _ = w.Write([]byte(`{"docs":[
			{"key":"/works/lhod","title":"The Left Hand of Darkness","author_name":["Ursula K. Le Guin"],"first_publish_year":1969,"cover_i":42},
			{"key":"/works/kindred","title":"Kindred","author_name":["Octavia E. Butler"]},
			{"key":"/works/disp","title":"The Dispossessed","author_name":["Ursula K. Le Guin"],"isbn":["bogus","9780441013593"],"first_publish_year":1974}
		]}`))
	}))
	t.Cleanup(upstream.Close)
	f := newMCPFixtureWith(t, metadata.NewResolver(metadata.Config{OpenLibraryBase: upstream.URL, GoogleBooksBase: upstream.URL, HTTPClient: &http.Client{}}))
	restCheck := func(key, q string) library.CheckResult {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, f.url+"/api/v1/check?q="+url.QueryEscape(q), nil)
		req.Header.Set("Authorization", "Bearer "+key)
		res, body := f.do(req)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("check %q = %d: %s", q, res.StatusCode, body)
		}
		var out library.CheckResult
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	const q = "le guin winter novel"

	// The member sees the household-owned work but not the admin's private Kindred record.
	rest := restCheck(f.memberKey, q)
	var viaMCP library.CheckResult
	f.ok(f.memberKey, "check_book", map[string]any{"q": q}, &viaMCP)
	if !reflect.DeepEqual(rest, viaMCP) {
		t.Fatalf("REST/MCP drift:\n%+v\n%+v", rest, viaMCP)
	}
	if len(rest.Candidates) != 3 || rest.Candidate == nil || rest.Candidate.Title != "The Left Hand of Darkness" {
		t.Fatalf("candidates: %+v", rest)
	}
	lhod, kindred, disp := rest.Candidates[0], rest.Candidates[1], rest.Candidates[2]
	if lhod.Work == nil || lhod.Work.ID != f.workA || lhod.Verdict != "not_in_library" || lhod.Work.Owned || lhod.Candidate.CoverURL == "" ||
		lhod.Candidate.FirstPublishedYear == nil || *lhod.Candidate.FirstPublishedYear != 1969 || len(lhod.HouseholdActivity) != 1 {
		t.Fatalf("owned candidate: %+v", lhod)
	}
	if rest.Work == nil || rest.Work.ID != f.workA || rest.Verdict != lhod.Verdict || rest.MatchedBy != lhod.MatchedBy {
		t.Fatalf("initial choice: %+v", rest)
	}
	if kindred.Work != nil || kindred.Verdict != "not_in_library" || kindred.MatchedBy != "none" {
		t.Fatalf("invisible candidate leaked: %+v", kindred)
	}
	if disp.Work != nil || disp.Candidate.ISBN13 != "9780441013593" || disp.Candidate.Authors[0] != "Ursula K. Le Guin" {
		t.Fatalf("unowned candidate: %+v", disp)
	}
	// The admin tracks Kindred, so the same candidate resolves for them.
	if admin := restCheck(f.adminKey, q); admin.Candidates[1].Work == nil || admin.Candidates[1].Work.ID != f.workB {
		t.Fatalf("admin kindred candidate: %+v", admin.Candidates[1])
	}
	// Local hits never call upstream; the 404 handler would fail the search otherwise.
	if local := restCheck(f.memberKey, "left hand darkness"); local.MatchedBy != "search" || local.Candidates != nil || local.LookupError != "" {
		t.Fatalf("local hit: %+v", local)
	}

	searchStatus.Store(http.StatusServiceUnavailable)
	if out := restCheck(f.memberKey, q); out.Candidates != nil || !strings.Contains(out.LookupError, "upstream 503") || out.Verdict != "not_in_library" {
		t.Fatalf("outage: %+v", out)
	}

	disabled := newMCPFixture(t)
	var off library.CheckResult
	disabled.ok(disabled.memberKey, "check_book", map[string]any{"q": q}, &off)
	if off.Candidates != nil || off.LookupError != "" || off.Verdict != "not_in_library" {
		t.Fatalf("disabled metadata: %+v", off)
	}
}

func TestLookupValidationAndDisabledResolver(t *testing.T) {
	t.Parallel()
	var upstreamHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		http.Error(w, "unexpected upstream call", http.StatusInternalServerError)
	}))
	t.Cleanup(upstream.Close)

	enabled := lookupRequest(t, metadata.NewResolver(metadata.Config{
		OpenLibraryBase: upstream.URL,
		GoogleBooksBase: upstream.URL,
		HTTPClient:      &http.Client{},
	}))
	for _, path := range []string{"/api/v1/lookup", "/api/v1/lookup?q=", "/api/v1/lookup?q=%20%09%0a"} {
		code, out := enabled(path)
		if code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400 (body=%v)", path, code, out)
		}
		if msg, _ := out["error"].(string); msg == "" {
			t.Fatalf("%s: expected non-empty error field, got %v", path, out)
		}
	}

	cases := []struct {
		name     string
		resolver *metadata.Resolver
	}{
		{name: "nil resolver", resolver: nil},
		{name: "disabled resolver", resolver: metadata.NewResolver(metadata.Config{
			OpenLibraryBase: upstream.URL,
			GoogleBooksBase: upstream.URL,
			Disabled:        true,
			HTTPClient:      &http.Client{},
		})},
	}
	for _, tc := range cases {
		do := lookupRequest(t, tc.resolver)
		code, out := do("/api/v1/lookup?q=dune")
		if code != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200 (body=%v)", tc.name, code, out)
		}
		if enabledVal, ok := out["enrichment_enabled"].(bool); !ok || enabledVal {
			t.Fatalf("%s: enrichment_enabled = %#v, want false", tc.name, out["enrichment_enabled"])
		}
		cands, ok := out["candidates"].([]any)
		if !ok || len(cands) != 0 {
			t.Fatalf("%s: candidates = %#v, want empty array", tc.name, out["candidates"])
		}
	}
	if hits := upstreamHits.Load(); hits != 0 {
		t.Fatalf("upstream received %d requests, want 0", hits)
	}
}

func TestLookupTextSearchSuccessAndOutage(t *testing.T) {
	t.Parallel()
	const gbKey, hcToken = "gb-secret-key", "hc-secret-token"
	var searchStatus atomic.Int32
	searchStatus.Store(http.StatusOK)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/search.json" || r.URL.Query().Get("q") != "dune" {
			http.NotFound(w, r)
			return
		}
		status := int(searchStatus.Load())
		w.WriteHeader(status)
		if status != http.StatusOK {
			_, _ = w.Write([]byte(`{"error":"upstream failed ` + gbKey + ` ` + hcToken + `"}`))
			return
		}
		_, _ = w.Write([]byte(`{"docs":[
			{"key":"/works/OL1W","title":"Dune","author_name":["Frank Herbert"],"first_publish_year":1965,"isbn":["9780441172719"],"cover_i":101},
			{"key":"/works/OL2W","title":"Dune Messiah","author_name":["Frank Herbert"],"first_publish_year":1969}
		]}`))
	}))
	t.Cleanup(upstream.Close)

	get := lookupFixture(t, metadata.Config{
		OpenLibraryBase: upstream.URL,
		GoogleBooksBase: upstream.URL,
		GoogleBooksKey:  gbKey,
		HardcoverURL:    upstream.URL + "/graphql",
		HardcoverToken:  hcToken,
	})

	out := get("/api/v1/lookup?q=dune")
	if out["error"] != nil {
		t.Fatalf("success lookup error = %v", out["error"])
	}
	cands, ok := out["candidates"].([]any)
	if !ok || len(cands) != 2 {
		t.Fatalf("success lookup candidates = %#v, want 2 items", out["candidates"])
	}
	first := cands[0].(map[string]any)
	if first["title"] != "Dune" || first["isbn13"] != "9780441172719" || first["openlibrary_work_key"] != "/works/OL1W" || first["source"] != "openlibrary" {
		t.Fatalf("unexpected first candidate: %v", first)
	}
	second := cands[1].(map[string]any)
	if second["title"] != "Dune Messiah" || second["openlibrary_work_key"] != "/works/OL2W" {
		t.Fatalf("unexpected second candidate: %v", second)
	}

	searchStatus.Store(http.StatusServiceUnavailable)
	out = get("/api/v1/lookup?q=dune")
	cands, ok = out["candidates"].([]any)
	if !ok || len(cands) != 0 {
		t.Fatalf("outage lookup candidates = %#v, want empty array", out["candidates"])
	}
	if msg, _ := out["error"].(string); !strings.Contains(msg, "upstream 503") {
		t.Fatalf("outage lookup error = %v, want upstream 503", out)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), gbKey) || strings.Contains(string(raw), hcToken) {
		t.Fatalf("outage response leaks credentials: %s", raw)
	}
}

func TestLookupKindleASINLinksAndShortLinks(t *testing.T) {
	t.Parallel()
	const hcToken = "hc-secret-token"
	var upstreamHits atomic.Int32
	var olMode atomic.Int32 // 0=miss, 1=hit, 2=outage
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/search.json":
			q := r.URL.Query().Get("q")
			if q == "id_amazon:B00B7NPRY8" {
				switch olMode.Load() {
				case 1:
					_, _ = w.Write([]byte(`{"docs":[{"key":"/works/OL1W","title":"Dune","author_name":["Frank Herbert"],"first_publish_year":1965}]}`))
				case 2:
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`{"error":"down ` + hcToken + `"}`))
				default:
					_, _ = w.Write([]byte(`{"docs":[]}`))
				}
				return
			}
			if q == "Dune Frank Herbert" || q == "Dune" {
				_, _ = w.Write([]byte(`{"docs":[
					{"key":"/works/OL1W","title":"Dune","author_name":["Frank Herbert"],"first_publish_year":1965},
					{"key":"/works/OL2W","title":"Dune Messiah","author_name":["Frank Herbert"],"first_publish_year":1969}
				]}`))
				return
			}
			_, _ = w.Write([]byte(`{"docs":[]}`))
		case "/isbn/9780441172719.json":
			_, _ = w.Write([]byte(`{"title":"Dune"}`))
		case "/books/v1/volumes":
			t.Errorf("unexpected Google Books request: %s", r.URL.String())
			http.Error(w, "unexpected google books call", http.StatusInternalServerError)
		case "/graphql":
			_, _ = w.Write([]byte(`{"data":{"editions":[]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(upstream.Close)

	get := lookupFixture(t, metadata.Config{
		OpenLibraryBase: upstream.URL,
		GoogleBooksBase: upstream.URL,
		HardcoverURL:    upstream.URL + "/graphql",
		HardcoverToken:  hcToken,
	})

	// Bare short link returns HTTP 200, empty candidates, input_kind short_link, notice, zero upstream calls.
	out := get("/api/v1/lookup?q=" + url.QueryEscape("https://a.co/d/abc123"))
	if out["input_kind"] != library.LookupKindShortLink || out["notice"] != library.ShortLinkNotice {
		t.Fatalf("short link lookup = %v", out)
	}
	if cands, ok := out["candidates"].([]any); !ok || len(cands) != 0 {
		t.Fatalf("short link candidates = %#v, want empty array", out["candidates"])
	}
	if hits := upstreamHits.Load(); hits != 0 {
		t.Fatalf("short link hit upstream %d times, want 0", hits)
	}

	// Disabled enrichment also returns zero outbound calls, short link keeps its notice,
	// and ASIN/link preserves input_kind + asin alongside enrichment_enabled: false.
	disabled := lookupRequest(t, metadata.NewResolver(metadata.Config{
		OpenLibraryBase: upstream.URL,
		GoogleBooksBase: upstream.URL,
		Disabled:        true,
		HTTPClient:      &http.Client{},
	}))
	if code, body := disabled("/api/v1/lookup?q=" + url.QueryEscape("https://a.co/d/abc123")); code != http.StatusOK || body["input_kind"] != library.LookupKindShortLink || body["notice"] != library.ShortLinkNotice {
		t.Fatalf("disabled short link = %d %v", code, body)
	}
	if code, body := disabled("/api/v1/lookup?q=" + url.QueryEscape("https://www.amazon.com/Dune-Frank-Herbert/dp/B00B7NPRY8")); code != http.StatusOK ||
		body["enrichment_enabled"] != false || body["input_kind"] != library.LookupKindKindleLink || body["asin"] != "B00B7NPRY8" {
		t.Fatalf("disabled kindle link = %d %v", code, body)
	}
	if hits := upstreamHits.Load(); hits != 0 {
		t.Fatalf("disabled lookup hit upstream %d times, want 0", hits)
	}

	// Direct ASIN hit via LookupASIN carries asin onto candidate and top-level fields.
	olMode.Store(1)
	out = get("/api/v1/lookup?q=b00b7npry8")
	if out["input_kind"] != library.LookupKindASIN || out["asin"] != "B00B7NPRY8" || out["error"] != nil {
		t.Fatalf("asin hit lookup = %v", out)
	}
	cands := out["candidates"].([]any)
	if len(cands) != 1 || cands[0].(map[string]any)["asin"] != "B00B7NPRY8" {
		t.Fatalf("asin hit candidates = %#v", cands)
	}

	// Upstream ASIN miss on Amazon product URL falls back to cleaned title slug and carries ASIN onto every candidate.
	olMode.Store(0)
	out = get("/api/v1/lookup?q=" + url.QueryEscape("https://www.amazon.com/Dune-Frank-Herbert/dp/B00B7NPRY8"))
	if out["input_kind"] != library.LookupKindKindleLink || out["asin"] != "B00B7NPRY8" || out["error"] != nil {
		t.Fatalf("asin slug fallback lookup = %v", out)
	}
	cands = out["candidates"].([]any)
	if len(cands) != 2 {
		t.Fatalf("asin slug fallback candidates = %#v, want 2", cands)
	}
	for i, c := range cands {
		if c.(map[string]any)["asin"] != "B00B7NPRY8" {
			t.Fatalf("candidate[%d] missing extracted ASIN: %#v", i, c)
		}
	}

	// Bare ASIN miss returns empty candidates, input_kind asin, and preserves asin.
	out = get("/api/v1/lookup?q=B00B7NPRY8")
	if out["input_kind"] != library.LookupKindASIN || out["asin"] != "B00B7NPRY8" || out["error"] != nil {
		t.Fatalf("bare asin miss = %v", out)
	}
	if cands, ok := out["candidates"].([]any); !ok || len(cands) != 0 {
		t.Fatalf("bare asin miss candidates = %#v, want empty array", out["candidates"])
	}

	// Upstream ASIN outage surfaces redacted error with empty candidates and preserved asin/input_kind.
	olMode.Store(2)
	out = get("/api/v1/lookup?q=B00B7NPRY8")
	if msg, _ := out["error"].(string); !strings.Contains(msg, "upstream 503") || strings.Contains(msg, hcToken) {
		t.Fatalf("asin outage error = %v", out)
	}
	if out["input_kind"] != library.LookupKindASIN || out["asin"] != "B00B7NPRY8" {
		t.Fatalf("asin outage metadata = %v", out)
	}

	// Kindle share snippet with short link strips wrapper + URL and searches cleaned title.
	out = get("/api/v1/lookup?q=" + url.QueryEscape("Check out this book on Kindle: Dune https://a.co/d/abc123"))
	if out["input_kind"] != library.LookupKindKindleShare || out["error"] != nil {
		t.Fatalf("kindle share lookup = %v", out)
	}
	if cands, ok := out["candidates"].([]any); !ok || len(cands) != 2 {
		t.Fatalf("kindle share candidates = %#v, want 2", cands)
	}

	// Amazon URL with ISBN-10 routes to LookupISBN using normalized ISBN-13.
	out = get("/api/v1/lookup?q=" + url.QueryEscape("https://www.amazon.com/Dune/dp/0441172717"))
	if out["input_kind"] != library.LookupKindISBN || out["error"] != nil {
		t.Fatalf("amazon isbn url lookup = %v", out)
	}
	if cands, ok := out["candidates"].([]any); !ok || len(cands) != 1 {
		t.Fatalf("amazon isbn url candidates = %#v, want 1", cands)
	}

	// OpenAPI contract parity checks for /check, /lookup, CheckResult, CheckCandidate, OfflineWork.asins.
	specBytes, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatalf("read openapi.yaml: %v", err)
	}
	spec := string(specBytes)
	for _, want := range []string{
		"required: [id, title, authors, series, owned_copies, owned_formats, user_status, isbn10s, isbn13s, asins, verdict, headline, content_warnings, content_warning_status]",
		"enum: [isbn, asin, kindle_link, kindle_share, short_link, text]",
		"input_notice:",
		"enrichment_enabled:",
		"notice:",
		"asin:",
	} {
		if !strings.Contains(spec, want) {
			t.Errorf("openapi.yaml missing %q", want)
		}
	}
}
