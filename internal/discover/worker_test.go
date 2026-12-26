package discover

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/llm"
	"github.com/jduncan-rva/onshelf/internal/metadata"
)

type testEnv struct {
	conn     *sql.DB
	lib      *library.Store
	settings *llm.Store
	dir      string
	aliceID  string
	bobID    string
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	settings, err := llm.NewStore(ctx, conn, dir)
	if err != nil {
		t.Fatalf("new llm store: %v", err)
	}
	authStore := auth.NewStore(conn)
	alice, err := authStore.SetupAdmin(ctx, "alice@example.test", "Alice", "password123")
	if err != nil {
		t.Fatalf("create alice: %v", err)
	}
	bob, err := authStore.CreateUser(ctx, "bob@example.test", "Bob", "password123", "member")
	if err != nil {
		t.Fatalf("create bob: %v", err)
	}
	return &testEnv{
		conn:     conn,
		lib:      lib,
		settings: settings,
		dir:      dir,
		aliceID:  alice.ID,
		bobID:    bob.ID,
	}
}

func ptrFloat(v float64) *float64 { return &v }
func ptrStr(v string) *string     { return &v }

func (e *testEnv) seedHistory(t *testing.T, userID string, count int) {
	t.Helper()
	ctx := context.Background()
	for i := 1; i <= count; i++ {
		w, err := e.lib.CreateWork(ctx, userID, library.CreateWorkInput{
			Title:   fmt.Sprintf("Read Book %d", i),
			Authors: []string{fmt.Sprintf("Author %d", i)},
			Status:  "read",
			Rating:  ptrFloat(4.5),
		})
		if err != nil {
			t.Fatalf("seed book %d: %v", i, err)
		}
		if i == 1 {
			if _, err := e.conn.ExecContext(ctx, `UPDATE works SET genres_json = ? WHERE id = ?`, `["science fiction"]`, w.ID); err != nil {
				t.Fatalf("set genres: %v", err)
			}
			if _, err := e.lib.UpsertUserState(ctx, userID, w.ID, library.UserStateInput{
				Reflection: ptrStr("PRIVATE_REFLECTION_SECRET"),
				Impression: &library.Impression{
					Summary: "PRIVATE_SUMMARY_SECRET",
					Moods:   []string{"reflective"},
					Pace:    ptrStr("medium"),
					Worked:  []string{"ideas"},
					Dragged: []string{"pacing"},
					Keep:    ptrStr("reread"),
				},
			}); err != nil {
				t.Fatalf("upsert impression: %v", err)
			}
		}
	}
}

func (e *testEnv) discoverState(t *testing.T, userID string) (status, lastError string) {
	t.Helper()
	if err := e.conn.QueryRow(`SELECT status, last_error FROM discover_state WHERE user_id = ?`, userID).Scan(&status, &lastError); err != nil {
		t.Fatalf("load discover_state for %s: %v", userID, err)
	}
	return status, lastError
}

func writeLLMJSON(w http.ResponseWriter, content string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"choices": []map[string]any{
			{"message": map[string]any{"content": content}},
		},
	})
}

