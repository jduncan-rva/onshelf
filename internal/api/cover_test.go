package api

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
)

func TestCoverRouteStorageError(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	server := NewServer(Config{Auth: auth.NewStore(conn), Library: library.NewStore(conn, dir)})
	check := func(want int) {
		t.Helper()
		res := httptest.NewRecorder()
		server.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/v1/covers/missing", nil))
		if res.Code != want || strings.Contains(res.Body.String(), "works") {
			t.Fatalf("status=%d body=%q", res.Code, res.Body.String())
		}
	}
	check(http.StatusNotFound)
	if _, err := conn.Exec("ALTER TABLE works RENAME TO broken_works"); err != nil {
		t.Fatal(err)
	}
	check(http.StatusInternalServerError)
}
