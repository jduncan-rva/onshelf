package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/llm"
)

type rateLimitTestEnv struct {
	t      *testing.T
	srv    *testServer
	admin  *http.Cookie
	alice  *http.Cookie
	bob    *http.Cookie
	userID map[string]string
	now    time.Time
}

func newRateLimitTestEnv(t *testing.T) *rateLimitTestEnv {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	authStore := auth.NewStore(conn)
	libStore := library.NewStore(conn, dir)
	embedStore, err := llm.NewFamilyEmbeddingStore(conn, fixtureFamilyID, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	adminUser, err := authStore.SetupAdmin(t.Context(), "admin@example.test", "Admin", "password123")
	if err != nil {
		t.Fatal(err)
	}
	aliceUser, err := authStore.CreateUser(t.Context(), "alice@example.test", "Alice", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	bobUser, err := authStore.CreateUser(t.Context(), "bob@example.test", "Bob", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}

	srv := newTestServer(t, Config{Auth: authStore, Library: libStore, Embeddings: embedStore})
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	e := &rateLimitTestEnv{
		t:   t,
		srv: srv,
		now: now,
		userID: map[string]string{
			"admin": adminUser.ID,
			"alice": aliceUser.ID,
			"bob":   bobUser.ID,
		},
	}
	srv.rateLimits.now = func() time.Time { return e.now }

	e.admin = sessionCookieFor(t, authStore, adminUser.ID)
	e.alice = sessionCookieFor(t, authStore, aliceUser.ID)
	e.bob = sessionCookieFor(t, authStore, bobUser.ID)
	return e
}

type routeSpec struct {
	method      string
	path        string
	contentType string
	body        string
	adminOnly   bool
}

func (e *rateLimitTestEnv) call(rt routeSpec, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(rt.method, rt.path, strings.NewReader(rt.body))
	if rt.contentType != "" {
		req.Header.Set("Content-Type", rt.contentType)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	e.srv.ServeHTTP(rec, req)
	return rec
}

func assertRateLimited(t *testing.T, rec *httptest.ResponseRecorder, policy ratePolicy) {
	t.Helper()
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429: %s", rec.Code, rec.Body.String())
	}
	rawRetry := rec.Header().Get("Retry-After")
	secs, err := strconv.Atoi(rawRetry)
	if err != nil || secs < 1 || secs > int(policy.window/time.Second) {
		t.Fatalf("Retry-After = %q, want integer in [1, %d]", rawRetry, int(policy.window/time.Second))
	}
	var payload map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode 429 body %q: %v", rec.Body.String(), err)
	}
	if payload["error"] != policy.message {
		t.Fatalf("429 error = %q, want %q", payload["error"], policy.message)
	}
}

func TestEndpointRateLimitsAllRoutes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		class  rateClass
		routes []routeSpec
	}{
		{
			name:  "imports",
			class: rateClassImport,
			routes: []routeSpec{
				{http.MethodPost, "/api/v1/import/storygraph", "text/csv", "Title,Authors\n", false},
				{http.MethodPost, "/api/v1/import/goodreads", "text/csv", "Title,Author,Exclusive Shelf\n", false},
				{http.MethodPost, "/api/v1/import/isbns", "text/plain", "", false},
			},
		},
		{
			name:  "metadata",
			class: rateClassMetadata,
			routes: []routeSpec{
				{http.MethodGet, "/api/v1/lookup?q=dune", "", "", false},
				{http.MethodPost, "/api/v1/works/missing/enrich", "", "", false},
				{http.MethodPost, "/api/v1/authors/missing/enrich", "", "", false},
				{http.MethodPost, "/api/v1/series/missing/enrich", "", "", false},
			},
		},
		{
			name:  "discover",
			class: rateClassDiscover,
			routes: []routeSpec{
				{http.MethodPost, "/api/v1/discover/refresh", "", "", false},
			},
		},
		{
			name:  "llm",
			class: rateClassLLM,
			routes: []routeSpec{
				{http.MethodPost, "/api/v1/works/missing/impression/extract", "", "", false},
				{http.MethodPost, "/api/v1/impression-extractions/backfill", "", "", false},
				{http.MethodPost, "/api/v1/works/missing/tags/index", "", "", false},
				{http.MethodPost, "/api/v1/works/tags/backfill", "", "", false},
				{http.MethodPost, "/api/v1/household/embeddings/backfill", "", "", true},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newRateLimitTestEnv(t)
			policy := ratePolicies[tc.class]
			if policy.householdLimit <= policy.userLimit {
				t.Fatalf("householdLimit=%d must exceed userLimit=%d", policy.householdLimit, policy.userLimit)
			}

			// Auth and admin checks run before rate limiting and consume no budget.
			for _, rt := range tc.routes {
				if rec := e.call(rt, nil); rec.Code != http.StatusUnauthorized {
					t.Fatalf("unauthenticated %s %s = %d, want 401", rt.method, rt.path, rec.Code)
				}
				if rt.adminOnly {
					if rec := e.call(rt, e.alice); rec.Code != http.StatusForbidden {
						t.Fatalf("non-admin %s %s = %d, want 403", rt.method, rt.path, rec.Code)
					}
				}
			}
			if got := e.srv.rateLimits.buckets[tc.class].household.count; got != 0 {
				t.Fatalf("unauthorized calls consumed household count = %d, want 0", got)
			}

			// Consume admin's full per-user quota cycling across every route in the class.
			for i := range policy.userLimit {
				rt := tc.routes[i%len(tc.routes)]
				if rec := e.call(rt, e.admin); rec.Code == http.StatusTooManyRequests {
					t.Fatalf("request %d/%d on %s %s unexpectedly throttled: %s", i+1, policy.userLimit, rt.method, rt.path, rec.Body.String())
				}
			}
			// Rejected per-user requests return 429 and do not burn the household bucket.
			for _, rt := range tc.routes {
				assertRateLimited(t, e.call(rt, e.admin), policy)
			}
			if got := e.srv.rateLimits.buckets[tc.class].household.count; got != policy.userLimit {
				t.Fatalf("household count after rejected user requests = %d, want %d", got, policy.userLimit)
			}

			// Another user below the household cap stays unblocked until household fills.
			userRoute := tc.routes[0]
			remaining := policy.householdLimit - policy.userLimit
			secondCookie, secondID := e.alice, e.userID["alice"]
			secondUsed := 0
			for i := range remaining {
				if secondUsed == policy.userLimit {
					secondCookie, secondID = e.bob, e.userID["bob"]
					secondUsed = 0
				}
				if rec := e.call(userRoute, secondCookie); rec.Code == http.StatusTooManyRequests {
					t.Fatalf("other user request %d/%d unexpectedly throttled: %s", i+1, remaining, rec.Body.String())
				}
				secondUsed++
			}
			// Once the household cap is reached, even a fresh user is rejected without
			// consuming their own per-user bucket.
			freshUserID := "fresh-user"
			beforeFresh := e.srv.rateLimits.buckets[tc.class].users[freshUserID].count
			if wait := e.srv.rateLimits.allow(tc.class, freshUserID); wait <= 0 {
				t.Fatalf("expected fresh user to be blocked by household cap")
			}
			if afterFresh := e.srv.rateLimits.buckets[tc.class].users[freshUserID].count; afterFresh != beforeFresh {
				t.Fatalf("household rejection consumed fresh user count: %d -> %d", beforeFresh, afterFresh)
			}
			assertRateLimited(t, e.call(userRoute, e.admin), policy)

			// Verify secondID was indeed tracked before expiry, and everything recovers after window elapses.
			if _, ok := e.srv.rateLimits.buckets[tc.class].users[secondID]; !ok {
				t.Fatalf("expected user %s to be tracked", secondID)
			}
			e.now = e.now.Add(policy.window)
			if rec := e.call(userRoute, e.admin); rec.Code == http.StatusTooManyRequests {
				t.Fatalf("request after window elapsed = 429: %s", rec.Body.String())
			}
		})
	}
}

