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
	authStore := auth.NewStore(conn)
	user, err := authStore.SetupAdmin(t.Context(), "reader@example.test", "Reader", "password123")
	if err != nil {
		t.Fatal(err)
	}
	_, key, err := authStore.CreateAPIKey(t.Context(), user.ID, "test")
	if err != nil {
		t.Fatal(err)
	}
	server := newTestServer(t, Config{Auth: authStore, Library: library.NewStore(conn, dir)})
	check := func(want int) {
		t.Helper()
		res := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/covers/missing", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		server.ServeHTTP(res, req)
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
	_, key, err := authStore.CreateAPIKey(ctx, user.ID, "test")
	if err != nil {
		t.Fatal(err)
	}
	server := newTestServer(t, Config{Auth: authStore, Library: libStore})
	get := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/covers/"+work.ID, nil)
		req.Header.Set("Authorization", "Bearer "+key)
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		return res
	}
	setCover := func(path string) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, `UPDATE works SET cover_path = ? WHERE id = ?`, path, work.ID); err != nil {
			t.Fatal(err)
		}
	}

	for _, stored := range []string{"ok.png", "nested/ok.png"} {
		setCover(stored)
		res := get()
		if res.Code != http.StatusOK || res.Body.String() != string(coverBytes) || res.Header().Get("Cache-Control") != "private, max-age=86400" {
			t.Fatalf("stored=%q status=%d cc=%q body=%q", stored, res.Code, res.Header().Get("Cache-Control"), res.Body.String())
		}
	}
	for _, stored := range []string{"subdir", "..", "../secret.txt", "escape.png"} {
		setCover(stored)
		res := get()
		if res.Code != http.StatusNotFound || strings.Contains(res.Body.String(), "top-secret") {
			t.Fatalf("stored=%q status=%d body=%q", stored, res.Code, res.Body.String())
		}
	}
}

func TestCreateWorkRejectsDisallowedCoverSourceURL(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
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
	_, key, err := authStore.CreateAPIKey(ctx, user.ID, "test")
	if err != nil {
		t.Fatal(err)
	}
	server := newTestServer(t, Config{Auth: authStore, Library: library.NewStore(conn, filepath.Join(dir, "covers"))})
	post := func(coverURL string) int {
		t.Helper()
		body := `{"title":"Dune","cover_source_url":"` + coverURL + `"}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/works", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		return rec.Code
	}
	for _, u := range []string{"file:///etc/passwd", "http://127.0.0.1:8080/admin", "http://localhost/c.jpg", "http://169.254.169.254/latest/meta-data", "http://[::ffff:192.168.1.1]/c.jpg", "http://100.64.0.1/c.jpg"} {
		if code := post(u); code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", u, code)
		}
	}
	if code := post("https://covers.openlibrary.org/b/id/1-L.jpg"); code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("legitimate cover URL status %d", code)
	}
}
