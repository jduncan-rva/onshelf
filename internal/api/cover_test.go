package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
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

func TestCoverRouteServingAndConfinement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	coversDir := filepath.Join(dir, "covers")
	if err := os.MkdirAll(filepath.Join(coversDir, "subdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	coverBytes := []byte("\x89PNG\r\n\x1a\ncover")
	if err := os.WriteFile(filepath.Join(coversDir, "ok.png"), coverBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(dir, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("top-secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(coversDir, "escape.png")); err != nil {
		t.Fatal(err)
	}

	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	authStore := auth.NewStore(conn)
	user, err := authStore.SetupAdmin(ctx, "reader@example.test", "Reader", "password123")
	if err != nil {
		t.Fatal(err)
	}
	libStore := library.NewStore(conn, coversDir)
	work, err := libStore.CreateWork(ctx, user.ID, library.CreateWorkInput{Title: "Visible Cover"})
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(Config{Auth: authStore, Library: libStore})
	setCover := func(path string) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, `UPDATE works SET cover_path = ? WHERE id = ?`, path, work.ID); err != nil {
			t.Fatal(err)
		}
	}

	for _, stored := range []string{"ok.png", "nested/ok.png"} {
		setCover(stored)
		res := httptest.NewRecorder()
		server.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/v1/covers/"+work.ID, nil))
		if res.Code != http.StatusOK || res.Body.String() != string(coverBytes) || res.Header().Get("Cache-Control") != "public, max-age=86400" {
			t.Fatalf("stored=%q status=%d cc=%q body=%q", stored, res.Code, res.Header().Get("Cache-Control"), res.Body.String())
		}
	}
	for _, stored := range []string{"subdir", "..", "../secret.txt", "escape.png"} {
		setCover(stored)
		res := httptest.NewRecorder()
		server.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/v1/covers/"+work.ID, nil))
		if res.Code != http.StatusNotFound || strings.Contains(res.Body.String(), "top-secret") {
			t.Fatalf("stored=%q status=%d body=%q", stored, res.Code, res.Body.String())
		}
	}
}