func TestEndpointLimiterBoundsAndIsolation(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	policy := ratePolicy{window: time.Minute, userLimit: 2, householdLimit: 1000, message: "limited"}
	b := newClassBucket(policy, 3)

	// Fill capacity with staggered reset times: u1 expires earliest.
	b.allow("u1", now)
	b.allow("u2", now.Add(10*time.Second))
	b.allow("u3", now.Add(20*time.Second))

	// At capacity with all entries live: oldest-reset (u1) is evicted, household preserved.
	b.allow("u4", now.Add(30*time.Second))
	if len(b.users) != 3 {
		t.Fatalf("len(users) = %d, want 3", len(b.users))
	}
	if _, ok := b.users["u1"]; ok {
		t.Fatalf("expected oldest-reset user u1 to be evicted")
	}
	if b.household.count != 4 {
		t.Fatalf("household count = %d, want 4", b.household.count)
	}

	// Advance past u2's expiry (not u3 or u4): expired u2 is pruned instead of live u3.
	b.allow("u5", now.Add(75*time.Second))
	if _, ok := b.users["u2"]; ok {
		t.Fatalf("expected expired user u2 to be pruned")
	}
	if _, ok := b.users["u3"]; !ok {
		t.Fatalf("expected live user u3 to survive pruning")
	}

	// Separate Server instances do not share limiter state.
	s1 := newTestServer(t, Config{})
	s2 := newTestServer(t, Config{})
	s1.rateLimits.now = func() time.Time { return now }
	s2.rateLimits.now = func() time.Time { return now }
	for range ratePolicies[rateClassDiscover].userLimit {
		if wait := s1.rateLimits.allow(rateClassDiscover, "same-user"); wait != 0 {
			t.Fatalf("s1 unexpectedly throttled before limit: %v", wait)
		}
	}
	if wait := s1.rateLimits.allow(rateClassDiscover, "same-user"); wait <= 0 {
		t.Fatalf("s1 did not throttle after reaching limit")
	}
	if wait := s2.rateLimits.allow(rateClassDiscover, "same-user"); wait != 0 {
		t.Fatalf("s2 affected by s1 limiter state: wait=%v", wait)
	}
}

