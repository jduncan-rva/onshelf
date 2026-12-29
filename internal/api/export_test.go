package api

import (
	"bytes"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/metadata"
)

func TestExportRoutes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	srv := newTestServer(Config{
		Auth:     auth.NewStore(conn),
		Library:  library.NewStore(conn, filepath.Join(dir, "covers")),
		Resolver: metadata.NewResolver(metadata.Config{Disabled: true}),
	})
	serve := func(req *http.Request) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	setup := httptest.NewRequest("POST", "/api/v1/auth/setup", bytes.NewBufferString(`{"email":"e@example.test","display_name":"E","password":"password123"}`))
	setup.Header.Set("Content-Type", "application/json")
	setupRec := serve(setup)
	if setupRec.Code != http.StatusCreated {
		t.Fatalf("setup = %d", setupRec.Code)
	}
	cookie := setupRec.Result().Cookies()[0]

	create := httptest.NewRequest("POST", "/api/v1/works", bytes.NewBufferString(`{"title":"Exported Book","authors":["Ex Author"],"owned":true,"status":"tbr"}`))
	create.Header.Set("Content-Type", "application/json")
	create.AddCookie(cookie)
	if rec := serve(create); rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body.String())
	}

	for _, tc := range []struct{ path, ctype, disp string }{
		{"/api/v1/export/storygraph", "text/csv; charset=utf-8", `attachment; filename="onshelf-storygraph-`},
		{"/api/v1/export/json", "application/json", `attachment; filename="onshelf-backup-`},
	} {
		if rec := serve(httptest.NewRequest("GET", tc.path, nil)); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s unauth = %d", tc.path, rec.Code)
		}
		req := httptest.NewRequest("GET", tc.path, nil)
		req.AddCookie(cookie)
		rec := serve(req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d: %s", tc.path, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Content-Type"); got != tc.ctype {
			t.Fatalf("%s content type = %q", tc.path, got)
		}
		if got := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(got, tc.disp) {
			t.Fatalf("%s disposition = %q", tc.path, got)
		}
		if !strings.Contains(rec.Body.String(), "Exported Book") {
			t.Fatalf("%s body missing book", tc.path)
		}
	}
}

// exportFixture is a file-backed server with an admin (alice) and a member (bob), each with an API key.
type exportFixture struct {
	srv              *Server
	conn             *sql.DB
	alice, bob       *auth.User
	aliceKey, bobKey string
}

func newExportFixture(t *testing.T) exportFixture {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	authStore := auth.NewStore(conn)
	srv := newTestServer(Config{
		Auth:     authStore,
		Library:  library.NewStore(conn, filepath.Join(dir, "covers")),
		Resolver: metadata.NewResolver(metadata.Config{Disabled: true}),
	})
	ctx := t.Context()
	alice, err := authStore.SetupAdmin(ctx, "alice@example.test", "Alice", "password123")
	if err != nil {
		t.Fatalf("setup admin: %v", err)
	}
	bob, err := authStore.CreateUser(ctx, "bob@example.test", "Bob", "password123", "member")
	if err != nil {
		t.Fatalf("create bob: %v", err)
	}
	_, aliceKey, err := authStore.CreateAPIKey(ctx, alice.ID, "test")
	if err != nil {
		t.Fatalf("alice key: %v", err)
	}
	_, bobKey, err := authStore.CreateAPIKey(ctx, bob.ID, "test")
	if err != nil {
		t.Fatalf("bob key: %v", err)
	}
	return exportFixture{srv: srv, conn: conn, alice: alice, bob: bob, aliceKey: aliceKey, bobKey: bobKey}
}

// bearerDo sends a JSON request authenticated with an API key and returns the recorder.
func (f exportFixture) bearerDo(method, path, body, key string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	rec := httptest.NewRecorder()
	f.srv.ServeHTTP(rec, req)
	return rec
}

// createWorkWithState adds an owned work and records the caller's personal state on it.
func (f exportFixture) createWorkWithState(t *testing.T, key, title, state string) {
	t.Helper()
	rec := f.bearerDo("POST", "/api/v1/works", `{"title":"`+title+`","authors":["Shared Author"],"owned":true}`, key)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create %s = %d: %s", title, rec.Code, rec.Body.String())
	}
	var work library.WorkDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &work); err != nil {
		t.Fatalf("decode work: %v", err)
	}
	rec = f.bearerDo("PUT", "/api/v1/works/"+work.ID+"/user-state", state, key)
	if rec.Code != http.StatusOK {
		t.Fatalf("user-state %s = %d: %s", title, rec.Code, rec.Body.String())
	}
}

// csvRowsByTitle parses a StoryGraph export into rows keyed by title, with header-indexed access.
func csvRowsByTitle(t *testing.T, body string) (header []string, rows map[string][]string) {
	t.Helper()
	records, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(body, "\xEF\xBB\xBF"))).ReadAll()
	if err != nil {
		t.Fatalf("parse csv: %v", err)
	}
	rows = map[string][]string{}
	for _, rec := range records[1:] {
		rows[rec[0]] = rec
	}
	return records[0], rows
}

