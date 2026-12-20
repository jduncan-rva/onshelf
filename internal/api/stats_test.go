package api

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strconv"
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
	_, otherToken := createUserAndToken(t, authStore, "stats-other@example.test", "Other", "member", false)
	store := library.NewStore(conn, filepath.Join(dir, "covers"))
	work, err := store.CreateWork(t.Context(), user.ID, library.CreateWorkInput{Title: "Audio"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.ExecContext(t.Context(), `INSERT INTO read_runs(id,user_id,work_id,format,status,finished_at,duration_seconds,created_at) VALUES ('run',?,?,'audiobook','finished','2026-01-01',300,0)`, user.ID, work.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(t.Context(), `INSERT INTO read_runs(id,user_id,work_id,status,finished_at,pages_read,created_at) VALUES ('older',?,?,'finished','2025-01-01',500,0)`, user.ID, work.ID); err != nil {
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
		Lengths struct {
			Year    []library.LabelCount `json:"year"`
			AllTime []library.LabelCount `json:"all_time"`
		} `json:"length_distribution"`
		Genres map[string][]library.LabelCount   `json:"genre_breakdown"`
		Tags   map[string][]library.LabelCount   `json:"tag_breakdown"`
		Rating map[string][]library.FormatRating `json:"rating_by_format"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Summary.Year != 300 || body.Summary.Total != 300 || len(body.Years) != 2 || body.Years[1].Seconds != 300 {
		t.Fatalf("stats: %s", rec.Body.String())
	}
	// The seeded run has no page count, so each scope has four fixed buckets with the run in unknown.
	for name, tc := range map[string]struct {
		buckets []library.LabelCount
		long    int
	}{"year": {body.Lengths.Year, 0}, "all_time": {body.Lengths.AllTime, 1}} {
		if !reflect.DeepEqual(tc.buckets, []library.LabelCount{{Label: "short", Count: 0}, {Label: "medium", Count: 0}, {Label: "long", Count: tc.long}, {Label: "unknown", Count: 1}}) {
			t.Fatalf("length_distribution %s: %s", name, rec.Body.String())
		}
	}
	req = httptest.NewRequest("GET", "/api/v1/stats?year=2026", nil)
	req.Header.Set("Authorization", "Bearer "+otherToken)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("other stats: %d %s", rec.Code, rec.Body.String())
	}
	var other struct {
		Lengths struct {
			Year    []library.LabelCount `json:"year"`
			AllTime []library.LabelCount `json:"all_time"`
		} `json:"length_distribution"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &other); err != nil {
		t.Fatal(err)
	}
	zero := []library.LabelCount{{Label: "short"}, {Label: "medium"}, {Label: "long"}, {Label: "unknown"}}
	if !reflect.DeepEqual(other.Lengths.Year, zero) || !reflect.DeepEqual(other.Lengths.AllTime, zero) {
		t.Fatalf("other lengths: %s", rec.Body.String())
	}
	for name, scoped := range map[string]map[string][]library.LabelCount{"genre_breakdown": body.Genres, "tag_breakdown": body.Tags} {
		for _, scope := range []string{"year", "all_time"} {
			if scoped[scope] == nil {
				t.Fatalf("%s.%s missing or null: %s", name, scope, rec.Body.String())
			}
		}
	}
	for _, scope := range []string{"year", "all_time"} {
		if body.Rating[scope] == nil {
			t.Fatalf("rating_by_format.%s missing or null: %s", scope, rec.Body.String())
		}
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

func TestStatsAPIDNFSummary(t *testing.T) {
	dnf := "dnf"
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	authStore := auth.NewStore(conn)
	user, token := createUserAndToken(t, authStore, "dnf@example.test", "Dnf", "admin", true)
	_, otherToken := createUserAndToken(t, authStore, "dnf2@example.test", "Dnf2", "member", false)
	store := library.NewStore(conn, filepath.Join(dir, "covers"))
	work, err := store.CreateWork(t.Context(), user.ID, library.CreateWorkInput{Title: "Quit"})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"2026-02-01", "2026-03-01", "2020-01-01", ""} {
		if _, err := store.AddReadRun(t.Context(), user.ID, work.ID, library.ReadRunInput{Status: "dnf", FinishedAt: d}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.UpsertUserState(t.Context(), user.ID, work.ID, library.UserStateInput{Status: &dnf}); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(Config{Auth: authStore, Library: store})
	get := func(token string) (int, string) {
		req := httptest.NewRequest("GET", "/api/v1/stats?year=2026", nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	if code, _ := get(""); code != 401 {
		t.Fatalf("unauthenticated: %d", code)
	}
	for tok, want := range map[string]string{token: `{"year":2,"all_time":4,"current_works":1}`, otherToken: `{"year":0,"all_time":0,"current_works":0}`} {
		code, body := get(tok)
		if code != 200 {
			t.Fatalf("stats: %d %s", code, body)
		}
		var got struct {
			DNF json.RawMessage `json:"dnf_summary"`
		}
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatal(err)
		}
		if string(got.DNF) != want {
			t.Fatalf("dnf_summary: got %s want %s", got.DNF, want)
		}
	}
}

func TestStatsAPIUnownedTBR(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	authStore := auth.NewStore(conn)
	user, token := createUserAndToken(t, authStore, "tbr@example.test", "Tbr", "admin", true)
	_, otherToken := createUserAndToken(t, authStore, "tbr2@example.test", "Tbr2", "member", false)
	store := library.NewStore(conn, filepath.Join(dir, "covers"))
	work, err := store.CreateWork(t.Context(), user.ID, library.CreateWorkInput{Title: "Wishlist"})
	if err != nil {
		t.Fatal(err)
	}
	tbr := "tbr"
	if _, err := store.UpsertUserState(t.Context(), user.ID, work.ID, library.UserStateInput{Status: &tbr}); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(Config{Auth: authStore, Library: store})
	get := func(token, year string) string {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/v1/stats?year="+year, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("stats: %d %s", rec.Code, rec.Body.String())
		}
		var got struct {
			Summary struct {
				UnownedTBR int `json:"unowned_tbr"`
			} `json:"summary"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return strconv.Itoa(got.Summary.UnownedTBR)
	}
	for _, tc := range []struct{ token, year, want string }{
		{token, "2026", "1"}, {token, "2019", "1"}, {otherToken, "2026", "0"},
	} {
		if got := get(tc.token, tc.year); got != tc.want {
			t.Fatalf("unowned_tbr year=%s: got %s want %s", tc.year, got, tc.want)
		}
	}
}