func mockOLServer(t *testing.T, docsByQuery map[string][]map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search.json" {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query().Get("q")
		docs := docsByQuery[q]
		if docs == nil {
			docs = []map[string]any{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"docs": docs})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestWorkerVerifiesAndFiltersCandidates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := newTestEnv(t)
	env.seedHistory(t, env.aliceID, 6)

	// Bob owns a book Alice does not own; Bob's data must not leak into Alice's prompt,
	// and Bob's ownership must not exclude that book from Alice's rail.
	if _, err := env.lib.CreateWork(ctx, env.bobID, library.CreateWorkInput{
		Title:   "Bob Only Book",
		Authors: []string{"Shared Writer"},
		Status:  "read",
		Owned:   true,
	}); err != nil {
		t.Fatalf("create bob work: %v", err)
	}

	// Dismiss one valid candidate for Alice before the worker runs.
	if err := env.lib.ReplaceDiscoverCandidates(ctx, env.aliceID, []library.DiscoverCandidate{
		{
			Title:              "Dismissed Pick",
			Authors:            []string{"Skip Author"},
			OpenLibraryWorkKey: "/works/OL999W",
			Reason:             "old",
		},
	}, 6, library.DiscoverRequest{}); err != nil {
		t.Fatalf("seed dismissed candidate: %v", err)
	}
	seeded, err := env.lib.GetDiscoverRail(ctx, env.aliceID)
	if err != nil {
		t.Fatalf("get seeded rail: %v", err)
	}
	if err := env.lib.DismissDiscoverCandidate(ctx, env.aliceID, seeded.Candidates[0].ID); err != nil {
		t.Fatalf("dismiss candidate: %v", err)
	}
	if err := env.lib.RequestDiscoverRefresh(ctx, env.aliceID); err != nil {
		t.Fatalf("request refresh: %v", err)
	}

	// Pre-mark Bob as insufficient_history with 1 read so only Alice is due.
	if err := env.lib.SetDiscoverStatus(ctx, env.bobID, library.DiscoverStatusInsufficientHistory, "", 1, library.DiscoverRequest{}); err != nil {
		t.Fatalf("set bob status: %v", err)
	}

	validBooks := []struct {
		title  string
		author string
		olKey  string
		isbn   string
		cover  int
		year   int
		reason string
	}{
		{"Bob Only Book", "Shared Writer", "/works/OL1W", "9780441172719", 101, 2020, "Fits your reflective\nscience fiction mood."},
		{"The Verified Two", "Author Two", "/works/OL2W", "9780140449136", 102, 2021, "Strong ideas facet like Read Book 1."},
		{"Verified Three", "Author Three", "/works/OL3W", "", 103, 2019, "Reason three"},
		{"Verified Four", "Author Four", "/works/OL4W", "", 104, 2018, "Reason four"},
		{"Verified Five", "Author Five", "/works/OL5W", "", 105, 2017, "Reason five"},
		{"Verified Six", "Author Six", "/works/OL6W", "", 106, 2016, "Reason six"},
		{"Verified Seven", "Author Seven", "/works/OL7W", "", 107, 2015, "Reason seven"},
		{"Verified Eight", "Author Eight", "/works/OL8W", "", 108, 2014, "Reason eight"},
		{"Verified Nine", "Author Nine", "/works/OL9W", "", 109, 2013, "Reason nine (capped out)"},
	}

	docs := map[string][]map[string]any{
		"Read Book 1 Author 1": {{
			"key": "OL100W", "title": "Read Book 1", "author_name": []string{"Author 1"},
		}},
		"Dismissed Pick Skip Author": {{
			"key": "/works/OL999W", "title": "Dismissed Pick", "author_name": []string{"Skip Author"},
		}},
		"Wrong Author Book Expected Author": {{
			"key": "/works/OL777W", "title": "Wrong Author Book", "author_name": []string{"Completely Different"},
		}},
		"Missing Key Book Ghost Author": {{
			"key": "", "title": "Missing Key Book", "author_name": []string{"Ghost Author"},
		}},
	}
	suggestions := []map[string]string{
		{"title": "Read Book 1", "author": "Author 1", "reason": "Already owned"},
		{"title": "Dismissed Pick", "author": "Skip Author", "reason": "Already dismissed"},
		{"title": "Wrong Author Book", "author": "Expected Author", "reason": "Wrong author in OL"},
		{"title": "Missing Key Book", "author": "Ghost Author", "reason": "No OL work key"},
	}
	for _, b := range validBooks {
		suggestions = append(suggestions, map[string]string{
			"title": b.title, "author": b.author, "reason": b.reason,
		})
		q := b.title + " " + b.author
		if b.olKey == "/works/OL1W" {
			// Put a bare match first and a cover+ISBN match second to verify best-match selection.
			docs[q] = []map[string]any{
				{"key": "/works/OL1ALT", "title": b.title, "author_name": []string{b.author}},
				{
					"key": b.olKey, "title": "Bob Only Book", "author_name": []string{b.author},
					"isbn": []string{b.isbn}, "cover_i": b.cover, "first_publish_year": b.year,
				},
			}
			continue
		}
		doc := map[string]any{
			"key": b.olKey, "title": b.title, "author_name": []string{b.author},
			"cover_i": b.cover, "first_publish_year": b.year,
		}
		if b.isbn != "" {
			doc["isbn"] = []string{b.isbn}
		}
		docs[q] = []map[string]any{doc}
	}
	olSrv := mockOLServer(t, docs)

	var seenUserPrompt string
	var seenSchemaName string
	var llmCalls atomic.Int32
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		llmCalls.Add(1)
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode llm body: %v", err)
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		rf, _ := body["response_format"].(map[string]any)
		js, _ := rf["json_schema"].(map[string]any)
		seenSchemaName, _ = js["name"].(string)
		msgs, _ := body["messages"].([]any)
		if len(msgs) >= 2 {
			seenUserPrompt, _ = msgs[1].(map[string]any)["content"].(string)
		}
		raw, _ := json.Marshal(map[string]any{"suggestions": suggestions})
		writeLLMJSON(w, string(raw))
	}))
	t.Cleanup(llmSrv.Close)

	if _, err := env.settings.Save(ctx, llm.Update{
		Enabled: true, BaseURL: llmSrv.URL + "/v1", ModelID: "test-model", APIKey: ptrStr("sk-test"),
	}); err != nil {
		t.Fatalf("save llm settings: %v", err)
	}
	resolver := metadata.NewResolver(metadata.Config{OpenLibraryBase: olSrv.URL, HTTPClient: &http.Client{}})
	worker := NewWorker(env.lib, env.settings, resolver)
	worker.ProcessPending()

	if llmCalls.Load() != 1 {
		t.Fatalf("llm calls = %d, want 1", llmCalls.Load())
	}
	if seenSchemaName != "discover_suggestions" {
		t.Fatalf("schema name = %q, want discover_suggestions", seenSchemaName)
	}
	for _, want := range []string{"Read Book 1", "science fiction", "reflective", "ideas", "pacing", "reread"} {
		if !strings.Contains(seenUserPrompt, want) {
			t.Fatalf("prompt missing %q: %s", want, seenUserPrompt)
		}
	}
	for _, forbidden := range []string{"PRIVATE_REFLECTION_SECRET", "PRIVATE_SUMMARY_SECRET", "Bob Only Book", "Shared Writer"} {
		if strings.Contains(seenUserPrompt, forbidden) {
			t.Fatalf("prompt leaked %q: %s", forbidden, seenUserPrompt)
		}
	}

	rail, err := env.lib.GetDiscoverRail(ctx, env.aliceID)
	if err != nil {
		t.Fatalf("get rail: %v", err)
	}
	if rail.Status != library.DiscoverStatusReady || rail.GeneratedAt == nil {
		t.Fatalf("unexpected rail state: %+v", rail)
	}
	if len(rail.Candidates) != library.DiscoverMaxCandidates {
		t.Fatalf("candidates len = %d, want %d: %+v", len(rail.Candidates), library.DiscoverMaxCandidates, rail.Candidates)
	}
	first := rail.Candidates[0]
	if first.OpenLibraryWorkKey != "/works/OL1W" || first.ISBN13 != "9780441172719" ||
		first.CoverURL != "https://covers.openlibrary.org/b/id/101-L.jpg?default=false" ||
		first.Reason != "Fits your reflective science fiction mood." {
		t.Fatalf("unexpected first candidate: %+v", first)
	}
	for _, c := range rail.Candidates {
		if c.Title == "Read Book 1" || c.Title == "Dismissed Pick" ||
			c.Title == "Wrong Author Book" || c.Title == "Missing Key Book" || c.Title == "Verified Nine" {
			t.Fatalf("unexpected filtered candidate in rail: %+v", c)
		}
	}
}

func TestWorkerRejectsNonOpenLibraryResults(t *testing.T) {
	t.Parallel()
	_, ok := metadata.MatchOpenLibrary("Dune", "Frank Herbert", []library.CandidateBook{
		{Title: "Dune", Authors: []string{"Frank Herbert"}, OpenLibraryWorkKey: "/works/OL1W", Source: "googlebooks"},
		{Title: "Dune", Authors: []string{"Frank Herbert"}, OpenLibraryWorkKey: "/works/OL1W", Source: "hardcover"},
	})
	if ok {
		t.Fatal("expected non-openlibrary candidates to be rejected")
	}
	got, ok := metadata.MatchOpenLibrary("The Dune", "Frank Herbert", []library.CandidateBook{
		{Title: "Dune", Authors: []string{"Frank Herbert"}, OpenLibraryWorkKey: "/works/OL1W", Source: "openlibrary"},
	})
	if !ok || got.OpenLibraryWorkKey != "/works/OL1W" {
		t.Fatalf("expected openlibrary match, got (%+v, %v)", got, ok)
	}
}

