package llm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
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
	store, err := NewFamilyEmbeddingStore(conn, fixtureFamilyID, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	q := NewCachedQueryEmbedder(store, fixtureFamilyID, NewQueryEmbedCache())

	if _, _, err := q.EmbedQuery(ctx, "space"); !errors.Is(err, library.ErrSemanticSearchOff) || calls.Load() != 0 {
		t.Fatalf("unsaved settings: err=%v calls=%d", err, calls.Load())
	}
	save := func(baseURL, model string, apiKey *string) {
		t.Helper()
		if _, err := store.Save(ctx, EmbeddingUpdate{Enabled: true, BaseURL: baseURL, ModelID: model, APIKey: apiKey}); err != nil {
			t.Fatal(err)
		}
	}
	v1URL := srv.URL + "/v1"
	v2URL := srv.URL + "/v2"
	save(v1URL, "m1", nil)
	m1Space := EmbeddingSpaceID(v1URL, "m1")
	space, v, err := q.EmbedQuery(ctx, "Space  Opera")
	if err != nil || space != m1Space || space == "m1" || len(v) != 2 || v[0] != 0.6 {
		t.Fatalf("embed = %q %v %v", space, v, err)
	}
	if _, _, err := q.EmbedQuery(ctx, " space opera "); err != nil || calls.Load() != 1 {
		t.Fatalf("normalized query should hit the cache: err=%v calls=%d", err, calls.Load())
	}
	// Changing only the API key keeps the same space and cache entry.
	newKey := "sk-rotated"
	save(v1URL, "m1", &newKey)
	if space, _, err := q.EmbedQuery(ctx, "space opera"); err != nil || space != m1Space || calls.Load() != 1 {
		t.Fatalf("api key change should hit cache: %q err=%v calls=%d", space, err, calls.Load())
	}
	// Changing model re-embeds and returns the new space ID.
	save(v1URL, "m2", nil)
	m2Space := EmbeddingSpaceID(v1URL, "m2")
	if space, _, err := q.EmbedQuery(ctx, "space opera"); err != nil || space != m2Space || calls.Load() != 2 {
		t.Fatalf("new model should re-embed: %q err=%v calls=%d", space, err, calls.Load())
	}
	// Seed a catalog vector in the old space, then change only base_url (same model).
	admin, err := auth.NewStore(conn).SetupAdmin(ctx, "a@test.test", "Admin", "password123")
	if err != nil {
		t.Fatal(err)
	}
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	w, err := lib.CreateWork(ctx, admin.ID, library.CreateWorkInput{Title: "Dune", Authors: []string{"Frank Herbert"}, Owned: true})
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := lib.ListWorkEmbeddingJobsAfter(ctx, m2Space, library.EmbeddingCursor{}, 0)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs = %d, %v", len(jobs), err)
	}
	if err := lib.SaveWorkEmbeddings(ctx, m2Space, jobs, [][]float32{{1, 0}}); err != nil {
		t.Fatal(err)
	}
	save(v2URL, "m2", nil)
	v2Space := EmbeddingSpaceID(v2URL, "m2")
	space, _, err = q.EmbedQuery(ctx, "space opera")
	if err != nil || space != v2Space || space == m2Space || calls.Load() != 3 {
		t.Fatalf("new base_url should miss cache and change space: %q err=%v calls=%d", space, err, calls.Load())
	}
	if vecs, err := lib.WorkEmbeddings(ctx, space, []string{w.ID}); err != nil || len(vecs) != 0 {
		t.Fatalf("old-space catalog vectors must not load under new space: %d, %v", len(vecs), err)
	}

	fail.Store(true)
	_, _, err = q.EmbedQuery(ctx, "new query")
	if _, ok := errors.AsType[*Error](err); !ok || strings.Contains(err.Error(), "secret") {
		t.Fatalf("failure should be a redacted *Error: %v", err)
	}
	if _, _, err := q.EmbedQuery(ctx, "new query"); err == nil || calls.Load() != 5 {
		t.Fatalf("failures must not be cached: err=%v calls=%d", err, calls.Load())
	}
}

