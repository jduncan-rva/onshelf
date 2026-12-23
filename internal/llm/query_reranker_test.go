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
		for i := range in.Documents {
			out.Results = append(out.Results, result{i, float64(i)})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	store, err := NewRerankerStore(ctx, conn, dir)
	if err != nil {
		t.Fatal(err)
	}
	q := NewQueryReranker(store)
	now := time.Unix(1000, 0)
	q.now = func() time.Time { return now }
	cands := []library.RerankCandidate{{WorkID: "a", Text: "Title: A"}, {WorkID: "b", Text: "Title: B"}}

	if _, err := q.Rerank(ctx, "space", cands); !errors.Is(err, library.ErrRerankOff) || calls.Load() != 0 {
		t.Fatalf("unsaved settings: err=%v calls=%d", err, calls.Load())
	}
	const secret = "sk-rerank-secret"
	if _, err := store.Save(ctx, RerankerUpdate{Enabled: true, BaseURL: srv.URL + "/v1", ModelID: "qwen3-reranker", APIKey: ptr(secret)}); err != nil {
		t.Fatal(err)
	}
	scores, err := q.Rerank(ctx, "Space  Opera", cands)
	if err != nil || !slices.Equal(scores, []float64{0, 1}) {
		t.Fatalf("rerank = %v, %v", scores, err)
	}
	if _, err := q.Rerank(ctx, " space opera ", cands); err != nil || calls.Load() != 1 {
		t.Fatalf("normalized query should hit the cache: calls=%d err=%v", calls.Load(), err)
	}
	changed := []library.RerankCandidate{cands[0], {WorkID: "b", Text: "Title: B (revised)"}}
	if _, err := q.Rerank(ctx, "space opera", changed); err != nil || calls.Load() != 2 {
		t.Fatalf("changed passage should miss the cache: calls=%d", calls.Load())
	}
	now = now.Add(rerankCacheTTL)
	if _, err := q.Rerank(ctx, "space opera", cands); err != nil || calls.Load() != 3 {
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
	if _, err := q.Rerank(cctx, "canceled", cands); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled = %v", err)
	}

	if _, err := store.Save(ctx, RerankerUpdate{Enabled: false, BaseURL: srv.URL + "/v1", ModelID: "qwen3-reranker"}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Rerank(ctx, "space opera", cands); !errors.Is(err, library.ErrRerankOff) {
		t.Fatalf("disabled = %v", err)
	}
}
