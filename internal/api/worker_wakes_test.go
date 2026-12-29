package api

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
)

func TestPooledWorkerWakes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	srv := newTestServer(Config{Auth: auth.NewStore(conn), Library: lib})

	var mu sync.Mutex
	var wakes []WorkerKind
	do := func(method, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(WithWorkerWake(req.Context(), func(k WorkerKind) {
			mu.Lock()
			wakes = append(wakes, k)
			mu.Unlock()
		}))
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}
	setup := do("POST", "/api/v1/auth/setup", `{"email":"a@example.test","display_name":"A","password":"password123"}`, nil)
	if setup.Code != http.StatusCreated {
		t.Fatalf("setup = %d: %s", setup.Code, setup.Body.String())
	}
	cookie := setup.Result().Cookies()[0]
	got := func() []WorkerKind {
		mu.Lock()
		defer mu.Unlock()
		return append([]WorkerKind(nil), wakes...)
	}

	if rec := do("POST", "/api/v1/works", `{}`, cookie); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid create = %d: %s", rec.Code, rec.Body.String())
	}
	if w := got(); len(w) != 0 {
		t.Fatalf("rejected request woke %v", w)
	}

	rec := do("POST", "/api/v1/works", `{"title":"Wake Me","isbn":"9780306406157"}`, cookie)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body.String())
	}
	if w := got(); len(w) != 1 || w[0] != WorkerEnricher {
		t.Fatalf("wakes = %v, want [enricher]", w)
	}
}
