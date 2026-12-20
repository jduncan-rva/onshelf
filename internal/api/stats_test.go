package api

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
)

func TestStatsAPIListening(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	authStore := auth.NewStore(conn)
	user, token := createUserAndToken(t, authStore, "stats@example.test", "Stats", "admin", true)
	store := library.NewStore(conn, filepath.Join(dir, "covers"))
	work, err := store.CreateWork(t.Context(), user.ID, library.CreateWorkInput{Title: "Audio"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.ExecContext(t.Context(), `INSERT INTO read_runs(id,user_id,work_id,format,status,finished_at,duration_seconds,created_at) VALUES ('run',?,?,'audiobook','finished','2026-01-01',300,0)`, user.ID, work.ID)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(Config{Auth: authStore, Library: store})
	req := httptest.NewRequest("GET", "/api/v1/stats?year=2026", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Fatalf("unauthenticated: %d %s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest("GET", "/api/v1/stats?year=2026", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("stats: %d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Summary struct {
			Year  int `json:"listening_seconds_this_year"`
			Total int `json:"listening_seconds_total"`
		} `json:"summary"`
		Years []struct {
			Seconds int `json:"listening_seconds"`
		} `json:"books_by_year"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Summary.Year != 300 || body.Summary.Total != 300 || len(body.Years) != 1 || body.Years[0].Seconds != 300 {
		t.Fatalf("stats: %s", rec.Body.String())
	}
}

func TestStatsAPIAvailableYears(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	authStore := auth.NewStore(conn)
	user, token := createUserAndToken(t, authStore, "years@example.test", "Years", "admin", true)
	if _, err := conn.ExecContext(t.Context(), `INSERT INTO reading_goals(user_id, year, books, updated_at) VALUES (?, '2018', 3, 0)`, user.ID); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(Config{Auth: authStore, Library: library.NewStore(conn, filepath.Join(dir, "covers"))})
	get := func(url string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", url, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}
	rec := get("/api/v1/stats?year=2018")
	if rec.Code != 200 {
		t.Fatalf("stats: %d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Year           string   `json:"year"`
		AvailableYears []string `json:"available_years"`
		Goal           *struct {
			Books int `json:"books"`
		} `json:"goal"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Year != "2018" || len(body.AvailableYears) < 1 || body.AvailableYears[len(body.AvailableYears)-1] != "2018" || body.Goal == nil || body.Goal.Books != 3 {
		t.Fatalf("stats: %s", rec.Body.String())
	}
	if rec := get("/api/v1/stats?year=bogus"); rec.Code != 400 {
		t.Fatalf("malformed year: %d %s", rec.Code, rec.Body.String())
	}
}
