package discover

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/llm"
	"github.com/jduncan-rva/onshelf/internal/metadata"
)

func TestWorkerRejectsInvalidSuggestionSchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := newTestEnv(t)
	env.seedHistory(t, env.aliceID, 6)
	if err := env.lib.ReplaceDiscoverCandidates(ctx, env.aliceID, []library.DiscoverCandidate{
		{Title: "Cached Keep", Authors: []string{"Keep Author"}, OpenLibraryWorkKey: "/works/OLKEEPW", Reason: "Keep me"},
	}, 6, library.DiscoverRequest{}); err != nil {
		t.Fatalf("seed cached candidate: %v", err)
	}

	var olCalls atomic.Int32
	olSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		olCalls.Add(1)
		http.Error(w, "unexpected open library request", http.StatusInternalServerError)
	}))
	t.Cleanup(olSrv.Close)

	// Each payload is otherwise-valid JSON whose shape violates the strict decode:
	// unknown fields at any depth, or a wrong field type.
	badPayloads := []string{
		`{"suggestions":[{"title":"Extra Field","author":"Author","reason":"r","isbn":"9780000000000"}]}`,
		`{"suggestions":[{"title":"Wrong Type","author":["Author"],"reason":"r"}]}`,
		`{"suggestions":[{"title":42,"author":"Author","reason":"r"}]}`,
		`{"suggestions":[{"title":"Valid Shape","author":"Author","reason":"r"}],"notes":"extra top-level"}`,
		`{"suggestions":"not a list"}`,
	}
	var llmBody string
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeLLMJSON(w, llmBody)
	}))
	t.Cleanup(llmSrv.Close)
	if _, err := env.settings.Save(ctx, llm.Update{Enabled: true, BaseURL: llmSrv.URL + "/v1", ModelID: "m"}); err != nil {
		t.Fatal(err)
	}
	worker := NewWorker(env.lib, env.settings, metadata.NewResolver(metadata.Config{OpenLibraryBase: olSrv.URL, HTTPClient: &http.Client{}}))

	for _, body := range badPayloads {
		llmBody = body
		if err := env.lib.RequestDiscoverRefresh(ctx, env.aliceID); err != nil {
			t.Fatal(err)
		}
		worker.ProcessPending()

		status, lastErr := env.discoverState(t, env.aliceID)
		if status != library.DiscoverStatusUnavailable || lastErr != "model returned recommendations that do not match the schema" {
			t.Fatalf("payload %s: status=%q last_error=%q", body, status, lastErr)
		}
		rail, err := env.lib.GetDiscoverRail(ctx, env.aliceID)
		if err != nil {
			t.Fatal(err)
		}
		if len(rail.Candidates) != 1 || rail.Candidates[0].Title != "Cached Keep" {
			t.Fatalf("payload %s: expected Cached Keep retained, got %+v", body, rail.Candidates)
		}
	}
	if n := olCalls.Load(); n != 0 {
		t.Fatalf("expected 0 open library requests for malformed payloads, got %d", n)
	}
}

func TestWorkerSkipsBlankAndDuplicateSuggestions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := newTestEnv(t)
	env.seedHistory(t, env.aliceID, 6)

	var mu sync.Mutex
	var olQueries []string
	olSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		mu.Lock()
		olQueries = append(olQueries, q)
		mu.Unlock()
		docs := map[string][]map[string]any{
			"Good Pick Good Author":   {{"key": "/works/OLGOODW", "title": "Good Pick", "author_name": []string{"Good Author"}}},
			"Other Pick Other Author": {{"key": "/works/OLOTHERW", "title": "Other Pick", "author_name": []string{"Other Author"}}},
		}[q]
		if docs == nil {
			docs = []map[string]any{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"docs": docs})
	}))
	t.Cleanup(olSrv.Close)

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeLLMJSON(w, `{"suggestions":[
			{"title":"","author":"Blank Title Author","reason":"blank title"},
			{"title":"   ","author":"Blank Title Author","reason":"whitespace title"},
			{"title":"Blank Author Book","author":"","reason":"blank author"},
			{"title":"Blank Author Book","author":"  \t ","reason":"whitespace author"},
			{"title":"Good Pick","author":"Good Author","reason":"first"},
			{"title":"good   pick","author":"GOOD AUTHOR","reason":"same normalized key"},
			{"title":"Other Pick","author":"Other Author","reason":"second"},
			{"title":"Other Pick","author":"Other Author","reason":"exact duplicate"}
		]}`)
	}))
	t.Cleanup(llmSrv.Close)
	if _, err := env.settings.Save(ctx, llm.Update{Enabled: true, BaseURL: llmSrv.URL + "/v1", ModelID: "m"}); err != nil {
		t.Fatal(err)
	}
	if err := env.lib.RequestDiscoverRefresh(ctx, env.aliceID); err != nil {
		t.Fatal(err)
	}
	NewWorker(env.lib, env.settings, metadata.NewResolver(metadata.Config{OpenLibraryBase: olSrv.URL, HTTPClient: &http.Client{}})).ProcessPending()

	mu.Lock()
	gotQueries := append([]string(nil), olQueries...)
	mu.Unlock()
	wantQueries := []string{"Good Pick Good Author", "Other Pick Other Author"}
	if !reflect.DeepEqual(gotQueries, wantQueries) {
		t.Fatalf("open library queries = %q, want %q", gotQueries, wantQueries)
	}
	rail, err := env.lib.GetDiscoverRail(ctx, env.aliceID)
	if err != nil {
		t.Fatal(err)
	}
	if rail.Status != library.DiscoverStatusReady || len(rail.Candidates) != 2 {
		t.Fatalf("want ready with 2 candidates, got status=%q candidates=%+v", rail.Status, rail.Candidates)
	}
}