func TestWorkerLowHistoryAndUnavailablePaths(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := newTestEnv(t)

	// Bob has only 4 books (< 5).
	env.seedHistory(t, env.bobID, 4)
	// Alice has 6 books and one previously cached candidate that must survive every failure.
	env.seedHistory(t, env.aliceID, 6)
	if err := env.lib.ReplaceDiscoverCandidates(ctx, env.aliceID, []library.DiscoverCandidate{
		{Title: "Cached Keep", Authors: []string{"Keep Author"}, OpenLibraryWorkKey: "/works/OLKEEPW", Reason: "Keep me"},
	}, 6, library.DiscoverRequest{}); err != nil {
		t.Fatalf("seed cached candidate: %v", err)
	}

	assertCachedKept := func(name string) {
		t.Helper()
		rail, err := env.lib.GetDiscoverRail(ctx, env.aliceID)
		if err != nil {
			t.Fatalf("%s: get rail: %v", name, err)
		}
		if rail.Status != library.DiscoverStatusUnavailable || len(rail.Candidates) != 1 || rail.Candidates[0].Title != "Cached Keep" {
			t.Fatalf("%s: expected unavailable with Cached Keep preserved, got %+v", name, rail)
		}
	}

	// 1. LLM disabled: Bob -> insufficient_history, Alice -> unavailable (keeps cache).
	if err := env.lib.RequestDiscoverRefresh(ctx, env.aliceID); err != nil {
		t.Fatal(err)
	}
	var llmCalls atomic.Int32
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		llmCalls.Add(1)
		http.Error(w, `{"error":"bad key sk-secret-leak"}`, http.StatusUnauthorized)
	}))
	t.Cleanup(llmSrv.Close)
	olOK := mockOLServer(t, map[string][]map[string]any{
		"Picked Book Pick Author": {{"key": "/works/OL2W", "title": "Picked Book", "author_name": []string{"Pick Author"}}},
	})
	resolver := metadata.NewResolver(metadata.Config{OpenLibraryBase: olOK.URL, HTTPClient: &http.Client{}})
	worker := NewWorker(env.lib, env.settings, resolver)
	worker.ProcessPending()

	if status, _ := env.discoverState(t, env.bobID); status != library.DiscoverStatusInsufficientHistory {
		t.Fatalf("bob status = %q, want insufficient_history", status)
	}
	assertCachedKept("llm disabled")
	if llmCalls.Load() != 0 {
		t.Fatalf("expected 0 llm calls when disabled, got %d", llmCalls.Load())
	}

	// 2. Resolver disabled with LLM enabled: Alice -> unavailable without calling LLM.
	if _, err := env.settings.Save(ctx, llm.Update{
		Enabled: true, BaseURL: llmSrv.URL + "/v1", ModelID: "m", APIKey: ptrStr("sk-secret-leak"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.lib.RequestDiscoverRefresh(ctx, env.aliceID); err != nil {
		t.Fatal(err)
	}
	NewWorker(env.lib, env.settings, metadata.NewResolver(metadata.Config{Disabled: true})).ProcessPending()
	assertCachedKept("resolver disabled")
	if llmCalls.Load() != 0 {
		t.Fatalf("expected 0 llm calls when resolver disabled, got %d", llmCalls.Load())
	}

	// 3. LLM HTTP 401: unavailable with redacted error, keeps cache.
	if err := env.lib.RequestDiscoverRefresh(ctx, env.aliceID); err != nil {
		t.Fatal(err)
	}
	worker.ProcessPending()
	assertCachedKept("llm 401")
	if _, lastErr := env.discoverState(t, env.aliceID); strings.Contains(lastErr, "sk-secret-leak") || !strings.Contains(lastErr, "rejected the API key") {
		t.Fatalf("unexpected llm 401 error: %q", lastErr)
	}

	// 4. LLM returns empty suggestions: unavailable, keeps cache.
	emptyLLMSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeLLMJSON(w, `{"suggestions":[]}`)
	}))
	t.Cleanup(emptyLLMSrv.Close)
	if _, err := env.settings.Save(ctx, llm.Update{
		Enabled: true, BaseURL: emptyLLMSrv.URL + "/v1", ModelID: "m",
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.lib.RequestDiscoverRefresh(ctx, env.aliceID); err != nil {
		t.Fatal(err)
	}
	worker.ProcessPending()
	assertCachedKept("empty suggestions")

	// 5. Open Library returns HTTP 500 during verification: unavailable, NOT empty ready.
	goodLLMSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeLLMJSON(w, `{"suggestions":[{"title":"Picked Book","author":"Pick Author","reason":"Good fit"}]}`)
	}))
	t.Cleanup(goodLLMSrv.Close)
	olErrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(olErrSrv.Close)
	if _, err := env.settings.Save(ctx, llm.Update{
		Enabled: true, BaseURL: goodLLMSrv.URL + "/v1", ModelID: "m",
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.lib.RequestDiscoverRefresh(ctx, env.aliceID); err != nil {
		t.Fatal(err)
	}
	NewWorker(env.lib, env.settings, metadata.NewResolver(metadata.Config{OpenLibraryBase: olErrSrv.URL, HTTPClient: &http.Client{}})).ProcessPending()
	assertCachedKept("ol 500")

	// 6. Undecryptable LLM API key: unavailable, keeps cache.
	if _, err := env.conn.ExecContext(ctx, `UPDATE household_llm_settings SET encrypted_api_key = X'010203' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if err := env.lib.RequestDiscoverRefresh(ctx, env.aliceID); err != nil {
		t.Fatal(err)
	}
	worker.ProcessPending()
	assertCachedKept("undecryptable key")
}

func TestWorkerLifecycleAndNilNotify(t *testing.T) {
	t.Parallel()
	var nilWorker *Worker
	nilWorker.Notify()

	ctx := context.Background()
	env := newTestEnv(t)
	done := make(chan struct{}, 1)
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeLLMJSON(w, `{"suggestions":[{"title":"Fresh Pick","author":"Fresh Author","reason":"Matches mood"}]}`)
		select {
		case done <- struct{}{}:
		default:
		}
	}))
	t.Cleanup(llmSrv.Close)
	olSrv := mockOLServer(t, map[string][]map[string]any{
		"Fresh Pick Fresh Author": {{"key": "/works/OL55W", "title": "Fresh Pick", "author_name": []string{"Fresh Author"}}},
	})
	env.seedHistory(t, env.aliceID, 6)
	if err := env.lib.SetDiscoverStatus(ctx, env.bobID, library.DiscoverStatusInsufficientHistory, "", 0, library.DiscoverRequest{}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.settings.Save(ctx, llm.Update{
		Enabled: true, BaseURL: llmSrv.URL + "/v1", ModelID: "m",
	}); err != nil {
		t.Fatal(err)
	}

	worker := NewWorker(env.lib, env.settings, metadata.NewResolver(metadata.Config{OpenLibraryBase: olSrv.URL, HTTPClient: &http.Client{}}))
	worker.Start()
	defer worker.Stop()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for startup discover run")
	}
	worker.Notify()
}

func TestMatchOpenLibraryVariants(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		wantTitle  string
		wantAuthor string
		gotTitle   string
		gotAuthors []string
		wantMatch  bool
	}{
		{"ol subtitle", "Dune", "Frank Herbert", "Dune: Special Edition", []string{"Frank Herbert"}, true},
		{"llm subtitle", "The Fifth Season: A Novel", "N.K. Jemisin", "The Fifth Season", []string{"N. K. Jemisin"}, true},
		{"collapsed initials", "The Fifth Season", "N. K. Jemisin", "The Fifth Season", []string{"NK Jemisin"}, true},
		{"triple initials", "The Hobbit", "J. R. R. Tolkien", "Hobbit", []string{"J.R.R. Tolkien"}, true},
		{"prefix title rejected", "Dune", "Frank Herbert", "Dune Messiah", []string{"Frank Herbert"}, false},
		{"different subtitles rejected", "Star Wars: A New Hope", "George Lucas", "Star Wars: The Empire Strikes Back", []string{"George Lucas"}, false},
		{"unrelated title rejected", "Dune", "Frank Herbert", "Foundation", []string{"Frank Herbert"}, false},
		{"wrong initial rejected", "The Fifth Season", "N.K. Jemisin", "The Fifth Season", []string{"N.M. Jemisin"}, false},
		{"wrong author rejected", "Dune", "Frank Herbert", "Dune", []string{"Brian Herbert"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := metadata.MatchOpenLibrary(tc.wantTitle, tc.wantAuthor, []library.CandidateBook{
				{Title: tc.gotTitle, Authors: tc.gotAuthors, OpenLibraryWorkKey: "/works/OL1W", Source: "openlibrary"},
			})
			if ok != tc.wantMatch {
				t.Fatalf("matchOpenLibrary(%q, %q) vs (%q, %v): ok = %v, want %v (got %+v)", tc.wantTitle, tc.wantAuthor, tc.gotTitle, tc.gotAuthors, ok, tc.wantMatch, got)
			}
		})
	}
}

func TestWorkerPartialAndLoggedFailures(t *testing.T) {
	// Not parallel: captures process-global log output.
	ctx := context.Background()
	env := newTestEnv(t)
	env.seedHistory(t, env.aliceID, 6)
	if err := env.lib.SetDiscoverStatus(ctx, env.bobID, library.DiscoverStatusInsufficientHistory, "", 0, library.DiscoverRequest{}); err != nil {
		t.Fatal(err)
	}

	var logBuf bytes.Buffer
	prevOut := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(prevOut)

	var llmBody string
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeLLMJSON(w, llmBody)
	}))
	t.Cleanup(llmSrv.Close)
	olSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("q") {
		case "Broken Pick Good Author":
			http.Error(w, "OL_BODY_SECRET", http.StatusInternalServerError)
		case "Good Pick Good Author":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"docs": []map[string]any{{"key": "/works/OLGOODW", "title": "Good Pick", "author_name": []string{"Good Author"}}},
			})
		default:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"docs": []map[string]any{}})
		}
	}))
	t.Cleanup(olSrv.Close)

	if _, err := env.settings.Save(ctx, llm.Update{Enabled: true, BaseURL: llmSrv.URL + "/v1", ModelID: "m", APIKey: ptrStr("sk-llm-log-secret")}); err != nil {
		t.Fatal(err)
	}
	worker := NewWorker(env.lib, env.settings, metadata.NewResolver(metadata.Config{OpenLibraryBase: olSrv.URL, HTTPClient: &http.Client{}}))

	// 1. One failing OL lookup with another verified -> ready with survivor; error logged without body/secrets.
	llmBody = `{"suggestions":[{"title":"Broken Pick","author":"Good Author","reason":"Fails"},{"title":"Good Pick","author":"Good Author","reason":"Survives"}]}`
	logBuf.Reset()
	worker.ProcessPending()
	rail, err := env.lib.GetDiscoverRail(ctx, env.aliceID)
	if err != nil {
		t.Fatal(err)
	}
	if rail.Status != library.DiscoverStatusReady || len(rail.Candidates) != 1 || rail.Candidates[0].Title != "Good Pick" {
		t.Fatalf("partial failure: want ready with Good Pick, got %+v", rail)
	}
	if logs := logBuf.String(); !strings.Contains(logs, env.aliceID) || !strings.Contains(logs, "open library search") ||
		strings.Contains(logs, "OL_BODY_SECRET") || strings.Contains(logs, "sk-llm-log-secret") {
		t.Fatalf("unexpected partial failure logs: %q", logs)
	}

	// 2. All OL lookups failing -> unavailable, keeps prior survivor.
	llmBody = `{"suggestions":[{"title":"Broken Pick","author":"Good Author","reason":"Fails"}]}`
	if err := env.lib.RequestDiscoverRefresh(ctx, env.aliceID); err != nil {
		t.Fatal(err)
	}
	logBuf.Reset()
	worker.ProcessPending()
	rail, err = env.lib.GetDiscoverRail(ctx, env.aliceID)
	if err != nil {
		t.Fatal(err)
	}
	if rail.Status != library.DiscoverStatusUnavailable || len(rail.Candidates) != 1 || rail.Candidates[0].Title != "Good Pick" {
		t.Fatalf("all failed: want unavailable preserving Good Pick, got %+v", rail)
	}
	if _, lastErr := env.discoverState(t, env.aliceID); lastErr != resolverSearchError {
		t.Fatalf("all failed last_error = %q, want %q", lastErr, resolverSearchError)
	}
	if logs := logBuf.String(); !strings.Contains(logs, env.aliceID) || strings.Contains(logs, "OL_BODY_SECRET") {
		t.Fatalf("unexpected all-failed logs: %q", logs)
	}

	// 3. Zero verified with no OL errors -> ready empty.
	llmBody = `{"suggestions":[{"title":"Hallucinated Title","author":"Nobody","reason":"Made up"}]}`
	if err := env.lib.RequestDiscoverRefresh(ctx, env.aliceID); err != nil {
		t.Fatal(err)
	}
	worker.ProcessPending()
	rail, err = env.lib.GetDiscoverRail(ctx, env.aliceID)
	if err != nil {
		t.Fatal(err)
	}
	if rail.Status != library.DiscoverStatusReady || len(rail.Candidates) != 0 {
		t.Fatalf("zero verified no errors: want ready empty, got %+v", rail)
	}

	// 4. LLM HTTP 401 -> unavailable and logged with user ID + redacted message, never key/prompt/body.
	errLLMSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"RAW_LLM_BODY sk-llm-log-secret"}`, http.StatusUnauthorized)
	}))
	t.Cleanup(errLLMSrv.Close)
	if _, err := env.settings.Save(ctx, llm.Update{Enabled: true, BaseURL: errLLMSrv.URL + "/v1", ModelID: "m"}); err != nil {
		t.Fatal(err)
	}
	if err := env.lib.RequestDiscoverRefresh(ctx, env.aliceID); err != nil {
		t.Fatal(err)
	}
	logBuf.Reset()
	worker.ProcessPending()
	if status, _ := env.discoverState(t, env.aliceID); status != library.DiscoverStatusUnavailable {
		t.Fatalf("llm 401 status = %q, want unavailable", status)
	}
	if logs := logBuf.String(); !strings.Contains(logs, env.aliceID) || !strings.Contains(logs, "rejected the API key") ||
		strings.Contains(logs, "sk-llm-log-secret") || strings.Contains(logs, "RAW_LLM_BODY") || strings.Contains(logs, "PRIVATE_REFLECTION_SECRET") {
		t.Fatalf("unexpected llm 401 logs: %q", logs)
	}
}

