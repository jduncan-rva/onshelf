package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
)

func TestQueryRerankerCacheAndFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	var calls atomic.Int32
	var mode atomic.Value // "", "fail", "slow"
	mode.Store("")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var in struct {
			Model     string
			Query     string
			Documents []string
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Model != "qwen3-reranker" || r.URL.Path != "/v1/rerank" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		switch mode.Load() {
		case "fail":
			http.Error(w, `{"error":"upstream secret detail"}`, http.StatusServiceUnavailable)
			return
		case "slow":
			<-r.Context().Done() // the body is read, so client disconnect cancels this
			return
		}
		type result struct {
			Index int     `json:"index"`
			Score float64 `json:"relevance_score"`
		}
		var out struct {
			Results []result `json:"results"`
		}
		// Only the original query text scores ascending; any other query text
		// scores descending, so a cache hit across query variants is visible.
		for i := range in.Documents {
			s := float64(i)
			if in.Query != "Space  Opera" {
				s = -s
			}
			out.Results = append(out.Results, result{i, s})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	store, err := NewFamilyRerankerStore(conn, fixtureFamilyID, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	q := NewCachedQueryReranker(store, "test-family", NewRerankCache())
	now := time.Unix(1000, 0)
	q.cache.now = func() time.Time { return now }
	cands := []library.RerankCandidate{{WorkID: "a", Text: "Title: A"}, {WorkID: "b", Text: "Title: B"}}

	if err := q.CheckRerank(ctx); !errors.Is(err, library.ErrRerankOff) || calls.Load() != 0 {
		t.Fatalf("unsaved probe: err=%v calls=%d", err, calls.Load())
	}
	if _, err := q.Rerank(ctx, "space", cands); !errors.Is(err, library.ErrRerankOff) || calls.Load() != 0 {
		t.Fatalf("unsaved settings: err=%v calls=%d", err, calls.Load())
	}
	const secret = "sk-rerank-secret"
	if _, err := store.Save(ctx, RerankerUpdate{Enabled: true, BaseURL: srv.URL + "/v1", ModelID: "qwen3-reranker", APIKey: ptr(secret)}); err != nil {
		t.Fatal(err)
	}
	if err := q.CheckRerank(ctx); err != nil || calls.Load() != 0 {
		t.Fatalf("enabled probe: err=%v calls=%d", err, calls.Load())
	}
	scores, err := q.Rerank(ctx, "Space  Opera", cands)
	if err != nil || !slices.Equal(scores, []float64{0, 1}) {
		t.Fatalf("rerank = %v, %v", scores, err)
	}
	if s, err := q.Rerank(ctx, "Space  Opera", cands); err != nil || calls.Load() != 1 || !slices.Equal(s, []float64{0, 1}) {
		t.Fatalf("exact repeat should hit the cache: calls=%d scores=%v err=%v", calls.Load(), s, err)
	}
	if s, err := q.Rerank(ctx, "space  opera", cands); err != nil || calls.Load() != 2 || !slices.Equal(s, []float64{0, -1}) {
		t.Fatalf("case-only query change should call the provider: calls=%d scores=%v err=%v", calls.Load(), s, err)
	}
	if s, err := q.Rerank(ctx, "Space opera", cands); err != nil || calls.Load() != 3 || !slices.Equal(s, []float64{0, -1}) {
		t.Fatalf("whitespace-only query change should call the provider: calls=%d scores=%v err=%v", calls.Load(), s, err)
	}
	changed := []library.RerankCandidate{cands[0], {WorkID: "b", Text: "Title: B (revised)"}}
	if _, err := q.Rerank(ctx, "Space  Opera", changed); err != nil || calls.Load() != 4 {
		t.Fatalf("changed passage should miss the cache: calls=%d", calls.Load())
	}
	now = now.Add(rerankCacheTTL)
	if _, err := q.Rerank(ctx, "Space  Opera", cands); err != nil || calls.Load() != 5 {
		t.Fatalf("expired entry should re-call: calls=%d", calls.Load())
	}

	mode.Store("fail")
	if _, err := q.Rerank(ctx, "fresh", cands); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("failure = %v", err)
	}
	mode.Store("slow")
	q.timeout = 50 * time.Millisecond
	if _, err := q.Rerank(ctx, "slow", cands); err == nil || !strings.Contains(err.Error(), "timed out") || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout = %v", err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := q.CheckRerank(cctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled probe = %v", err)
	}
	if _, err := q.Rerank(cctx, "canceled", cands); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled = %v", err)
	}

	foreign, err := NewFamilyRerankerStore(conn, fixtureFamilyID, otherMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := NewCachedQueryReranker(foreign, "test-family", NewRerankCache()).CheckRerank(ctx); !errors.Is(err, ErrRerankerDecrypt) {
		t.Fatalf("decrypt probe = %v, want ErrRerankerDecrypt", err)
	}

	if _, err := store.Save(ctx, RerankerUpdate{Enabled: false, BaseURL: srv.URL + "/v1", ModelID: "qwen3-reranker"}); err != nil {
		t.Fatal(err)
	}
	if err := q.CheckRerank(ctx); !errors.Is(err, library.ErrRerankOff) {
		t.Fatalf("disabled probe = %v", err)
	}
	if _, err := q.Rerank(ctx, "space opera", cands); !errors.Is(err, library.ErrRerankOff) {
		t.Fatalf("disabled = %v", err)
	}
}