// burst runs n calls concurrently released together and returns the admitted
// (non-429) and rejected (429) counts.
func burst(n int, call func() int) (admitted, limited int) {
	var wg sync.WaitGroup
	start := make(chan struct{})
	codes := make([]int, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			codes[i] = call()
		}()
	}
	close(start)
	wg.Wait()
	for _, c := range codes {
		if c == http.StatusTooManyRequests {
			limited++
		} else {
			admitted++
		}
	}
	return admitted, limited
}

func TestRateLimitConcurrentUserBudget(t *testing.T) {
	t.Parallel()
	e := newRateLimitTestEnv(t)
	class := rateClassDiscover
	policy := ratePolicies[class]
	rt := routeSpec{method: http.MethodPost, path: "/api/v1/discover/refresh"}

	const remaining, extra = 2, 10
	for range policy.userLimit - remaining {
		if rec := e.call(rt, e.alice); rec.Code == http.StatusTooManyRequests {
			t.Fatalf("setup throttled: %s", rec.Body.String())
		}
	}
	admitted, limited := burst(remaining+extra, func() int { return e.call(rt, e.alice).Code })
	if admitted != remaining || limited != extra {
		t.Fatalf("admitted=%d limited=%d, want %d/%d", admitted, limited, remaining, extra)
	}
	b := &e.srv.rateLimits.buckets[class]
	if got := b.users[e.userID["alice"]].count; got != policy.userLimit {
		t.Fatalf("user count = %d, want %d", got, policy.userLimit)
	}
	if b.household.count != policy.userLimit {
		t.Fatalf("household count = %d, want %d", b.household.count, policy.userLimit)
	}
}

func TestRateLimitConcurrentHouseholdBudget(t *testing.T) {
	t.Parallel()
	e := newRateLimitTestEnv(t)
	class := rateClassDiscover
	policy := ratePolicies[class]
	rt := routeSpec{method: http.MethodPost, path: "/api/v1/discover/refresh"}

	// alice and bob exhaust their own budgets; admin uses 2, leaving 1 household slot.
	for _, c := range []*http.Cookie{e.alice, e.bob} {
		for range policy.userLimit {
			if rec := e.call(rt, c); rec.Code == http.StatusTooManyRequests {
				t.Fatalf("setup throttled: %s", rec.Body.String())
			}
		}
	}
	adminUsed := policy.householdLimit - 2*policy.userLimit - 1
	for range adminUsed {
		if rec := e.call(rt, e.admin); rec.Code == http.StatusTooManyRequests {
			t.Fatalf("setup throttled: %s", rec.Body.String())
		}
	}
	const extra = 9
	admitted, limited := burst(1+extra, func() int { return e.call(rt, e.admin).Code })
	if admitted != 1 || limited != extra {
		t.Fatalf("admitted=%d limited=%d, want 1/%d", admitted, limited, extra)
	}
	b := &e.srv.rateLimits.buckets[class]
	if b.household.count != policy.householdLimit {
		t.Fatalf("household count = %d, want %d", b.household.count, policy.householdLimit)
	}
	if got := b.users[e.userID["admin"]].count; got != adminUsed+1 {
		t.Fatalf("admin count = %d, want %d (rejections must not charge)", got, adminUsed+1)
	}
}