func TestWorkerBoundsSuggestionsAndReason(t *testing.T) {
	// Not parallel: other tests in this package capture process-global log output.
	ctx := context.Background()
	env := newTestEnv(t)
	env.seedHistory(t, env.aliceID, 6)
	if err := env.lib.SetDiscoverStatus(ctx, env.bobID, library.DiscoverStatusInsufficientHistory, "", 0, library.DiscoverRequest{}); err != nil {
		t.Fatal(err)
	}
	var items []string
	for i := 0; i < 100; i++ {
		items = append(items, fmt.Sprintf(`{"title":"Book %d","author":"Auth","reason":"%s"}`, i, strings.Repeat("é", 300)))
	}
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeLLMJSON(w, `{"suggestions":[`+strings.Join(items, ",")+`]}`)
	}))
	t.Cleanup(llmSrv.Close)
	var searches atomic.Int32
	olSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := searches.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{"docs": []map[string]any{{"key": "/works/OL1W", "title": "Book 0", "author_name": []string{"Auth"}}}})
			return
		}
		_, _ = w.Write([]byte(`{"docs":[]}`))
	}))
	t.Cleanup(olSrv.Close)
	if _, err := env.settings.Save(ctx, llm.Update{Enabled: true, BaseURL: llmSrv.URL + "/v1", ModelID: "m"}); err != nil {
		t.Fatal(err)
	}
	NewWorker(env.lib, env.settings, metadata.NewResolver(metadata.Config{OpenLibraryBase: olSrv.URL, HTTPClient: &http.Client{}})).ProcessPending()
	if got := searches.Load(); got > discoverSuggestionCount {
		t.Fatalf("searches = %d, want <= %d", got, discoverSuggestionCount)
	}
	rail, err := env.lib.GetDiscoverRail(ctx, env.aliceID)
	if err != nil || len(rail.Candidates) != 1 {
		t.Fatalf("rail = %+v err=%v", rail, err)
	}
	if n := utf8.RuneCountInString(rail.Candidates[0].Reason); n != discoverReasonMaxRunes || !utf8.ValidString(rail.Candidates[0].Reason) {
		t.Fatalf("reason runes = %d valid=%v", n, utf8.ValidString(rail.Candidates[0].Reason))
	}
}