func TestQueryRerankerEndpointChangeInvalidatesCache(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, err := db.Open(filepath.Join(t.TempDir(), "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	var failB atomic.Bool
	newSrv := func(reverse bool, fail *atomic.Bool) (*httptest.Server, *atomic.Int32) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if fail != nil && fail.Load() {
				http.Error(w, `{"error":"sk-endpoint-secret"}`, http.StatusServiceUnavailable)
				return
			}
			var in struct{ Documents []string }
			_ = json.NewDecoder(r.Body).Decode(&in)
			var out struct {
				Results []map[string]any `json:"results"`
			}
			for i := range in.Documents {
				s := float64(i)
				if reverse {
					s = -s
				}
				out.Results = append(out.Results, map[string]any{"index": i, "relevance_score": s})
			}
			_ = json.NewEncoder(w).Encode(out)
		}))
		t.Cleanup(srv.Close)
		return srv, &calls
	}
	srvA, callsA := newSrv(false, nil)
	srvB, callsB := newSrv(true, &failB)
	store, err := NewFamilyRerankerStore(conn, fixtureFamilyID, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	q := NewCachedQueryReranker(store, "test-family", NewRerankCache())
	cands := []library.RerankCandidate{{WorkID: "a", Text: "A"}, {WorkID: "b", Text: "B"}}
	save := func(base string) {
		t.Helper()
		if _, err := store.Save(ctx, RerankerUpdate{Enabled: true, BaseURL: base, ModelID: "same-model"}); err != nil {
			t.Fatal(err)
		}
	}
	save(srvA.URL + "/v1")
	for range 2 {
		if s, err := q.Rerank(ctx, "q", cands); err != nil || !slices.Equal(s, []float64{0, 1}) {
			t.Fatalf("endpoint A = %v, %v", s, err)
		}
	}
	if callsA.Load() != 1 {
		t.Fatalf("A calls = %d, want 1", callsA.Load())
	}

	save(srvB.URL + "/v1")
	if s, err := q.Rerank(ctx, "q", cands); err != nil || callsB.Load() != 1 || !slices.Equal(s, []float64{0, -1}) {
		t.Fatalf("endpoint B = %v, %v (calls %d)", s, err, callsB.Load())
	}

	// A warm cache for A must not mask a failing B.
	save(srvA.URL + "/v1")
	if _, err := q.Rerank(ctx, "q", cands); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Rerank(ctx, "q2", cands); err != nil {
		t.Fatal(err)
	}
	failB.Store(true)
	save(srvB.URL + "/v1/")
	if _, err := q.Rerank(ctx, "q2", cands); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("failing B = %v", err)
	}
}

func TestQueryRerankerSharedCacheIsolation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, err := db.Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") == "Bearer fail" {
			http.Error(w, "failure", 503)
			return
		}
		_, _ = w.Write([]byte(`{"results":[{"index":0,"relevance_score":1}]}`))
	}))
	t.Cleanup(srv.Close)
	store, err := NewFamilyRerankerStore(conn, fixtureFamilyID, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	cache := NewRerankCache()
	save := func(key string) {
		t.Helper()
		if _, err := store.Save(ctx, RerankerUpdate{Enabled: true, BaseURL: srv.URL, ModelID: "model", APIKey: &key}); err != nil {
			t.Fatal(err)
		}
	}
	cands := []library.RerankCandidate{{WorkID: "id", Text: "text"}}
	run := func(family string) error {
		_, err := NewCachedQueryReranker(store, family, cache).Rerank(ctx, "q", cands)
		return err
	}
	save("first")
	for _, family := range []string{"a", "a", "b"} {
		if err := run(family); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("family calls = %d", calls.Load())
	}
	save("second")
	if err := run("a"); err != nil || calls.Load() != 3 {
		t.Fatalf("credential change: %v calls %d", err, calls.Load())
	}
	save("fail")
	for range 2 {
		if err := run("a"); err == nil {
			t.Fatal("expected provider failure")
		}
	}
	if calls.Load() != 5 {
		t.Fatalf("failures cached: %d", calls.Load())
	}
}
