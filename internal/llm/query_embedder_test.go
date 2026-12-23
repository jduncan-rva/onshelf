package llm

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
)

func TestQueryEmbedderCacheAndFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	var calls atomic.Int32
	var fail atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if fail.Load() {
			http.Error(w, `{"error":"upstream secret detail"}`, http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[3,4]}]}`))
	}))
	t.Cleanup(srv.Close)
	store, err := NewEmbeddingStore(ctx, conn, dir)
	if err != nil {
		t.Fatal(err)
	}
	q := NewQueryEmbedder(store)

	if _, _, err := q.EmbedQuery(ctx, "space"); !errors.Is(err, library.ErrSemanticSearchOff) || calls.Load() != 0 {
		t.Fatalf("unsaved settings: err=%v calls=%d", err, calls.Load())
	}
	save := func(model string) {
		t.Helper()
		if _, err := store.Save(ctx, EmbeddingUpdate{Enabled: true, BaseURL: srv.URL + "/v1", ModelID: model}); err != nil {
			t.Fatal(err)
		}
	}
	save("m1")
	model, v, err := q.EmbedQuery(ctx, "Space  Opera")
	if err != nil || model != "m1" || len(v) != 2 || v[0] != 0.6 {
		t.Fatalf("embed = %q %v %v", model, v, err)
	}
	if _, _, err := q.EmbedQuery(ctx, " space opera "); err != nil || calls.Load() != 1 {
		t.Fatalf("normalized query should hit the cache: err=%v calls=%d", err, calls.Load())
	}
	save("m2")
	if model, _, err := q.EmbedQuery(ctx, "space opera"); err != nil || model != "m2" || calls.Load() != 2 {
		t.Fatalf("new model should re-embed: %q err=%v calls=%d", model, err, calls.Load())
	}

	fail.Store(true)
	_, _, err = q.EmbedQuery(ctx, "new query")
	if _, ok := errors.AsType[*Error](err); !ok || strings.Contains(err.Error(), "secret") {
		t.Fatalf("failure should be a redacted *Error: %v", err)
	}
	if _, _, err := q.EmbedQuery(ctx, "new query"); err == nil || calls.Load() != 4 {
		t.Fatalf("failures must not be cached: err=%v calls=%d", err, calls.Load())
	}
}