func TestWorkerUserTimeoutKeepsCandidates(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	env.seedHistory(t, env.aliceID, 6)
	if err := env.lib.SetDiscoverStatus(ctx, env.bobID, library.DiscoverStatusInsufficientHistory, "", 0, library.DiscoverRequest{}); err != nil {
		t.Fatal(err)
	}
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeLLMJSON(w, `{"suggestions":[{"title":"Good Pick","author":"Good Author","reason":"r"}]}`)
	}))
	t.Cleanup(llmSrv.Close)
	var hang atomic.Bool
	olSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hang.Load() {
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"docs": []map[string]any{{"key": "/works/OLGOODW", "title": "Good Pick", "author_name": []string{"Good Author"}}}})
	}))
	t.Cleanup(olSrv.Close)
	if _, err := env.settings.Save(ctx, llm.Update{Enabled: true, BaseURL: llmSrv.URL + "/v1", ModelID: "m"}); err != nil {
		t.Fatal(err)
	}
	worker := NewWorker(env.lib, env.settings, metadata.NewResolver(metadata.Config{OpenLibraryBase: olSrv.URL, HTTPClient: &http.Client{}}))
	worker.ProcessPending()
	hang.Store(true)
	worker.userTimeout = 100 * time.Millisecond
	if err := env.lib.RequestDiscoverRefresh(ctx, env.aliceID); err != nil {
		t.Fatal(err)
	}
	worker.ProcessPending()
	rail, err := env.lib.GetDiscoverRail(ctx, env.aliceID)
	if err != nil {
		t.Fatal(err)
	}
	if rail.Status != library.DiscoverStatusUnavailable || len(rail.Candidates) != 1 {
		t.Fatalf("want unavailable with prior candidate, got %+v", rail)
	}
	if _, lastErr := env.discoverState(t, env.aliceID); lastErr != discoverTimeoutError {
		t.Fatalf("last_error = %q", lastErr)
	}
}

