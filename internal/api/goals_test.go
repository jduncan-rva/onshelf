package api

import (
	"bytes"
	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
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
	srv := newTestServer(Config{Auth: auth.NewStore(conn), Library: library.NewStore(conn, filepath.Join(dir, "covers"))})
	setup := httptest.NewRecorder()
	setupReq := httptest.NewRequest("POST", "/api/v1/auth/setup", strings.NewReader(`{"email":"a@example.test","display_name":"A","password":"password123"}`))
	setupReq.Header.Set("Content-Type", "application/json")
	srv.ServeHTTP(setup, setupReq)
	if setup.Code != 201 {
		t.Fatal(setup.Body.String())
	}
	cookie := setup.Result().Cookies()[0]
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