func TestQueryEmbedderSharedCacheIsolationAndLRU(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, err := db.Open(filepath.Join(t.TempDir(), "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") == "Bearer key-b" {
			_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[0,1]}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[1,0]}]}`))
	}))
	t.Cleanup(srv.Close)
	master := testMasterKey(t)
	famA, famB := db.NewID(), db.NewID()
	storeA, err := NewFamilyEmbeddingStore(conn, famA, master)
	if err != nil {
		t.Fatal(err)
	}
	keyA := "key-a"
	if _, err := storeA.Save(ctx, EmbeddingUpdate{Enabled: true, BaseURL: srv.URL + "/v1", ModelID: "m1", APIKey: &keyA}); err != nil {
		t.Fatal(err)
	}
	connB, err := db.Open(filepath.Join(t.TempDir(), "b.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connB.Close() })
	storeB, err := NewFamilyEmbeddingStore(connB, famB, master)
	if err != nil {
		t.Fatal(err)
	}
	keyB := "key-b"
	if _, err := storeB.Save(ctx, EmbeddingUpdate{Enabled: true, BaseURL: srv.URL + "/v1", ModelID: "m1", APIKey: &keyB}); err != nil {
		t.Fatal(err)
	}

	cache := NewQueryEmbedCache()
	qA := func() *QueryEmbedder { return NewCachedQueryEmbedder(storeA, famA, cache) }
	qB := func() *QueryEmbedder { return NewCachedQueryEmbedder(storeB, famB, cache) }

	// Same space and query across two families must embed separately and not leak vectors.
	_, vecA, err := qA().EmbedQuery(ctx, "shared query")
	if err != nil || vecA[0] != 1 {
		t.Fatalf("family A embed = %v, %v", vecA, err)
	}
	if _, _, err := qA().EmbedQuery(ctx, "  Shared   Query "); err != nil || calls.Load() != 1 {
		t.Fatalf("family A repeat should hit shared cache: err=%v calls=%d", err, calls.Load())
	}
	_, vecB, err := qB().EmbedQuery(ctx, "shared query")
	if err != nil || vecB[1] != 1 || calls.Load() != 2 {
		t.Fatalf("family B embed = %v err=%v calls=%d", vecB, err, calls.Load())
	}

	// Authority check must run before any cache read.
	storeA.SetProviderAuthority(func(context.Context) (bool, error) { return false, nil })
	if _, _, err := qA().EmbedQuery(ctx, "shared query"); !errors.Is(err, library.ErrSemanticSearchOff) || calls.Load() != 2 {
		t.Fatalf("unauthorized family should get ErrSemanticSearchOff: err=%v calls=%d", err, calls.Load())
	}
	storeA.SetProviderAuthority(func(context.Context) (bool, error) { return false, errors.New("authority down") })
	if _, _, err := qA().EmbedQuery(ctx, "shared query"); err == nil || calls.Load() != 2 {
		t.Fatalf("authority error must not serve cached vector: err=%v calls=%d", err, calls.Load())
	}
	storeA.SetProviderAuthority(nil)
	if _, _, err := qA().EmbedQuery(ctx, "shared query"); err != nil || calls.Load() != 2 {
		t.Fatalf("restored authority should hit cache: err=%v calls=%d", err, calls.Load())
	}

	// Bounded LRU: fill to capacity (evicting "shared query" entries), touch q-0, then add q-256.
	lruCache := NewQueryEmbedCache()
	lru := NewCachedQueryEmbedder(storeA, famA, lruCache)
	before := calls.Load()
	for i := range queryCacheSize {
		if _, _, err := lru.EmbedQuery(ctx, fmt.Sprintf("q-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if got := lruCache.order.Len(); got != queryCacheSize {
		t.Fatalf("cache len = %d, want %d", got, queryCacheSize)
	}
	// Promote q-0 to MRU so q-1 becomes the oldest entry.
	if _, _, err := lru.EmbedQuery(ctx, "q-0"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := lru.EmbedQuery(ctx, fmt.Sprintf("q-%d", queryCacheSize)); err != nil {
		t.Fatal(err)
	}
	if got := lruCache.order.Len(); got != queryCacheSize {
		t.Fatalf("cache len after eviction = %d, want %d", got, queryCacheSize)
	}
	afterFill := calls.Load()
	if got := afterFill - before; got != int32(queryCacheSize+1) {
		t.Fatalf("fill calls = %d, want %d", got, queryCacheSize+1)
	}
	if _, _, err := lru.EmbedQuery(ctx, "q-0"); err != nil || calls.Load() != afterFill {
		t.Fatalf("promoted q-0 should stay cached: err=%v calls=%d want=%d", err, calls.Load(), afterFill)
	}
	if _, _, err := lru.EmbedQuery(ctx, "q-1"); err != nil || calls.Load() != afterFill+1 {
		t.Fatalf("evicted q-1 should re-embed: err=%v calls=%d want=%d", err, calls.Load(), afterFill+1)
	}
}

func TestQueryEmbedderDecryptFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, err := db.Open(filepath.Join(t.TempDir(), "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[3,4]}]}`))
	}))
	t.Cleanup(srv.Close)

	store, err := NewFamilyEmbeddingStore(conn, fixtureFamilyID, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	secret := "sk-embed-secret"
	if _, err := store.Save(ctx, EmbeddingUpdate{Enabled: true, BaseURL: srv.URL + "/v1", ModelID: "m1", APIKey: &secret}); err != nil {
		t.Fatal(err)
	}

	cache := NewQueryEmbedCache()
	if _, _, err := NewCachedQueryEmbedder(store, fixtureFamilyID, cache).EmbedQuery(ctx, "warm query"); err != nil || calls.Load() != 1 {
		t.Fatalf("warm cache embed: err=%v calls=%d", err, calls.Load())
	}

	foreign, err := NewFamilyEmbeddingStore(conn, fixtureFamilyID, otherMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	_, vec, err := NewCachedQueryEmbedder(foreign, fixtureFamilyID, cache).EmbedQuery(ctx, "warm query")
	if err != ErrEmbeddingDecrypt {
		t.Fatalf("decrypt err = %v, want ErrEmbeddingDecrypt verbatim", err)
	}
	if vec != nil || calls.Load() != 1 {
		t.Fatalf("decrypt failure must not serve cache or call upstream: vec=%v calls=%d", vec, calls.Load())
	}
}

func TestQueryEmbedderCancellationAndTimeout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn, err := db.Open(filepath.Join(t.TempDir(), "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	var calls atomic.Int32
	var slow atomic.Bool
	entered := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if slow.Load() {
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case entered <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[3,4]}]}`))
	}))
	t.Cleanup(srv.Close)

	store, err := NewFamilyEmbeddingStore(conn, fixtureFamilyID, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	secret := "sk-embed-timeout-secret"
	if _, err := store.Save(ctx, EmbeddingUpdate{Enabled: true, BaseURL: srv.URL + "/v1", ModelID: "m1", APIKey: &secret}); err != nil {
		t.Fatal(err)
	}
	q := NewCachedQueryEmbedder(store, fixtureFamilyID, NewQueryEmbedCache())

	// Pre-canceled context returns ctx.Err() directly without calling upstream.
	preCtx, preCancel := context.WithCancel(ctx)
	preCancel()
	if _, _, err := q.EmbedQuery(preCtx, "pre-canceled"); !errors.Is(err, context.Canceled) || calls.Load() != 0 {
		t.Fatalf("pre-canceled: err=%v calls=%d", err, calls.Load())
	}

	// In-flight cancellation returns ctx.Err() directly without caching failure.
	slow.Store(true)
	flightCtx, flightCancel := context.WithCancel(ctx)
	errCh := make(chan error, 1)
	go func() {
		_, _, err := q.EmbedQuery(flightCtx, "in-flight")
		errCh <- err
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream handler was not reached")
	}
	flightCancel()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("in-flight cancel: err=%v, want context.Canceled", err)
	}

	// Interactive timeout returns a redacted KindUnreachable *Error without caching failure.
	q.timeout = 50 * time.Millisecond
	_, _, err = q.EmbedQuery(ctx, "slow-query")
	llmErr, ok := errors.AsType[*Error](err)
	if !ok || llmErr.Kind != KindUnreachable {
		t.Fatalf("timeout err = %v (%T), want KindUnreachable *Error", err, err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout err must not wrap context.DeadlineExceeded: %v", err)
	}
	if !strings.Contains(err.Error(), "timed out") || strings.Contains(err.Error(), secret) {
		t.Fatalf("timeout err text = %q", err.Error())
	}

	// Neither cancellation nor timeout cached a failure.
	slow.Store(false)
	callsBefore := calls.Load()
	for _, query := range []string{"in-flight", "slow-query"} {
		if _, _, err := q.EmbedQuery(ctx, query); err != nil {
			t.Fatalf("retry %q after failure: %v", query, err)
		}
	}
	if got := calls.Load() - callsBefore; got != 2 {
		t.Fatalf("expected 2 retry calls, got %d", got)
	}
}