func TestExportTwoUserIsolation(t *testing.T) {
	t.Parallel()
	f := newExportFixture(t)
	f.createWorkWithState(t, f.aliceKey, "Alice Book", `{"status":"read","rating":4.5,"reflection":"ALICE_REVIEW\n\nALICE_PRIVATE"}`)
	f.createWorkWithState(t, f.bobKey, "Bob Book", `{"status":"tbr","rating":2,"reflection":"BOB_REVIEW\n\nBOB_PRIVATE"}`)

	for _, tc := range []struct {
		name, key, otherTitle, ownNote, otherNote, otherReview, otherEmail string
	}{
		{"alice", f.aliceKey, "Bob Book", "ALICE_PRIVATE", "BOB_PRIVATE", "BOB_REVIEW", "bob@example.test"},
		{"bob", f.bobKey, "Alice Book", "BOB_PRIVATE", "ALICE_PRIVATE", "ALICE_REVIEW", "alice@example.test"},
	} {
		// JSON backup: caller's private notes present; the other user's state and identity absent.
		rec := f.bearerDo("GET", "/api/v1/export/json", "", tc.key)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s json = %d: %s", tc.name, rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if !strings.Contains(body, tc.ownNote) {
			t.Fatalf("%s json missing own private notes", tc.name)
		}
		for _, leak := range []string{tc.otherNote, tc.otherReview, tc.otherEmail, tc.otherTitle} {
			if strings.Contains(body, leak) {
				t.Fatalf("%s json leaks %q", tc.name, leak)
			}
		}

		// StoryGraph CSV: own reflection included; the other user's status, rating and review never appear.
		rec = f.bearerDo("GET", "/api/v1/export/storygraph", "", tc.key)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s csv = %d: %s", tc.name, rec.Code, rec.Body.String())
		}
		body = rec.Body.String()
		for _, leak := range []string{tc.otherNote, tc.otherReview} {
			if strings.Contains(body, leak) {
				t.Fatalf("%s csv leaks %q", tc.name, leak)
			}
		}
		_, rows := csvRowsByTitle(t, body)
		if _, ok := rows[tc.otherTitle]; ok || len(rows) != 1 {
			t.Fatalf("%s unexpected csv rows %v", tc.name, rows)
		}
	}
}

func TestExportFailureAfterAuthReturnsJSONError(t *testing.T) {
	t.Parallel()
	f := newExportFixture(t)
	// Authentication tables stay intact; the catalog read fails once user_books is gone.
	if _, err := f.conn.Exec("DROP TABLE user_books"); err != nil {
		t.Fatalf("drop user_books: %v", err)
	}
	for _, path := range []string{"/api/v1/export/storygraph", "/api/v1/export/json"} {
		rec := f.bearerDo("GET", path, "", f.aliceKey)
		if rec.Code < 500 {
			t.Fatalf("%s = %d, want server error: %s", path, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Content-Disposition"); got != "" {
			t.Fatalf("%s set attachment header %q on failure", path, got)
		}
		if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
			t.Fatalf("%s content type = %q, want JSON error", path, got)
		}
		var out map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out["error"] == "" {
			t.Fatalf("%s body is not a JSON error: %q (%v)", path, rec.Body.String(), err)
		}
	}
}

func TestExportOpenWarningsBoundaries(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	authStore := auth.NewStore(conn)
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	lib.SetOpenWarningsLookup(newStubOWLookup(map[string]*library.OpenWarningsResult{
		"9780441478125": {
			WorkID:        "ow-export",
			MatchedBy:     "isbn13",
			WarningStatus: library.ContentWarningStatusHasWarnings,
			Warnings: []library.OpenWarningsRolledUpWarning{
				{WarningID: "violence.gore", Label: "Dataset Only Gore", Domain: "Violence & Crime", Severity: "graphic"},
				{WarningID: "violence.arson-fire", Label: "Dataset Arson", Domain: "Violence & Crime", Severity: "moderate"},
				{WarningID: "grief.death", Label: "Dataset Dismissed Death", Domain: "Death & Grief", Severity: "minor"},
			},
		},
	}))
	srv := newTestServer(Config{
		Auth:     authStore,
		Library:  lib,
		Resolver: metadata.NewResolver(metadata.Config{Disabled: true}),
	})
	ctx := t.Context()
	alice, err := authStore.SetupAdmin(ctx, "alice@example.test", "Alice", "password123")
	if err != nil {
		t.Fatal(err)
	}
	_, key, err := authStore.CreateAPIKey(ctx, alice.ID, "test")
	if err != nil {
		t.Fatal(err)
	}
	work, err := lib.CreateWork(ctx, alice.ID, library.CreateWorkInput{
		Title: "Boundary Book", Authors: []string{"B. Author"}, ISBN: "9780441478125", Owned: true, Status: "tbr",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lib.AddContentWarning(ctx, alice.ID, work.ID, library.ContentWarningInput{
		OpenWarningsID: "violence.arson-fire", Label: "Local Override Arson", Severity: "minor",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := lib.DismissContentWarning(ctx, alice.ID, work.ID, "grief.death", "Dataset Dismissed Death"); err != nil {
		t.Fatal(err)
	}

	get := func(path string) string {
		t.Helper()
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d: %s", path, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	jsonBody := get("/api/v1/export/json")
	if strings.Contains(jsonBody, "Dataset Only Gore") {
		t.Fatalf("json export leaked unmodified dataset warning: %s", jsonBody)
	}
	for _, want := range []string{"Local Override Arson", "violence.arson-fire", "dismissed_content_warnings", "grief.death"} {
		if !strings.Contains(jsonBody, want) {
			t.Fatalf("json export missing %q: %s", want, jsonBody)
		}
	}

	csvBody := get("/api/v1/export/storygraph")
	if strings.Contains(csvBody, "Dataset Only Gore") || strings.Contains(csvBody, "Dataset Dismissed Death") {
		t.Fatalf("storygraph export leaked dataset or dismissed warning: %s", csvBody)
	}
	if !strings.Contains(csvBody, "Local Override Arson") {
		t.Fatalf("storygraph export missing local override warning: %s", csvBody)
	}
}
