package api

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/importer"
	"github.com/jduncan-rva/onshelf/internal/library"
)

func TestStoryGraphUploadLimit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	srv := NewServer(Config{Auth: auth.NewStore(conn), Library: library.NewStore(conn, dir)})
	setup := httptest.NewRequest("POST", "/api/v1/auth/setup", strings.NewReader(`{"email":"r@example.test","display_name":"R","password":"password123"}`))
	setup.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, setup)
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup: %d %s", rec.Code, rec.Body.String())
	}
	cookie := rec.Result().Cookies()[0]
	upload := func(body io.Reader, contentType string, unknownLength bool, want int) {
		t.Helper()
		req := httptest.NewRequest("POST", "/api/v1/import/storygraph", body)
		req.Header.Set("Content-Type", contentType)
		req.AddCookie(cookie)
		if unknownLength {
			req.ContentLength = -1
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("upload = %d %s, want %d", rec.Code, rec.Body.String(), want)
		}
		if want == 413 && !strings.Contains(rec.Body.String(), "25 MiB") {
			t.Fatalf("unclear limit error: %s", rec.Body.String())
		}
	}
	multipartBody := func(csv string) (*bytes.Buffer, string) {
		t.Helper()
		body := new(bytes.Buffer)
		w := multipart.NewWriter(body)
		f, err := w.CreateFormFile("file", "books.csv")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(f, csv); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return body, w.FormDataContentType()
	}
	csv := "Title,Authors\nBook,Writer\n"
	big := csv + strings.Repeat("\n", importer.MaxCSVBytes-len(csv))
	for _, unknown := range []bool{false, true} {
		upload(strings.NewReader(big+"\n"), "text/csv", unknown, 413)
		body, contentType := multipartBody(big)
		upload(body, contentType, unknown, 413)
	}
	body, contentType := multipartBody(csv)
	// The parser can finish at the closing boundary while the underlying
	// request still contains an oversized epilogue.
	upload(io.MultiReader(body, strings.NewReader(big)), contentType, true, 413)
	var count int
	if err := conn.QueryRow("SELECT COUNT(*) FROM works").Scan(&count); err != nil || count != 0 {
		t.Fatalf("oversized upload wrote %d works: %v", count, err)
	}
	upload(strings.NewReader(csv), "text/csv", true, 200)
	body, contentType = multipartBody("Title,Authors\nSecond,Writer\n")
	upload(body, contentType, false, 200)
	if err := conn.QueryRow("SELECT COUNT(*) FROM works").Scan(&count); err != nil || count != 2 {
		t.Fatalf("valid uploads wrote %d works: %v", count, err)
	}
}