func TestEndpointLimiterConcurrentContention(t *testing.T) {
	t.Parallel()
	l := newEndpointLimiter()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	l.now = func() time.Time { return now }
	class := rateClassMetadata
	policy := ratePolicies[class]

	// Users contend on the household budget: each could use userLimit alone, but
	// together they may admit exactly householdLimit.
	users := []string{"u1", "u2", "u3"}
	if len(users)*policy.userLimit <= policy.householdLimit {
		t.Fatal("test needs combined user budgets above household budget")
	}
	perUser := policy.userLimit + 10
	admittedBy := make([]int, len(users))
	var mu sync.Mutex
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i, u := range users {
		for range perUser {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if l.allow(class, u) == 0 {
					mu.Lock()
					admittedBy[i]++
					mu.Unlock()
				}
			}()
		}
	}
	close(start)
	wg.Wait()

	total := 0
	b := l.buckets[class]
	for i, u := range users {
		if admittedBy[i] > policy.userLimit {
			t.Fatalf("%s admitted %d > userLimit %d", u, admittedBy[i], policy.userLimit)
		}
		if got := b.users[u].count; got != admittedBy[i] {
			t.Fatalf("%s charged %d, admitted %d", u, got, admittedBy[i])
		}
		total += admittedBy[i]
	}
	if total != policy.householdLimit || b.household.count != policy.householdLimit {
		t.Fatalf("admitted=%d household=%d, want %d", total, b.household.count, policy.householdLimit)
	}
}

func openAPIBlock(spec, header string) string {
	idx := strings.Index(spec, "\n"+header+"\n")
	if idx < 0 {
		return ""
	}
	indent := len(header) - len(strings.TrimLeft(header, " "))
	rest := spec[idx+1+len(header)+1:]
	lines := strings.Split(rest, "\n")
	for i, line := range lines {
		if line != "" && len(line)-len(strings.TrimLeft(line, " ")) <= indent {
			return strings.Join(lines[:i], "\n")
		}
	}
	return rest
}

func TestOpenAPIDocumentsEndpointRateLimits(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatalf("read openapi.yaml: %v", err)
	}
	spec := string(raw)

	for _, name := range []string{"ImportRateLimited", "MetadataRateLimited", "DiscoverRateLimited", "LLMRateLimited"} {
		block := openAPIBlock(spec, "    "+name+":")
		if block == "" {
			t.Fatalf("openapi.yaml missing response component %s", name)
		}
		if !strings.Contains(block, "Retry-After:") || !strings.Contains(block, "#/components/schemas/ErrorResponse") {
			t.Fatalf("response component %s missing Retry-After or ErrorResponse", name)
		}
		if name == "ImportRateLimited" && !strings.Contains(block, "concurrent imports") {
			t.Fatalf("ImportRateLimited missing concurrent import documentation")
		}
	}

	for _, tc := range []struct {
		path string
		ref  string
	}{
		{"  /import/storygraph:", "ImportRateLimited"},
		{"  /import/goodreads:", "ImportRateLimited"},
		{"  /import/isbns:", "ImportRateLimited"},
		{"  /lookup:", "MetadataRateLimited"},
		{"  /works/{id}/enrich:", "MetadataRateLimited"},
		{"  /authors/{id}/enrich:", "MetadataRateLimited"},
		{"  /series/{id}/enrich:", "MetadataRateLimited"},
		{"  /discover/refresh:", "DiscoverRateLimited"},
		{"  /works/{id}/impression/extract:", "LLMRateLimited"},
		{"  /impression-extractions/backfill:", "LLMRateLimited"},
		{"  /works/{id}/tags/index:", "LLMRateLimited"},
		{"  /works/tags/backfill:", "LLMRateLimited"},
		{"  /household/embeddings/backfill:", "LLMRateLimited"},
	} {
		rest := openAPIBlock(spec, tc.path)
		if rest == "" {
			t.Fatalf("openapi.yaml missing path %s", tc.path)
		}
		want := `"429": { $ref: "#/components/responses/` + tc.ref + `" }`
		if !strings.Contains(rest, want) {
			t.Fatalf("path %s missing %s", strings.TrimSpace(tc.path), want)
		}
	}
}