func TestDiscoverPreservesCacheOnSearchErrorWithOnlyExcludedMatches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := newTestEnv(t)
	env.seedHistory(t, env.aliceID, 6)
	if err := env.lib.SetDiscoverStatus(ctx, env.bobID, library.DiscoverStatusInsufficientHistory, "", 0, library.DiscoverRequest{}); err != nil {
		t.Fatalf("set bob status: %v", err)
	}

	// Dismiss one valid book for Alice before caching her current rail.
	if err := env.lib.ReplaceDiscoverCandidates(ctx, env.aliceID, []library.DiscoverCandidate{
		{Title: "Dismissed Pick", Authors: []string{"Skip Author"}, OpenLibraryWorkKey: "/works/OL999W", Reason: "old"},
	}, 6, library.DiscoverRequest{}); err != nil {
		t.Fatalf("seed dismissed candidate: %v", err)
	}
	seeded, err := env.lib.GetDiscoverRail(ctx, env.aliceID)
	if err != nil {
		t.Fatalf("get seeded rail: %v", err)
	}
	if err := env.lib.DismissDiscoverCandidate(ctx, env.aliceID, seeded.Candidates[0].ID); err != nil {
		t.Fatalf("dismiss candidate: %v", err)
	}

	// Seed the cached rail and backdate generated_at so any overwrite is unambiguous.
	if err := env.lib.ReplaceDiscoverCandidates(ctx, env.aliceID, []library.DiscoverCandidate{
		{Title: "Cached Keep", Authors: []string{"Keep Author"}, OpenLibraryWorkKey: "/works/OLKEEPW", Reason: "Keep me"},
	}, 6, library.DiscoverRequest{}); err != nil {
		t.Fatalf("seed cached candidate: %v", err)
	}
	origGenAt := time.Now().Add(-time.Hour).UnixMilli()
	if _, err := env.conn.ExecContext(ctx, `UPDATE discover_state SET generated_at = ? WHERE user_id = ?`, origGenAt, env.aliceID); err != nil {
		t.Fatalf("backdate generated_at: %v", err)
	}

	var llmBody string
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeLLMJSON(w, llmBody)
	}))
	t.Cleanup(llmSrv.Close)
	var failEligible atomic.Bool
	failEligible.Store(true)
	olSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		switch q {
		case "Broken Eligible Some Author":
			if failEligible.Load() {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"docs": []map[string]any{}})
		case "Read Book 1 Author 1":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"docs": []map[string]any{{"key": "/works/OL100W", "title": "Read Book 1", "author_name": []string{"Author 1"}}},
			})
		case "Dismissed Pick Skip Author":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"docs": []map[string]any{{"key": "/works/OL999W", "title": "Dismissed Pick", "author_name": []string{"Skip Author"}}},
			})
		case "Surviving Pick Fresh Author":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"docs": []map[string]any{{"key": "/works/OL500W", "title": "Surviving Pick", "author_name": []string{"Fresh Author"}}},
			})
		default:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"docs": []map[string]any{}})
		}
	}))
	t.Cleanup(olSrv.Close)
	if _, err := env.settings.Save(ctx, llm.Update{Enabled: true, BaseURL: llmSrv.URL + "/v1", ModelID: "m"}); err != nil {
		t.Fatalf("save llm settings: %v", err)
	}
	worker := NewWorker(env.lib, env.settings, metadata.NewResolver(metadata.Config{OpenLibraryBase: olSrv.URL, HTTPClient: &http.Client{}}))

	// 1. Failing OL search + OL matches only for owned/dismissed works -> unavailable, cache and generated_at untouched.
	llmBody = `{"suggestions":[
		{"title":"Broken Eligible","author":"Some Author","reason":"Fails OL"},
		{"title":"Read Book 1","author":"Author 1","reason":"Owned"},
		{"title":"Dismissed Pick","author":"Skip Author","reason":"Dismissed"}
	]}`
	if err := env.lib.RequestDiscoverRefresh(ctx, env.aliceID); err != nil {
		t.Fatalf("request refresh 1: %v", err)
	}
	worker.ProcessPending()
	rail, err := env.lib.GetDiscoverRail(ctx, env.aliceID)
	if err != nil {
		t.Fatalf("get rail 1: %v", err)
	}
	if rail.Status != library.DiscoverStatusUnavailable || rail.GeneratedAt == nil || *rail.GeneratedAt != origGenAt ||
		len(rail.Candidates) != 1 || rail.Candidates[0].Title != "Cached Keep" {
		t.Fatalf("search error with only excluded matches: want unavailable preserving Cached Keep and generated_at=%d, got %+v", origGenAt, rail)
	}
	if status, lastErr := env.discoverState(t, env.aliceID); status != library.DiscoverStatusUnavailable || lastErr != resolverSearchError {
		t.Fatalf("discover_state = (%q, %q), want (%q, %q)", status, lastErr, library.DiscoverStatusUnavailable, resolverSearchError)
	}

	// 2. Failing OL search + excluded matches + one surviving match -> ready with survivor, generated_at updated.
	llmBody = `{"suggestions":[
		{"title":"Broken Eligible","author":"Some Author","reason":"Fails OL"},
		{"title":"Read Book 1","author":"Author 1","reason":"Owned"},
		{"title":"Surviving Pick","author":"Fresh Author","reason":"Eligible"}
	]}`
	if err := env.lib.RequestDiscoverRefresh(ctx, env.aliceID); err != nil {
		t.Fatalf("request refresh 2: %v", err)
	}
	worker.ProcessPending()
	rail, err = env.lib.GetDiscoverRail(ctx, env.aliceID)
	if err != nil {
		t.Fatalf("get rail 2: %v", err)
	}
	if rail.Status != library.DiscoverStatusReady || rail.GeneratedAt == nil || *rail.GeneratedAt == origGenAt ||
		len(rail.Candidates) != 1 || rail.Candidates[0].Title != "Surviving Pick" {
		t.Fatalf("search error with survivor: want ready with Surviving Pick and updated generated_at, got %+v", rail)
	}

	// 3. No OL search errors + only excluded matches -> ready empty (existing behavior unchanged).
	failEligible.Store(false)
	llmBody = `{"suggestions":[
		{"title":"Broken Eligible","author":"Some Author","reason":"No match"},
		{"title":"Read Book 1","author":"Author 1","reason":"Owned"},
		{"title":"Dismissed Pick","author":"Skip Author","reason":"Dismissed"}
	]}`
	if err := env.lib.RequestDiscoverRefresh(ctx, env.aliceID); err != nil {
		t.Fatalf("request refresh 3: %v", err)
	}
	worker.ProcessPending()
	rail, err = env.lib.GetDiscoverRail(ctx, env.aliceID)
	if err != nil {
		t.Fatalf("get rail 3: %v", err)
	}
	if rail.Status != library.DiscoverStatusReady || len(rail.Candidates) != 0 {
		t.Fatalf("no search error with only excluded matches: want ready empty, got %+v", rail)
	}
	if status, lastErr := env.discoverState(t, env.aliceID); status != library.DiscoverStatusReady || lastErr != "" {
		t.Fatalf("discover_state 3 = (%q, %q), want (ready, \"\")", status, lastErr)
	}
}

