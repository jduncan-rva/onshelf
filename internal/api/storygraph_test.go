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

func TestGoodreadsUpload(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	srv := NewServer(Config{Auth: auth.NewStore(conn), Library: library.NewStore(conn, dir)})
	setup := httptest.NewRequest("POST", "/api/v1/auth/setup", strings.NewReader(`{"email":"g@example.test","display_name":"G","password":"password123"}`))
	setup.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, setup)
	if rec.Code != 201 {
		t.Fatalf("setup: %d %s", rec.Code, rec.Body)
	}
	cookie := rec.Result().Cookies()[0]
	csv := "Title,Author,Exclusive Shelf,Owned Copies\nBook,Writer,read,1\n"
	send := func(body io.Reader, ct string, auth bool, want int) string {
		t.Helper()
		req := httptest.NewRequest("POST", "/api/v1/import/goodreads", body)
		req.Header.Set("Content-Type", ct)
		if auth {
			req.AddCookie(cookie)
		}
		r := httptest.NewRecorder()
		srv.ServeHTTP(r, req)
		if r.Code != want {
			t.Fatalf("got %d want %d: %s", r.Code, want, r.Body)
		}
		return r.Body.String()
	}
	send(strings.NewReader(csv), "text/csv", false, 401)
	first := send(strings.NewReader(csv), "text/csv", true, 200)
	if !strings.Contains(first, `"works_created":1`) {
		t.Fatal(first)
	}
	body := new(bytes.Buffer)
	mw := multipart.NewWriter(body)
	f, err := mw.CreateFormFile("file", "books.csv")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = io.WriteString(f, csv); err != nil {
		t.Fatal(err)
	}
	if err = mw.Close(); err != nil {
		t.Fatal(err)
	}
	retry := send(body, mw.FormDataContentType(), true, 200)
	if !strings.Contains(retry, `"works_created":0`) || !strings.Contains(retry, `"copies_added":0`) {
		t.Fatal(retry)
	}
	send(strings.NewReader("bad\n"), "text/csv", true, 400)
	send(strings.NewReader("broken"), "multipart/form-data; boundary=x", true, 400)
	send(strings.NewReader(csv+strings.Repeat("\n", importer.MaxCSVBytes)), "text/csv", true, 413)
	var count int
	if err := conn.QueryRow("SELECT COUNT(*) FROM works").Scan(&count); err != nil || count != 1 {
		t.Fatalf("works=%d err=%v", count, err)
	}
}
