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
	settings, err := llm.NewStore(conn, masterKey)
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
