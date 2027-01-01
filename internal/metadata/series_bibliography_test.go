package metadata

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/llm"
	"github.com/jduncan-rva/onshelf/internal/secretkey"
)

func seriesFixture(t *testing.T, resolver *Resolver) (*Enricher, *sql.DB, string, string, string) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	user, err := auth.NewStore(conn).SetupAdmin(ctx, "reader@example.test", "Reader", "password123")
	if err != nil {
		t.Fatal(err)
	}
	store := library.NewStore(conn, filepath.Join(dir, "covers"))
	pos := 1.0
	work, err := store.CreateWork(ctx, user.ID, library.CreateWorkInput{
		Title: "The Beginning", Authors: []string{"A. Writer"}, SeriesName: "Example Saga", SeriesPosition: &pos, Status: "tbr",
	})
	if err != nil {
		t.Fatal(err)
	}
	e := NewEnricher(store, resolver)
	return e, conn, work.Series[0].ID, dir, user.ID
}

type storedSeriesVolume struct {
	position                             int
	title, isbn, hardcoverID, openLibKey string
}

func assertSeriesVolumes(t *testing.T, conn *sql.DB, id string, want ...storedSeriesVolume) {
	t.Helper()
	rows, err := conn.Query(`SELECT position, title, isbn13, hardcover_book_id, openlibrary_work_key FROM series_volumes WHERE series_id = ? ORDER BY position`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []storedSeriesVolume
	for rows.Next() {
		var v storedSeriesVolume
		if err := rows.Scan(&v.position, &v.title, &v.isbn, &v.hardcoverID, &v.openLibKey); err != nil {
			t.Fatal(err)
		}
		got = append(got, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("stored bibliography = %+v, want %+v", got, want)
	}
}

func TestHardcoverSeriesPersistsOnlyReleasedMainLineVolumes(t *testing.T) {
	t.Parallel()
	const token = "test-hardcover-secret"
	var fail atomic.Bool
	var lookups atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lookups.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+token {
			t.Error("missing Hardcover authorization")
		}
		if fail.Load() {
			fmt.Fprintf(w, `{"errors":[{"message":"temporary failure for %s"}]}`, token)
			return
		}
		fmt.Fprint(w, `{"data":{"series":[{"name":"Example Saga","book_series":[
			{"position":1,"book":{"id":1,"title":"The Beginning","release_year":2015,"contributions":[{"author":{"name":"A. Writer"}}]}},
			{"position":2,"book":{"id":2,"title":"The Sequel","release_date":"2016-08-16","release_year":2016,
				"contributions":[{"author":{"name":"A. Writer"}}],"editions":[{"isbn_13":"9780316229265"}]}},
			{"position":2.5,"book":{"id":3,"title":"Novella","release_year":2016}},
			{"position":3,"book":{"id":4,"title":"Omnibus","compilation":true,"release_year":2016}},
			{"position":4,"book":{"id":5,"title":"Future Book","release_date":"2999-01-01","release_year":2999}}
		]}]}}`)
	}))
	t.Cleanup(srv.Close)
	e, conn, id, _, aliceID := seriesFixture(t, NewResolver(Config{HardcoverURL: srv.URL, HardcoverToken: token, HTTPClient: srv.Client()}))
	want := []storedSeriesVolume{
		{1, "The Beginning", "", "1", ""},
		{2, "The Sequel", "9780316229265", "2", ""},
	}

	ctx := context.Background()
	third := 3.0
	if _, err := e.store.CreateWork(ctx, aliceID, library.CreateWorkInput{
		Title: "The Third", Authors: []string{"A. Writer"}, SeriesName: "Example Saga", SeriesPosition: &third, Status: "tbr",
	}); err != nil {
		t.Fatal(err)
	}
	e.processSeriesContext(context.Background())
	assertSeriesVolumes(t, conn, id, want...)

	bob, err := auth.NewStore(conn).CreateUser(ctx, "bob@example.test", "Bob", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	second := 2.0
	if _, err := e.store.CreateWork(ctx, bob.ID, library.CreateWorkInput{
		Title: "Bob's private title", Authors: []string{"A. Writer"}, SeriesName: "Example Saga", SeriesPosition: &second, Status: "tbr",
	}); err != nil {
		t.Fatal(err)
	}
	e.processSeriesContext(context.Background())
	if lookups.Load() != 1 {
		t.Fatalf("Hardcover lookups = %d, want 1 (ready series must not requeue after private membership)", lookups.Load())
	}
	view, err := e.store.GetSeries(ctx, aliceID, id)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(view.MissingPositions, []int{2}) {
		t.Fatalf("Alice's missing slots = %v, want [2]", view.MissingPositions)
	}
	// The reader's missing slot still has the same verified public metadata,
	// not the other account's title.
	assertSeriesVolumes(t, conn, id, want...)

	if err := e.store.QueueSeriesEnrichment(ctx, id); err != nil {
		t.Fatal(err)
	}
	fail.Store(true)
	e.processSeriesContext(context.Background())
	var status, message string
	var attempts int
	var next int64
	if err := conn.QueryRow(`SELECT bibliography_status, bibliography_attempts, bibliography_next_at, bibliography_error
		FROM series WHERE id = ?`, id).Scan(&status, &attempts, &next, &message); err != nil {
		t.Fatal(err)
	}
	if status != "failed" || attempts != 1 || next <= time.Now().UnixMilli() || message == "" || strings.Contains(message, token) {
		t.Fatalf("unexpected retry state (%q, %d, %d, %q)", status, attempts, next, message)
	}
	assertSeriesVolumes(t, conn, id, want...)

	if _, err := conn.Exec(`UPDATE series SET bibliography_next_at = 1 WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	fail.Store(false)
	e.processSeriesContext(context.Background())
	if err := conn.QueryRow(`SELECT bibliography_status FROM series WHERE id = ?`, id).Scan(&status); err != nil || status != "ready" {
		t.Fatalf("retry status = %q, err = %v", status, err)
	}
}

func TestSeriesLLMProposalsRequireOpenLibraryVerification(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/graphql":
			fmt.Fprint(w, `{"data":{"series":[]}}`)
		case "/v1/chat/completions":
			var req struct {
				Messages []struct{ Content string }
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) < 2 {
				t.Errorf("invalid LLM request: %v", err)
			} else {
				for _, want := range []string{"Example Saga", "The Beginning", "A. Writer", `"Position":1`} {
					if !strings.Contains(req.Messages[1].Content, want) {
						t.Errorf("LLM prompt missing %q: %s", want, req.Messages[1].Content)
					}
				}
			}
			content := `{"volumes":[
				{"position":1,"title":"The Beginning","author":"A. Writer"},
                {"position":2,"title":"The Sequel","author":"A. Writer"},
				{"position":2.5,"title":"Side Story","author":"A. Writer"},
				{"position":3,"title":"Imagined Book","author":"A. Writer"},
				{"position":4,"title":"Example Saga Omnibus","author":"A. Writer"},
				{"position":5,"title":"Future Book","author":"A. Writer"}
			]}`
			fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, content)
		case "/search.json":
			fields := strings.Split(r.URL.Query().Get("fields"), ",")
			for _, want := range []string{"key", "title", "author_name", "first_publish_year", "isbn", "number_of_pages_median", "cover_i"} {
				if !slices.Contains(fields, want) {
					t.Errorf("Open Library request does not ask for %q: %v", want, fields)
				}
			}
			switch r.URL.Query().Get("q") {
			case "The Beginning A. Writer":
				fmt.Fprint(w, `{"docs":[{"key":"/works/OL1W","title":"The Beginning","author_name":["A Writer"],"first_publish_year":2015}]}`)
			case "The Sequel A. Writer":
				fmt.Fprint(w, `{"docs":[{"key":"/works/OL2W","title":"The Sequel: An Adventure","author_name":["A Writer"],"first_publish_year":2016,"isbn":["9780316229265"],"cover_i":7}]}`)
			case "Imagined Book A. Writer":
				fmt.Fprint(w, `{"docs":[{"key":"/works/OL3W","title":"Imagined Book","author_name":["Someone Else"],"first_publish_year":2016}]}`)
			case "Example Saga Omnibus A. Writer":
				fmt.Fprint(w, `{"docs":[{"key":"/works/OL4W","title":"Example Saga Omnibus","author_name":["A. Writer"],"first_publish_year":2016}]}`)
			case "Future Book A. Writer":
				fmt.Fprint(w, `{"docs":[{"key":"/works/OL5W","title":"Future Book","author_name":["A. Writer"],"first_publish_year":2999}]}`)
			default:
				t.Errorf("unexpected Open Library query: %s", r.URL.RawQuery)
				http.NotFound(w, r)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	e, conn, id, _, _ := seriesFixture(t, NewResolver(Config{
		HardcoverURL: srv.URL + "/graphql", HardcoverToken: "test-token", OpenLibraryBase: srv.URL, HTTPClient: srv.Client(),
	}))
	ctx := context.Background()
	masterKey, err := secretkey.NewMasterKey(bytes.Repeat([]byte{1}, secretkey.Size))
	if err != nil {
		t.Fatal(err)
	}
	settings, err := llm.NewFamilyStore(conn, fixtureFamilyID, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := settings.Save(ctx, llm.Update{Enabled: true, BaseURL: srv.URL + "/v1", ModelID: "test-model"}); err != nil {
		t.Fatal(err)
	}
	e.SeriesSettings = settings
	e.processSeriesContext(context.Background())
	assertSeriesVolumes(t, conn, id,
		storedSeriesVolume{1, "The Beginning", "", "", "/works/OL1W"},
		storedSeriesVolume{2, "The Sequel: An Adventure", "9780316229265", "", "/works/OL2W"},
	)
}

func TestOpenLibrarySearchDistinguishesMissingDocsFromEmpty(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("q") {
		case "missing":
			fmt.Fprint(w, `{}`)
		case "null":
			fmt.Fprint(w, `{"docs":null}`)
		case "empty":
			fmt.Fprint(w, `{"docs":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	resolver := NewResolver(Config{OpenLibraryBase: srv.URL, HTTPClient: srv.Client()})
	for _, query := range []string{"missing", "null", "empty"} {
		results, err := resolver.Search(context.Background(), query)
		if len(results) != 0 || (err != nil) != (query != "empty") {
			t.Errorf("Search(%q) = %v, %v", query, results, err)
		}
	}
}

func TestDisabledEnricherLeavesSeriesPending(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("disabled enrichment contacted %s", r.URL)
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	e, conn, id, _, _ := seriesFixture(t, NewResolver(Config{
		Disabled: true, HardcoverToken: "test-token", HardcoverURL: srv.URL, HTTPClient: srv.Client(),
	}))
	// RunOnce must not process a pending series when enrichment is disabled.
	e.RunOnce(context.Background())
	var status string
	if err := conn.QueryRow(`SELECT bibliography_status FROM series WHERE id = ?`, id).Scan(&status); err != nil || status != "pending" {
		t.Fatalf("disabled series status = %q, err = %v", status, err)
	}
}

func enableSeriesLLM(t *testing.T, conn *sql.DB, baseURL, apiKey string) *llm.Store {
	t.Helper()
	masterKey, err := secretkey.NewMasterKey(bytes.Repeat([]byte{2}, secretkey.Size))
	if err != nil {
		t.Fatal(err)
	}
	settings, err := llm.NewFamilyStore(conn, fixtureFamilyID, masterKey)
	if err != nil {
		t.Fatal(err)
	}
	upd := llm.Update{Enabled: true, BaseURL: baseURL, ModelID: "test-model"}
	if apiKey != "" {
		upd.APIKey = &apiKey
	}
	if _, err := settings.Save(context.Background(), upd); err != nil {
		t.Fatal(err)
	}
	return settings
}

func seedPriorSeriesVolume(t *testing.T, e *Enricher, id string) storedSeriesVolume {
	t.Helper()
	ctx := context.Background()
	pending, err := e.store.ListPendingSeriesEnrichment(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pending {
		if p.ID != id {
			continue
		}
		ok, err := e.store.ApplySeriesEnrichment(ctx, p, []library.SeriesVolume{
			{Position: 1, Title: "Prior Volume", HardcoverBookID: "10"},
		}, nil)
		if err != nil || !ok {
			t.Fatalf("seed ApplySeriesEnrichment = %v, %v", ok, err)
		}
		if err := e.store.QueueSeriesEnrichment(ctx, id); err != nil {
			t.Fatal(err)
		}
		return storedSeriesVolume{position: 1, title: "Prior Volume", hardcoverID: "10"}
	}
	t.Fatalf("pending series %s not found", id)
	return storedSeriesVolume{}
}

func assertSeriesFailed(t *testing.T, conn *sql.DB, id string, secrets ...string) {
	t.Helper()
	var status, message string
	var attempts int
	var next int64
	err := conn.QueryRow(`SELECT bibliography_status, bibliography_attempts, bibliography_next_at, bibliography_error
		FROM series WHERE id = ?`, id).Scan(&status, &attempts, &next, &message)
	if err != nil {
		t.Fatal(err)
	}
	if status != "failed" || attempts != 1 || next <= time.Now().UnixMilli() || message == "" {
		t.Fatalf("unexpected retry state (status=%q, attempts=%d, next=%d, err=%q)", status, attempts, next, message)
	}
	for _, secret := range secrets {
		if secret != "" && strings.Contains(message, secret) {
			t.Fatalf("bibliography_error leaked secret %q: %q", secret, message)
		}
	}
}

func assertSeriesStatus(t *testing.T, conn *sql.DB, id, want string) {
	t.Helper()
	var status, message string
	if err := conn.QueryRow(`SELECT bibliography_status, bibliography_error FROM series WHERE id = ?`, id).Scan(&status, &message); err != nil {
		t.Fatal(err)
	}
	if status != want || message != "" {
		t.Fatalf("series status = %q, error = %q; want %q, empty", status, message, want)
	}
}

func TestSeriesBibliographyHardcoverErrorsPreemptLLM(t *testing.T) {
	t.Parallel()
	const hcToken = "test-hardcover-preempt-secret"
	const llmKey = "sk-llm-preempt-secret"
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"missing_series", http.StatusOK, `{"data":{}}`},
		{"null_series", http.StatusOK, `{"data":{"series":null}}`},
		{"graphql_error", http.StatusOK, fmt.Sprintf(`{"errors":[{"message":"boom for %s"}]}`, hcToken)},
		{"http_503", http.StatusServiceUnavailable, fmt.Sprintf(`upstream unavailable for %s`, hcToken)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var llmCalls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/chat/completions" {
					llmCalls.Add(1)
					http.Error(w, "LLM must not be called", http.StatusInternalServerError)
					return
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			t.Cleanup(srv.Close)
			e, conn, id, _, _ := seriesFixture(t, NewResolver(Config{
				HardcoverURL: srv.URL + "/graphql", HardcoverToken: hcToken, HTTPClient: srv.Client(),
			}))
			prior := seedPriorSeriesVolume(t, e, id)
			e.SeriesSettings = enableSeriesLLM(t, conn, srv.URL+"/v1", llmKey)
			e.processSeriesContext(context.Background())
			if llmCalls.Load() != 0 {
				t.Fatalf("LLM calls = %d, want 0", llmCalls.Load())
			}
			assertSeriesFailed(t, conn, id, hcToken, llmKey)
			assertSeriesVolumes(t, conn, id, prior)
		})
	}
}

