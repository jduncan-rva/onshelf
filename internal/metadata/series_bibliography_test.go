package metadata

import (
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
)

func seriesFixture(t *testing.T, resolver *Resolver) (*Enricher, *sql.DB, string, string) {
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
		Title: "The Beginning", Authors: []string{"A. Writer"}, SeriesName: "Example Saga", SeriesPosition: &pos,
	})
	if err != nil {
		t.Fatal(err)
	}
	e := NewEnricher(store, resolver)
	t.Cleanup(e.Stop)
	return e, conn, work.Series[0].ID, dir
}

func assertSeriesVolume(t *testing.T, conn *sql.DB, id, title, source, isbn string) {
	t.Helper()
	rows, err := conn.Query(`SELECT position, title, source, isbn13 FROM series_volumes WHERE series_id = ?`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatalf("no volume stored: %v", rows.Err())
	}
	var pos int
	var gotTitle, gotSource, gotISBN string
	if err := rows.Scan(&pos, &gotTitle, &gotSource, &gotISBN); err != nil {
		t.Fatal(err)
	}
	if pos != 2 || gotTitle != title || gotSource != source || gotISBN != isbn || rows.Next() || rows.Err() != nil {
		t.Fatalf("expected only volume 2 (%q, %s, %s); first row was (%d, %q, %s, %s), rows err=%v",
			title, source, isbn, pos, gotTitle, gotSource, gotISBN, rows.Err())
	}
}

func TestHardcoverSeriesPersistsOnlyReleasedMainLineVolumes(t *testing.T) {
	t.Parallel()
	const token = "test-hardcover-secret"
	var fail atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	e, conn, id, _ := seriesFixture(t, NewResolver(Config{HardcoverURL: srv.URL, HardcoverToken: token, HTTPClient: srv.Client()}))
	e.processSeries()
	assertSeriesVolume(t, conn, id, "The Sequel", "hardcover", "9780316229265")

	ctx := context.Background()
	if err := e.store.QueueSeriesEnrichment(ctx, id); err != nil {
		t.Fatal(err)
	}
	fail.Store(true)
	e.processSeries()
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
	assertSeriesVolume(t, conn, id, "The Sequel", "hardcover", "9780316229265")

	if _, err := conn.Exec(`UPDATE series SET bibliography_next_at = 1 WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	fail.Store(false)
	e.processSeries()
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
	e, conn, id, dir := seriesFixture(t, NewResolver(Config{
		HardcoverURL: srv.URL + "/graphql", HardcoverToken: "test-token", OpenLibraryBase: srv.URL, HTTPClient: srv.Client(),
	}))
	ctx := context.Background()
	settings, err := llm.NewStore(ctx, conn, dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := settings.Save(ctx, llm.Update{Enabled: true, BaseURL: srv.URL + "/v1", ModelID: "test-model"}); err != nil {
		t.Fatal(err)
	}
	e.SeriesSettings = settings
	e.processSeries()
	assertSeriesVolume(t, conn, id, "The Sequel: An Adventure", "openlibrary", "9780316229265")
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
	e, conn, id, _ := seriesFixture(t, NewResolver(Config{
		Disabled: true, HardcoverToken: "test-token", HardcoverURL: srv.URL, HTTPClient: srv.Client(),
	}))
	// Start must not run the loop even with a pending series and valid provider.
	// Cancel on a short deadline so a regression cannot strand the test.
	ctx, cancel := context.WithTimeout(e.ctx, time.Second)
	defer cancel()
	e.ctx = ctx
	e.Start()
	e.wg.Wait()
	var status string
	if err := conn.QueryRow(`SELECT bibliography_status FROM series WHERE id = ?`, id).Scan(&status); err != nil || status != "pending" {
		t.Fatalf("disabled series status = %q, err = %v", status, err)
	}
}
