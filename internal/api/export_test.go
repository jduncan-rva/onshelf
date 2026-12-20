package api

import (
	"bytes"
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
	srv := NewServer(Config{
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
