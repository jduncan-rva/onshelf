package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/importer"
	"github.com/jduncan-rva/onshelf/internal/library"
)

func TestImportISBNsEndpoint(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	authStore := auth.NewStore(conn)
	libStore := library.NewStore(conn, dir)
	srv := newTestServer(Config{Auth: authStore, Library: libStore})

	setup := httptest.NewRequest("POST", "/api/v1/auth/setup", strings.NewReader(`{"email":"admin@example.test","display_name":"Admin","password":"password123"}`))
	setup.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, setup)
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup: %d %s", rec.Code, rec.Body.String())
	}
	adminCookie := rec.Result().Cookies()[0]

	if _, err := authStore.CreateUser(setup.Context(), "member@example.test", "Member", "password123", "member"); err != nil {
		t.Fatal(err)
	}
	login := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(`{"email":"member@example.test","password":"password123"}`))
	login.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	srv.ServeHTTP(loginRec, login)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login: %d %s", loginRec.Code, loginRec.Body.String())
	}
	memberCookie := loginRec.Result().Cookies()[0]

	send := func(target string, body io.Reader, contentType string, cookie *http.Cookie, want int) string {
		t.Helper()
		req := httptest.NewRequest("POST", target, body)
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		r := httptest.NewRecorder()
		srv.ServeHTTP(r, req)
		if r.Code != want {
			t.Fatalf("POST %s = %d %s, want %d", target, r.Code, r.Body.String(), want)
		}
		return r.Body.String()
	}

	multipartBody := func(name, content string) (*bytes.Buffer, string) {
		t.Helper()
		buf := new(bytes.Buffer)
		w := multipart.NewWriter(buf)
		if name != "" {
			f, err := w.CreateFormFile(name, "isbns.csv")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(f, content); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return buf, w.FormDataContentType()
	}

	// Auth and validation checks.
	send("/api/v1/import/isbns", strings.NewReader("9780441172719\n"), "text/plain", nil, http.StatusUnauthorized)
	send("/api/v1/import/isbns?format=ebook", strings.NewReader("9780441172719\n"), "text/plain", adminCookie, http.StatusBadRequest)

	// Oversized raw and multipart epilogue uploads return 413 without writing works.
	big := strings.Repeat("\n", importer.MaxCSVBytes+1)
	send("/api/v1/import/isbns", strings.NewReader(big), "text/plain", adminCookie, http.StatusRequestEntityTooLarge)
	mpSmall, mpCT := multipartBody("file", "9780441172719\n")
	req := httptest.NewRequest("POST", "/api/v1/import/isbns", io.MultiReader(mpSmall, strings.NewReader(big)))
	req.Header.Set("Content-Type", mpCT)
	req.AddCookie(adminCookie)
	req.ContentLength = -1
	epiRec := httptest.NewRecorder()
	srv.ServeHTTP(epiRec, req)
	if epiRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("multipart epilogue = %d %s, want 413", epiRec.Code, epiRec.Body.String())
	}
	var works int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM works`).Scan(&works); err != nil || works != 0 {
		t.Fatalf("oversize wrote %d works: %v", works, err)
	}

	// Missing multipart file field and malformed multipart body return 400.
	mpWrong, mpWrongCT := multipartBody("other", "9780441172719\n")
	send("/api/v1/import/isbns", mpWrong, mpWrongCT, adminCookie, http.StatusBadRequest)
	send("/api/v1/import/isbns", strings.NewReader("broken"), "multipart/form-data; boundary=x", adminCookie, http.StatusBadRequest)

	// Empty text/plain returns non-null empty invalid array.
	emptyResp := send("/api/v1/import/isbns", strings.NewReader(""), "text/plain", adminCookie, http.StatusOK)
	if !strings.Contains(emptyResp, `"invalid":[]`) {
		t.Fatalf("empty resp = %s", emptyResp)
	}

	// Raw text/plain import defaults to paperback.
	firstResp := send("/api/v1/import/isbns", strings.NewReader("\xEF\xBB\xBFISBN,=\"9780441172719\"\n"), "text/plain", adminCookie, http.StatusOK)
	var sum importer.ISBNSummary
	if err := json.Unmarshal([]byte(firstResp), &sum); err != nil {
		t.Fatal(err)
	}
	if sum.Added != 1 || sum.Matched != 0 || !reflect.DeepEqual(sum.Invalid, []string{"ISBN"}) {
		t.Fatalf("first resp = %+v", sum)
	}

	// Re-import via multipart with hardcover matches without duplicating work or copy.
	mp, ct := multipartBody("file", "978-0-441-17271-9, 9780553293357\n")
	secondResp := send("/api/v1/import/isbns?format=hardcover", mp, ct, adminCookie, http.StatusOK)
	if err := json.Unmarshal([]byte(secondResp), &sum); err != nil {
		t.Fatal(err)
	}
	if sum.Added != 1 || sum.Matched != 1 || len(sum.Invalid) != 0 {
		t.Fatalf("second resp = %+v", sum)
	}

	memberResp := send("/api/v1/import/isbns", strings.NewReader("9780441172719\n"), "text/plain", memberCookie, http.StatusOK)
	if err := json.Unmarshal([]byte(memberResp), &sum); err != nil || sum.Added != 1 || sum.Matched != 0 {
		t.Fatalf("member import %+v %v", sum, err)
	}
	memberResp = send("/api/v1/import/isbns", strings.NewReader("9780441172719\n"), "text/plain", memberCookie, http.StatusOK)
	if err := json.Unmarshal([]byte(memberResp), &sum); err != nil || sum.Added != 0 || sum.Matched != 1 {
		t.Fatalf("member repeat %+v %v", sum, err)
	}
	var copies int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM works`).Scan(&works); err != nil || works != 2 {
		t.Fatalf("works = %d err=%v, want 2", works, err)
	}
	if err := conn.QueryRow(`SELECT COUNT(*) FROM copies`).Scan(&copies); err != nil || copies != 3 {
		t.Fatalf("copies = %d err=%v, want 3", copies, err)
	}
	var format string
	if err := conn.QueryRow(`SELECT c.format FROM copies c JOIN editions e ON e.id = c.edition_id WHERE e.isbn13 = '9780441172719'`).Scan(&format); err != nil || format != "paperback" {
		t.Fatalf("first copy format = %q err=%v, want paperback", format, err)
	}
	if err := conn.QueryRow(`SELECT c.format FROM copies c JOIN editions e ON e.id = c.edition_id WHERE e.isbn13 = '9780553293357'`).Scan(&format); err != nil || format != "hardcover" {
		t.Fatalf("second copy format = %q err=%v, want hardcover", format, err)
	}
}