func TestSeriesBibliographyHardcoverNegativeMatchesDoNotPersist(t *testing.T) {
	t.Parallel()
	const hcToken = "test-hardcover-anchor-token"
	cases := []struct {
		name string
		body string
	}{
		{
			"position_mismatch",
			`{"data":{"series":[{"name":"Example Saga","book_series":[
				{"position":2,"book":{"id":1,"title":"The Beginning","release_year":2015,"contributions":[{"author":{"name":"A. Writer"}}]}}
			]}]}}`,
		},
		{
			"title_mismatch",
			`{"data":{"series":[{"name":"Example Saga","book_series":[
				{"position":1,"book":{"id":1,"title":"Different Title","release_year":2015,"contributions":[{"author":{"name":"A. Writer"}}]}}
			]}]}}`,
		},
		{
			"author_mismatch",
			`{"data":{"series":[{"name":"Example Saga","book_series":[
				{"position":1,"book":{"id":1,"title":"The Beginning","release_year":2015,"contributions":[{"author":{"name":"Other Author"}}]}}
			]}]}}`,
		},
		{
			"ambiguous_same_name",
			`{"data":{"series":[
				{"name":"Example Saga","book_series":[
					{"position":1,"book":{"id":1,"title":"The Beginning","release_year":2015,"contributions":[{"author":{"name":"A. Writer"}}]}}
				]},
				{"name":"Example Saga","book_series":[
					{"position":1,"book":{"id":2,"title":"The Beginning","release_year":2015,"contributions":[{"author":{"name":"A. Writer"}}]}}
				]}
			]}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var hcCalls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hcCalls.Add(1)
				fmt.Fprint(w, tc.body)
			}))
			t.Cleanup(srv.Close)
			// Leave SeriesSettings nil to isolate negative Hardcover matches from LLM fallback.
			e, conn, id, _, _ := seriesFixture(t, NewResolver(Config{
				HardcoverURL: srv.URL + "/graphql", HardcoverToken: hcToken, HTTPClient: srv.Client(),
			}))
			e.processSeriesContext(context.Background())
			if hcCalls.Load() != 1 {
				t.Fatalf("Hardcover calls = %d, want 1", hcCalls.Load())
			}
			assertSeriesStatus(t, conn, id, "empty")
			assertSeriesVolumes(t, conn, id)
		})
	}
}

func TestSeriesBibliographyLLMFailureAndVerificationErrors(t *testing.T) {
	t.Parallel()
	const llmKey = "sk-test-series-llm-secret"
	cases := []struct {
		name         string
		llmStatus    int
		llmBody      string
		wantOLCalls  int32
		olSecondFail bool
	}{
		{"llm_http_401", http.StatusUnauthorized, fmt.Sprintf(`{"error":"bad key %s"}`, llmKey), 0, false},
		{"llm_http_500", http.StatusInternalServerError, fmt.Sprintf(`{"error":"server boom %s"}`, llmKey), 0, false},
		{"malformed_volumes", http.StatusOK, `{"choices":[{"message":{"content":"{\"volumes\":\"not-an-array\"}"}}]}`, 0, false},
		{"null_volumes", http.StatusOK, `{"choices":[{"message":{"content":"{\"volumes\":null}"}}]}`, 0, false},
		{
			"openlibrary_error_after_verified_candidate",
			http.StatusOK,
			fmt.Sprintf(`{"choices":[{"message":{"content":%q}}]}`, `{"volumes":[{"position":1,"title":"The Beginning","author":"A. Writer"},{"position":2,"title":"The Sequel","author":"A. Writer"}]}`),
			2,
			true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var olCalls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/chat/completions" {
					if r.Header.Get("Authorization") != "Bearer "+llmKey {
						t.Error("missing LLM authorization header")
					}
					w.WriteHeader(tc.llmStatus)
					fmt.Fprint(w, tc.llmBody)
					return
				}
				olCalls.Add(1)
				if tc.olSecondFail && r.URL.Query().Get("q") == "The Sequel A. Writer" {
					http.Error(w, "openlibrary unavailable", http.StatusServiceUnavailable)
					return
				}
				fmt.Fprint(w, `{"docs":[{"key":"/works/OL1W","title":"The Beginning","author_name":["A. Writer"],"first_publish_year":2015}]}`)
			}))
			t.Cleanup(srv.Close)
			e, conn, id, _, _ := seriesFixture(t, NewResolver(Config{OpenLibraryBase: srv.URL, HTTPClient: srv.Client()}))
			prior := seedPriorSeriesVolume(t, e, id)
			e.SeriesSettings = enableSeriesLLM(t, conn, srv.URL+"/v1", llmKey)
			e.processSeriesContext(context.Background())
			if olCalls.Load() != tc.wantOLCalls {
				t.Fatalf("Open Library calls = %d, want %d", olCalls.Load(), tc.wantOLCalls)
			}
			assertSeriesFailed(t, conn, id, llmKey)
			assertSeriesVolumes(t, conn, id, prior)
		})
	}
}

func TestSeriesBibliographyVerificationLimitsAndDeduplication(t *testing.T) {
	t.Parallel()
	totalProposals := maxSeriesProposals + 2
	proposals := make([]seriesProposal, totalProposals)
	byQuery := make(map[string]string, maxSeriesProposals)
	var want []storedSeriesVolume
	for i := 1; i <= totalProposals; i++ {
		title := fmt.Sprintf("Volume %02d", i)
		proposals[i-1] = seriesProposal{Title: title, Author: "A. Writer", Position: float64(i)}
		if i > maxSeriesProposals {
			continue
		}
		q := title + " A. Writer"
		switch i {
		case 1:
			byQuery[q] = fmt.Sprintf(`{"docs":[{"key":"/works/OL1W","title":%q,"author_name":["A. Writer"],"first_publish_year":2015}]}`, title)
			want = append(want, storedSeriesVolume{position: 1, title: title, openLibKey: "/works/OL1W"})
		case 2:
			byQuery[q] = fmt.Sprintf(`{"docs":[{"key":"/works/OL1W","title":%q,"author_name":["A. Writer"],"first_publish_year":2015}]}`, title)
		case 3:
			byQuery[q] = fmt.Sprintf(`{"docs":[{"key":"/works/OL3W","title":%q,"author_name":["A. Writer"]}]}`, title)
		default:
			key := fmt.Sprintf("/works/OL%dW", i)
			byQuery[q] = fmt.Sprintf(`{"docs":[{"key":%q,"title":%q,"author_name":["A. Writer"],"first_publish_year":2016}]}`, key, title)
			want = append(want, storedSeriesVolume{position: i, title: title, openLibKey: key})
		}
	}
	contentBytes, err := json.Marshal(map[string]any{"volumes": proposals})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/chat/completions" {
			fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, string(contentBytes))
			return
		}
		q := r.URL.Query().Get("q")
		mu.Lock()
		queries = append(queries, q)
		mu.Unlock()
		body, ok := byQuery[q]
		if !ok {
			t.Errorf("unexpected Open Library query: %q", q)
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	e, conn, id, _, _ := seriesFixture(t, NewResolver(Config{OpenLibraryBase: srv.URL, HTTPClient: srv.Client()}))
	e.SeriesSettings = enableSeriesLLM(t, conn, srv.URL+"/v1", "")
	e.processSeriesContext(context.Background())
	if len(queries) != maxSeriesProposals {
		t.Fatalf("Open Library queries = %d, want %d (%v)", len(queries), maxSeriesProposals, queries)
	}
	assertSeriesStatus(t, conn, id, "ready")
	assertSeriesVolumes(t, conn, id, want...)
}