func (e *testEnv) isDue(t *testing.T, userID string) bool {
	t.Helper()
	due, err := e.lib.ListDueDiscoverUsers(context.Background())
	if err != nil {
		t.Fatalf("list due: %v", err)
	}
	for _, u := range due {
		if u.UserID == userID {
			return true
		}
	}
	return false
}

func (e *testEnv) updateFirstReadMoodAndRefresh(userID, mood string) error {
	ctx := context.Background()
	var workID string
	if err := e.conn.QueryRowContext(ctx, `SELECT id FROM works WHERE title = 'Read Book 1'`).Scan(&workID); err != nil {
		return fmt.Errorf("find Read Book 1: %w", err)
	}
	if _, err := e.lib.UpsertUserState(ctx, userID, workID, library.UserStateInput{
		Impression: &library.Impression{
			Moods:   []string{mood},
			Pace:    ptrStr("medium"),
			Worked:  []string{"ideas"},
			Dragged: []string{"pacing"},
			Keep:    ptrStr("reread"),
		},
	}); err != nil {
		return fmt.Errorf("update mood: %w", err)
	}
	if err := e.lib.RequestDiscoverRefresh(ctx, userID); err != nil {
		return fmt.Errorf("request mid-generation refresh: %w", err)
	}
	return nil
}

func decodeLLMUserPrompt(t *testing.T, r *http.Request) string {
	t.Helper()
	var body struct {
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		t.Errorf("decode llm body: %v", err)
		return ""
	}
	if len(body.Messages) < 2 {
		return ""
	}
	return body.Messages[1].Content
}

func recvPrompt(t *testing.T, ch <-chan string, label string) string {
	t.Helper()
	select {
	case p := <-ch:
		return p
	default:
		t.Fatalf("missing captured prompt for %s", label)
		return ""
	}
}

func TestWorkerMidGenerationRefreshSurvivesSuccess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		initialRefresh bool
	}{
		{"after initial request", true},
		{"after no-request run", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			env := newTestEnv(t)
			env.seedHistory(t, env.aliceID, 6)
			if err := env.lib.SetDiscoverStatus(ctx, env.bobID, library.DiscoverStatusInsufficientHistory, "", 0, library.DiscoverRequest{}); err != nil {
				t.Fatal(err)
			}
			if tc.initialRefresh {
				if err := env.lib.RequestDiscoverRefresh(ctx, env.aliceID); err != nil {
					t.Fatal(err)
				}
			}

			var call atomic.Int32
			prompts := make(chan string, 4)
			llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := call.Add(1)
				prompts <- decodeLLMUserPrompt(t, r)
				if n == 1 {
					if err := env.updateFirstReadMoodAndRefresh(env.aliceID, "hopeful"); err != nil {
						t.Errorf("mid-generation refresh: %v", err)
						http.Error(w, err.Error(), http.StatusInternalServerError)
						return
					}
					writeLLMJSON(w, `{"suggestions":[{"title":"First Run Pick","author":"First Author","reason":"first"}]}`)
					return
				}
				writeLLMJSON(w, `{"suggestions":[{"title":"Second Run Pick","author":"Second Author","reason":"second"}]}`)
			}))
			t.Cleanup(llmSrv.Close)
			olSrv := mockOLServer(t, map[string][]map[string]any{
				"First Run Pick First Author":   {{"key": "/works/OLFIRSTW", "title": "First Run Pick", "author_name": []string{"First Author"}}},
				"Second Run Pick Second Author": {{"key": "/works/OLSECONDW", "title": "Second Run Pick", "author_name": []string{"Second Author"}}},
			})
			if _, err := env.settings.Save(ctx, llm.Update{Enabled: true, BaseURL: llmSrv.URL + "/v1", ModelID: "m"}); err != nil {
				t.Fatal(err)
			}
			worker := NewWorker(env.lib, env.settings, metadata.NewResolver(metadata.Config{OpenLibraryBase: olSrv.URL, HTTPClient: &http.Client{}}))

			// Run 1 finishes with First Run Pick, but mid-generation refresh must stay pending and due.
			worker.ProcessPending()
			rail, err := env.lib.GetDiscoverRail(ctx, env.aliceID)
			if err != nil {
				t.Fatal(err)
			}
			if rail.Status != library.DiscoverStatusPending || len(rail.Candidates) != 1 || rail.Candidates[0].Title != "First Run Pick" {
				t.Fatalf("after run 1: want pending with First Run Pick, got %+v", rail)
			}
			if !env.isDue(t, env.aliceID) {
				t.Fatal("expected Alice to remain due after mid-generation refresh")
			}

			// Run 2 reads the newer profile (mood "hopeful") and fulfills the refresh.
			worker.ProcessPending()
			if call.Load() != 2 {
				t.Fatalf("llm calls = %d, want 2", call.Load())
			}
			p1 := recvPrompt(t, prompts, "run 1")
			p2 := recvPrompt(t, prompts, "run 2")
			if !strings.Contains(p1, "reflective") || strings.Contains(p1, "hopeful") {
				t.Fatalf("run 1 prompt should have pre-refresh mood: %s", p1)
			}
			if !strings.Contains(p2, "hopeful") {
				t.Fatalf("run 2 prompt missing updated mood: %s", p2)
			}
			rail, err = env.lib.GetDiscoverRail(ctx, env.aliceID)
			if err != nil {
				t.Fatal(err)
			}
			if rail.Status != library.DiscoverStatusReady || len(rail.Candidates) != 1 || rail.Candidates[0].Title != "Second Run Pick" {
				t.Fatalf("after run 2: want ready with Second Run Pick, got %+v", rail)
			}
			if env.isDue(t, env.aliceID) {
				t.Fatal("expected Alice not to be due after run 2 fulfilled refresh")
			}
		})
	}
}

