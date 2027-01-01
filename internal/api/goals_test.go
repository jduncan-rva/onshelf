package api

import (
	"bytes"
	"encoding/json"
	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestGoalsAPI(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	srv := newTestServer(t, Config{Auth: auth.NewStore(conn), Library: library.NewStore(conn, filepath.Join(dir, "covers"))})
	store := auth.NewStore(conn)
	admin, err := store.SetupAdmin(t.Context(), "a@example.test", "A", "password123")
	if err != nil {
		t.Fatalf("setup admin: %v", err)
	}
	cookie := sessionCookieFor(t, store, admin.ID)
	do := func(method, path, body string, authed bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if authed {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}
	for _, tc := range []struct {
		method, path, body string
		auth               bool
		status             int
	}{{"PUT", "/api/v1/goals/2026", `{"books":30}`, false, 401}, {"PUT", "/api/v1/goals/bad", `{"books":30}`, true, 400}, {"PUT", "/api/v1/goals/2026", `{"books":0}`, true, 400}, {"PUT", "/api/v1/goals/2026", `{"unknown":1}`, true, 400}, {"PUT", "/api/v1/goals/2026", `{"books":30}`, true, 200}} {
		r := do(tc.method, tc.path, tc.body, tc.auth)
		if r.Code != tc.status {
			t.Fatalf("%s: %d %s", tc.path, r.Code, r.Body.String())
		}
	}
	r := do("GET", "/api/v1/stats?year=2026", "", true)
	if r.Code != 200 || !strings.Contains(r.Body.String(), `"goal":{"year":"2026","books":30}`) {
		t.Fatalf("stats: %d %s", r.Code, r.Body.String())
	}
	if r = do("DELETE", "/api/v1/goals/2026", "", true); r.Code != 204 {
		t.Fatalf("delete: %d %s", r.Code, r.Body.String())
	}
	r = do("GET", "/api/v1/stats?year=2026", "", true)
	if strings.Contains(r.Body.String(), `"goal"`) {
		t.Fatalf("goal remains: %s", r.Body.String())
	}
}

func TestGoalsAPISameYearAccountIsolation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	srv := newTestServer(t, Config{Auth: auth.NewStore(conn), Library: library.NewStore(conn, filepath.Join(dir, "covers"))})
	store := auth.NewStore(conn)
	admin, err := store.SetupAdmin(t.Context(), "a@example.test", "A", "password123")
	if err != nil {
		t.Fatalf("setup admin: %v", err)
	}
	member, err := store.CreateUser(t.Context(), "m@example.test", "M", "password123", "member")
	if err != nil {
		t.Fatalf("create member: %v", err)
	}
	adminCookie := sessionCookieFor(t, store, admin.ID)
	memberCookie := sessionCookieFor(t, store, member.ID)
	do := func(cookie *http.Cookie, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}
	goalFor := func(cookie *http.Cookie) *library.ReadingGoal {
		t.Helper()
		r := do(cookie, "GET", "/api/v1/stats?year=2026", "")
		if r.Code != http.StatusOK {
			t.Fatalf("stats: %d %s", r.Code, r.Body.String())
		}
		var out struct {
			Goal *library.ReadingGoal `json:"goal"`
		}
		if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode stats: %v", err)
		}
		return out.Goal
	}
	requireBooks := func(who string, cookie *http.Cookie, want int) {
		t.Helper()
		g := goalFor(cookie)
		if g == nil || g.Books == nil || *g.Books != want {
			t.Fatalf("%s goal: want books=%d, got %+v", who, want, g)
		}
	}
	put := func(cookie *http.Cookie, body string) {
		t.Helper()
		if r := do(cookie, "PUT", "/api/v1/goals/2026", body); r.Code != http.StatusOK {
			t.Fatalf("put goal %s: %d %s", body, r.Code, r.Body.String())
		}
	}

	put(adminCookie, `{"books":30}`)
	put(memberCookie, `{"books":12}`)
	requireBooks("admin", adminCookie, 30)
	requireBooks("member", memberCookie, 12)

	put(adminCookie, `{"books":40}`)
	requireBooks("admin after replace", adminCookie, 40)
	requireBooks("member after admin replace", memberCookie, 12)

	if r := do(adminCookie, "DELETE", "/api/v1/goals/2026", ""); r.Code != http.StatusNoContent {
		t.Fatalf("delete admin goal: %d %s", r.Code, r.Body.String())
	}
	if g := goalFor(adminCookie); g != nil {
		t.Fatalf("admin goal remains after delete: %+v", g)
	}
	requireBooks("member after admin delete", memberCookie, 12)
}
