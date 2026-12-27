package discover

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/llm"
	"github.com/jduncan-rva/onshelf/internal/metadata"
)

const cancellationWait = 5 * time.Second

// seedDueCachedUsers gives Alice and Bob enough history and a cached rail, then
// marks both as refresh-requested with Alice's request first so she is processed first.
func (e *testEnv) seedDueCachedUsers(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	for i, userID := range []string{e.aliceID, e.bobID} {
		e.seedHistory(t, userID, 6)
		if err := e.lib.ReplaceDiscoverCandidates(ctx, userID, []library.DiscoverCandidate{{
			Title: "Cached Keep", Authors: []string{"Keep Author"}, OpenLibraryWorkKey: "/works/OLKEEPW", Reason: "Keep me",
		}}, 6, library.DiscoverRequest{}); err != nil {
			t.Fatalf("seed cached candidate: %v", err)
		}
		if _, err := e.conn.ExecContext(ctx, `UPDATE discover_state SET requested_at = ? WHERE user_id = ?`, i+1, userID); err != nil {
			t.Fatalf("set requested_at: %v", err)
		}
	}
}

// discoverSnapshot captures a user's full discover_state row and cached candidates.
func (e *testEnv) discoverSnapshot(t *testing.T, userID string) string {
	t.Helper()
	var status, lastError string
	var requestedAt, generatedAt, evaluatedAt sql.NullInt64
	var historyCount, updatedAt int64
	if err := e.conn.QueryRow(`
		SELECT status, last_error, requested_at, generated_at, evaluated_at, history_count, updated_at
		FROM discover_state WHERE user_id = ?`, userID).
		Scan(&status, &lastError, &requestedAt, &generatedAt, &evaluatedAt, &historyCount, &updatedAt); err != nil {
		t.Fatalf("load discover_state for %s: %v", userID, err)
	}
	rail, err := e.lib.GetDiscoverRail(context.Background(), userID)
	if err != nil {
		t.Fatalf("get rail %s: %v", userID, err)
	}
	titles := make([]string, 0, len(rail.Candidates))
	for _, c := range rail.Candidates {
		titles = append(titles, c.Title)
	}
	return fmt.Sprintf("%s|%q|%v|%v|%v|%d|%d|%v", status, lastError, requestedAt, generatedAt, evaluatedAt, historyCount, updatedAt, titles)
}

// blockingHandler signals entered once per request and blocks until the request
// is cancelled or release is closed. Register close(release) after the server's
// Close so LIFO cleanup unblocks handlers before Close waits on them.
func blockingHandler(entered chan<- struct{}, release <-chan struct{}) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}
}

func TestWorkerLLMTimeoutKeepsCandidates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := newTestEnv(t)
	env.seedDueCachedUsers(t)

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	blockFirst := blockingHandler(entered, release)
	var llmCalls atomic.Int32
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if llmCalls.Add(1) == 1 {
			blockFirst(w, r)
			return
		}
		writeLLMJSON(w, `{"suggestions":[{"title":"Fresh Pick","author":"Fresh Author","reason":"r"}]}`)
	}))
	t.Cleanup(llmSrv.Close)
	t.Cleanup(func() { close(release) })
	olSrv := mockOLServer(t, map[string][]map[string]any{
		"Fresh Pick Fresh Author": {{"key": "/works/OLFRESHW", "title": "Fresh Pick", "author_name": []string{"Fresh Author"}}},
	})
	if _, err := env.settings.Save(ctx, llm.Update{Enabled: true, BaseURL: llmSrv.URL + "/v1", ModelID: "m"}); err != nil {
		t.Fatal(err)
	}
	worker := NewWorker(env.lib, env.settings, metadata.NewResolver(metadata.Config{OpenLibraryBase: olSrv.URL, HTTPClient: &http.Client{}}))
	worker.userTimeout = 300 * time.Millisecond
	worker.RunOnce(ctx)

	select {
	case <-entered:
	default:
		t.Fatal("first LLM request never reached the handler")
	}
	if llmCalls.Load() != 2 {
		t.Fatalf("llm calls = %d, want 2", llmCalls.Load())
	}
	alice, err := env.lib.GetDiscoverRail(ctx, env.aliceID)
	if err != nil {
		t.Fatal(err)
	}
	if alice.Status != library.DiscoverStatusUnavailable || len(alice.Candidates) != 1 || alice.Candidates[0].Title != "Cached Keep" {
		t.Fatalf("alice: want unavailable with cached candidate, got %+v", alice)
	}
	if _, lastErr := env.discoverState(t, env.aliceID); lastErr != discoverTimeoutError {
		t.Fatalf("alice last_error = %q, want %q", lastErr, discoverTimeoutError)
	}
	bob, err := env.lib.GetDiscoverRail(ctx, env.bobID)
	if err != nil {
		t.Fatal(err)
	}
	if bob.Status != library.DiscoverStatusReady || len(bob.Candidates) != 1 || bob.Candidates[0].Title != "Fresh Pick" {
		t.Fatalf("bob: want ready with fresh candidate, got %+v", bob)
	}
}

func TestWorkerRunOnceWithoutStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := newTestEnv(t)
	env.seedDueCachedUsers(t)

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeLLMJSON(w, `{"suggestions":[{"title":"Fresh Pick","author":"Fresh Author","reason":"r"}]}`)
	}))
	t.Cleanup(llmSrv.Close)
	olSrv := mockOLServer(t, map[string][]map[string]any{
		"Fresh Pick Fresh Author": {{"key": "/works/OLFRESHW", "title": "Fresh Pick", "author_name": []string{"Fresh Author"}}},
	})
	if _, err := env.settings.Save(ctx, llm.Update{Enabled: true, BaseURL: llmSrv.URL + "/v1", ModelID: "m"}); err != nil {
		t.Fatal(err)
	}

	worker := NewWorker(env.lib, env.settings, metadata.NewResolver(metadata.Config{OpenLibraryBase: olSrv.URL, HTTPClient: &http.Client{}}))
	worker.RunOnce(ctx)

	for _, userID := range []string{env.aliceID, env.bobID} {
		rail, err := env.lib.GetDiscoverRail(ctx, userID)
		if err != nil {
			t.Fatal(err)
		}
		if rail.Status != library.DiscoverStatusReady || len(rail.Candidates) != 1 || rail.Candidates[0].Title != "Fresh Pick" {
			t.Fatalf("user %s: want ready with Fresh Pick, got %+v", userID, rail)
		}
	}
}

func TestWorkerRunOnceCancelsMidFlight(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"llm", "openlibrary"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			env := newTestEnv(t)
			env.seedDueCachedUsers(t)
			before := map[string]string{
				env.aliceID: env.discoverSnapshot(t, env.aliceID),
				env.bobID:   env.discoverSnapshot(t, env.bobID),
			}

			entered := make(chan struct{}, 4)
			release := make(chan struct{})
			var llmCalls, olCalls atomic.Int32
			llmHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writeLLMJSON(w, `{"suggestions":[{"title":"Fresh Pick","author":"Fresh Author","reason":"r"}]}`)
			})
			olHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"docs": []map[string]any{
					{"key": "/works/OLFRESHW", "title": "Fresh Pick", "author_name": []string{"Fresh Author"}},
				}})
			})
			if stage == "llm" {
				llmHandler = blockingHandler(entered, release)
			} else {
				olHandler = blockingHandler(entered, release)
			}
			llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				llmCalls.Add(1)
				llmHandler(w, r)
			}))
			olSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				olCalls.Add(1)
				olHandler(w, r)
			}))
			t.Cleanup(llmSrv.Close)
			t.Cleanup(olSrv.Close)
			t.Cleanup(func() { close(release) })

			if _, err := env.settings.Save(ctx, llm.Update{Enabled: true, BaseURL: llmSrv.URL + "/v1", ModelID: "m"}); err != nil {
				t.Fatal(err)
			}
			worker := NewWorker(env.lib, env.settings, metadata.NewResolver(metadata.Config{OpenLibraryBase: olSrv.URL, HTTPClient: &http.Client{}}))
			runCtx, cancel := context.WithCancel(ctx)
			t.Cleanup(cancel)

			done := make(chan struct{})
			go func() {
				worker.RunOnce(runCtx)
				close(done)
			}()

			select {
			case <-entered:
			case <-time.After(cancellationWait):
				t.Fatalf("timed out waiting for in-flight %s request", stage)
			}
			cancel()
			select {
			case <-done:
			case <-time.After(cancellationWait):
				t.Fatalf("RunOnce did not return while %s request was in flight", stage)
			}

			wantLLM, wantOL := int32(1), int32(0)
			if stage == "openlibrary" {
				wantOL = 1
			}
			if llmCalls.Load() != wantLLM || olCalls.Load() != wantOL {
				t.Fatalf("calls llm=%d ol=%d, want llm=%d ol=%d", llmCalls.Load(), olCalls.Load(), wantLLM, wantOL)
			}
			for userID, want := range before {
				if got := env.discoverSnapshot(t, userID); got != want {
					t.Fatalf("discover state for %s changed on RunOnce cancel:\n got  %s\n want %s", userID, got, want)
				}
			}
		})
	}
}

func TestWorkerRunOncePreCanceled(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := newTestEnv(t)
	env.seedDueCachedUsers(t)
	before := map[string]string{
		env.aliceID: env.discoverSnapshot(t, env.aliceID),
		env.bobID:   env.discoverSnapshot(t, env.bobID),
	}

	var llmCalls, olCalls atomic.Int32
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		llmCalls.Add(1)
		writeLLMJSON(w, `{"suggestions":[{"title":"Fresh Pick","author":"Fresh Author","reason":"r"}]}`)
	}))
	olSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		olCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"docs": []map[string]any{
			{"key": "/works/OLFRESHW", "title": "Fresh Pick", "author_name": []string{"Fresh Author"}},
		}})
	}))
	t.Cleanup(llmSrv.Close)
	t.Cleanup(olSrv.Close)
	if _, err := env.settings.Save(ctx, llm.Update{Enabled: true, BaseURL: llmSrv.URL + "/v1", ModelID: "m"}); err != nil {
		t.Fatal(err)
	}

	worker := NewWorker(env.lib, env.settings, metadata.NewResolver(metadata.Config{OpenLibraryBase: olSrv.URL, HTTPClient: &http.Client{}}))
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	worker.RunOnce(canceledCtx)

	if llmCalls.Load() != 0 || olCalls.Load() != 0 {
		t.Fatalf("calls llm=%d ol=%d, want 0 0", llmCalls.Load(), olCalls.Load())
	}
	for userID, want := range before {
		if got := env.discoverSnapshot(t, userID); got != want {
			t.Fatalf("discover state for %s changed on pre-canceled RunOnce:\n got  %s\n want %s", userID, got, want)
		}
	}
}