func TestWorkerMidGenerationRefreshSurvivesStatusOnlyPaths(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"unavailable", "timeout", "partial-search-fallback"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			env := newTestEnv(t)
			env.seedHistory(t, env.aliceID, 6)
			if err := env.lib.SetDiscoverStatus(ctx, env.bobID, library.DiscoverStatusInsufficientHistory, "", 0, library.DiscoverRequest{}); err != nil {
				t.Fatal(err)
			}
			if err := env.lib.ReplaceDiscoverCandidates(ctx, env.aliceID, []library.DiscoverCandidate{
				{Title: "Cached Keep", Authors: []string{"Keep Author"}, OpenLibraryWorkKey: "/works/OLKEEPW", Reason: "keep"},
			}, 6, library.DiscoverRequest{}); err != nil {
				t.Fatal(err)
			}
			origGenAt := time.Now().Add(-time.Hour).UnixMilli()
			if _, err := env.conn.ExecContext(ctx, `UPDATE discover_state SET generated_at = ? WHERE user_id = ?`, origGenAt, env.aliceID); err != nil {
				t.Fatal(err)
			}
			if err := env.lib.RequestDiscoverRefresh(ctx, env.aliceID); err != nil {
				t.Fatal(err)
			}

			var llmCall atomic.Int32
			prompts := make(chan string, 4)
			llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := llmCall.Add(1)
				prompts <- decodeLLMUserPrompt(t, r)
				if n == 2 {
					writeLLMJSON(w, `{"suggestions":[{"title":"Second Run Pick","author":"Second Author","reason":"second"}]}`)
					return
				}
				switch mode {
				case "unavailable":
					if err := env.updateFirstReadMoodAndRefresh(env.aliceID, "hopeful"); err != nil {
						t.Errorf("mid-generation refresh: %v", err)
					}
					http.Error(w, "upstream boom", http.StatusInternalServerError)
				case "timeout":
					writeLLMJSON(w, `{"suggestions":[{"title":"Slow Pick","author":"Slow Author","reason":"slow"}]}`)
				case "partial-search-fallback":
					if err := env.updateFirstReadMoodAndRefresh(env.aliceID, "hopeful"); err != nil {
						t.Errorf("mid-generation refresh: %v", err)
						http.Error(w, err.Error(), http.StatusInternalServerError)
						return
					}
					writeLLMJSON(w, `{"suggestions":[{"title":"Broken Pick","author":"Bad Author","reason":"err"},{"title":"Read Book 1","author":"Author 1","reason":"owned"}]}`)
				}
			}))
			t.Cleanup(llmSrv.Close)

			olSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Query().Get("q") {
				case "Slow Pick Slow Author":
					if err := env.updateFirstReadMoodAndRefresh(env.aliceID, "hopeful"); err != nil {
						t.Errorf("mid-generation refresh: %v", err)
						http.Error(w, err.Error(), http.StatusInternalServerError)
						return
					}
					<-r.Context().Done()
				case "Broken Pick Bad Author":
					http.Error(w, "boom", http.StatusInternalServerError)
				case "Read Book 1 Author 1":
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{"docs": []map[string]any{
						{"key": "/works/OL100W", "title": "Read Book 1", "author_name": []string{"Author 1"}},
					}})
				case "Second Run Pick Second Author":
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{"docs": []map[string]any{
						{"key": "/works/OLSECONDW", "title": "Second Run Pick", "author_name": []string{"Second Author"}},
					}})
				default:
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{"docs": []map[string]any{}})
				}
			}))
			t.Cleanup(olSrv.Close)

			if _, err := env.settings.Save(ctx, llm.Update{Enabled: true, BaseURL: llmSrv.URL + "/v1", ModelID: "m"}); err != nil {
				t.Fatal(err)
			}
			worker := NewWorker(env.lib, env.settings, metadata.NewResolver(metadata.Config{OpenLibraryBase: olSrv.URL, HTTPClient: &http.Client{}}))
			if mode == "timeout" {
				worker.userTimeout = 100 * time.Millisecond
			}

			// Run 1 fails/times out/falls back, but preserves cache, generated_at, and the newer pending refresh.
			worker.ProcessPending()
			rail, err := env.lib.GetDiscoverRail(ctx, env.aliceID)
			if err != nil {
				t.Fatal(err)
			}
			if rail.Status != library.DiscoverStatusPending || rail.GeneratedAt == nil || *rail.GeneratedAt != origGenAt ||
				len(rail.Candidates) != 1 || rail.Candidates[0].Title != "Cached Keep" {
				t.Fatalf("after run 1 (%s): want pending keeping Cached Keep and generated_at=%d, got %+v", mode, origGenAt, rail)
			}
			if status, lastErr := env.discoverState(t, env.aliceID); status != library.DiscoverStatusPending || lastErr != "" {
				t.Fatalf("after run 1 (%s): discover_state = (%q, %q), want (pending, \"\")", mode, status, lastErr)
			}
			if !env.isDue(t, env.aliceID) {
				t.Fatalf("after run 1 (%s): expected Alice to remain due", mode)
			}

			// Run 2 fulfills the newer refresh using the updated profile.
			worker.userTimeout = discoverUserTimeout
			worker.ProcessPending()
			if llmCall.Load() != 2 {
				t.Fatalf("run 2 (%s): calls=%d, want 2", mode, llmCall.Load())
			}
			p1 := recvPrompt(t, prompts, mode+" run 1")
			p2 := recvPrompt(t, prompts, mode+" run 2")
			if !strings.Contains(p1, "reflective") || strings.Contains(p1, "hopeful") {
				t.Fatalf("run 1 (%s) prompt should have pre-refresh mood: %s", mode, p1)
			}
			if !strings.Contains(p2, "hopeful") {
				t.Fatalf("run 2 (%s) prompt missing updated mood: %s", mode, p2)
			}
			rail, err = env.lib.GetDiscoverRail(ctx, env.aliceID)
			if err != nil {
				t.Fatal(err)
			}
			if rail.Status != library.DiscoverStatusReady || len(rail.Candidates) != 1 || rail.Candidates[0].Title != "Second Run Pick" {
				t.Fatalf("after run 2 (%s): want ready with Second Run Pick, got %+v", mode, rail)
			}
			if env.isDue(t, env.aliceID) {
				t.Fatalf("after run 2 (%s): expected Alice not to be due", mode)
			}
		})
	}
}