func TestImportISBNsCanceledNotifiesEnricher(t *testing.T) {
	t.Parallel()
	const totalISBNs = 150
	var b strings.Builder
	for i := range totalISBNs {
		b.WriteString(validISBN13(i))
		b.WriteByte('\n')
	}
	srv, conn, cookie, waitForHit := newCanceledImportTestServer(t)
	ctx, cancel, stopWatch := cancelAfterFirstWork(t, conn)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, "POST", "/api/v1/import/isbns", strings.NewReader(b.String()))
	req.Header.Set("Content-Type", "text/plain")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	stopWatch()
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), context.Canceled.Error()) {
		t.Fatalf("POST /api/v1/import/isbns = %d %s, want 400 with context canceled", rec.Code, rec.Body.String())
	}
	waitForHit()
	var total int
	if err := conn.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM works`).Scan(&total); err != nil || total < 1 || total >= totalISBNs {
		t.Fatalf("works total = %d err=%v, want 1 <= total < %d", total, err, totalISBNs)
	}
}

func TestImportISBNsTokenLimit400(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	srv := newTestServer(Config{Auth: auth.NewStore(conn), Library: library.NewStore(conn, dir)})
	setup := httptest.NewRequest("POST", "/api/v1/auth/setup", strings.NewReader(`{"email":"isbnlim@example.test","display_name":"ISBN","password":"password123"}`))
	setup.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, setup)
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup: %d %s", rec.Code, rec.Body.String())
	}
	cookie := rec.Result().Cookies()[0]
	over := strings.Repeat("9780441172719\n", importer.MaxISBNTokens+1)
	req := httptest.NewRequest("POST", "/api/v1/import/isbns", strings.NewReader(over))
	req.Header.Set("Content-Type", "text/plain")
	req.AddCookie(cookie)
	r := httptest.NewRecorder()
	srv.ServeHTTP(r, req)
	want := fmt.Sprintf("%s (%d)", importer.ErrTooManyISBNs.Error(), importer.MaxISBNTokens)
	if r.Code != http.StatusBadRequest || !strings.Contains(r.Body.String(), want) {
		t.Fatalf("POST /api/v1/import/isbns = %d %s, want 400 with %q", r.Code, r.Body.String(), want)
	}
	var count int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM works`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("works = %d err=%v, want 0", count, err)
	}
}

func TestImportISBNsTempFileSpoolErrorRedacted(t *testing.T) {
	// Serial: mutates process-wide TMPDIR.
	srv, _, dir, cookie := newImportTestServer(t, "isbnspool@example.test")
	missingTmp := filepath.Join(dir, "missing-spool-dir")
	t.Setenv("TMPDIR", missingTmp)
	payload := "9780441172719\n" + strings.Repeat("\n", maxMultipartMemory+64)
	forbidden := []string{missingTmp, "missing-spool-dir", "multipart-", "onshelf-import", "no such file"}

	rawReq := httptest.NewRequest("POST", "/api/v1/import/isbns", strings.NewReader(payload))
	rawReq.Header.Set("Content-Type", "text/plain")
	rawReq.AddCookie(cookie)
	rawRec := httptest.NewRecorder()
	srv.ServeHTTP(rawRec, rawReq)
	assertRedactedTempFileError(t, "POST /api/v1/import/isbns (raw)", rawRec, forbidden...)

	mpBody, mpCT := buildImportMultipartBody(t, "file", "isbns.csv", payload)
	mpReq := httptest.NewRequest("POST", "/api/v1/import/isbns", mpBody)
	mpReq.Header.Set("Content-Type", mpCT)
	mpReq.AddCookie(cookie)
	mpRec := httptest.NewRecorder()
	srv.ServeHTTP(mpRec, mpReq)
	assertRedactedTempFileError(t, "POST /api/v1/import/isbns (multipart)", mpRec, forbidden...)
}
