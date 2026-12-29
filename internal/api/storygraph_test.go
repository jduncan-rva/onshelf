package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/importer"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/metadata"
)

func TestStoryGraphUploadLimit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	srv := newTestServer(Config{Auth: auth.NewStore(conn), Library: library.NewStore(conn, dir)})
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
	srv := newTestServer(Config{Auth: auth.NewStore(conn), Library: library.NewStore(conn, dir)})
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

func TestStoryGraphAndGoodreadsConcurrentUploads(t *testing.T) {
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

	setup := httptest.NewRequest("POST", "/api/v1/auth/setup", strings.NewReader(`{"email":"alice@example.test","display_name":"Alice","password":"password123"}`))
	setup.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, setup)
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup: %d %s", rec.Code, rec.Body.String())
	}
	aliceCookie := rec.Result().Cookies()[0]
	var setupResp struct {
		User struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &setupResp); err != nil || setupResp.User.ID == "" {
		t.Fatalf("decode setup user: %s err=%v", rec.Body.String(), err)
	}
	aliceID := setupResp.User.ID

	bob, err := authStore.CreateUser(setup.Context(), "bob@example.test", "Bob", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	login := httptest.NewRequest("POST", "/api/v1/auth/login", strings.NewReader(`{"email":"bob@example.test","password":"password123"}`))
	login.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	srv.ServeHTTP(loginRec, login)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login: %d %s", loginRec.Code, loginRec.Body.String())
	}
	bobCookie := loginRec.Result().Cookies()[0]

	// Seed a work with an existing manual copy so Goodreads uploads must preserve it and only add the delta.
	manual, err := libStore.CreateWork(setup.Context(), aliceID, library.CreateWorkInput{
		Title: "Dune", Authors: []string{"Frank Herbert"}, ISBN: "9780441172719", Owned: true, Format: "paperback",
	})
	if err != nil {
		t.Fatal(err)
	}

	concurrentUpload := func(path, csv string) [2]importer.Summary {
		t.Helper()
		start := make(chan struct{})
		var out [2]importer.Summary
		var codes [2]int
		var bodies [2]string
		var wg sync.WaitGroup
		for i, c := range []*http.Cookie{aliceCookie, bobCookie} {
			wg.Add(1)
			go func(idx int, cookie *http.Cookie) {
				defer wg.Done()
				req := httptest.NewRequest("POST", path, strings.NewReader(csv))
				req.Header.Set("Content-Type", "text/csv")
				req.AddCookie(cookie)
				<-start
				r := httptest.NewRecorder()
				srv.ServeHTTP(r, req)
				codes[idx] = r.Code
				bodies[idx] = r.Body.String()
				if r.Code == http.StatusOK {
					_ = json.Unmarshal(r.Body.Bytes(), &out[idx])
				}
			}(i, c)
		}
		close(start)
		wg.Wait()
		for i := range 2 {
			if codes[i] != http.StatusOK || len(out[i].Errors) != 0 {
				t.Fatalf("upload %s [%d] = %d %s", path, i, codes[i], bodies[i])
			}
		}
		return out
	}

	// StoryGraph concurrent uploads on a new owned book -> total quantity 1, 1 copy row.
	sgOut := concurrentUpload("/api/v1/import/storygraph", "Title,Authors,ISBN/UID,Format,Read Status,Owned?\nFoundation,Isaac Asimov,9780553293357,hardcover,read,Yes\n")
	if sgOut[0].CopiesAdded != 1 || sgOut[1].CopiesAdded != 1 {
		t.Fatalf("storygraph copies_added = %d + %d, want 1", sgOut[0].CopiesAdded, sgOut[1].CopiesAdded)
	}
	works, _, err := libStore.ListWorks(setup.Context(), aliceID, library.ListFilter{Query: "9780553293357"})
	if err != nil || len(works) != 1 {
		t.Fatalf("lookup foundation = %+v, err=%v", works, err)
	}
	for _, uid := range []string{aliceID, bob.ID} {
		foundation, err := libStore.GetWork(setup.Context(), uid, works[0].ID)
		if err != nil || len(foundation.Copies) != 1 || foundation.Copies[0].Quantity != 1 || foundation.Copies[0].OwnerUserID != uid {
			t.Fatalf("foundation %s %+v %v", uid, foundation, err)
		}
	}

	// Goodreads concurrent uploads on a book with 1 existing manual copy -> total quantity 3, 2 rows, manual copy intact.
	grOut := concurrentUpload("/api/v1/import/goodreads", "Title,Author,ISBN13,Binding,Exclusive Shelf,Owned Copies\nDune,Frank Herbert,=\"9780441172719\",Hardcover,read,3\n")
	if grOut[0].CopiesAdded != 1 || grOut[1].CopiesAdded != 1 {
		t.Fatalf("goodreads copies_added = %d + %d, want 1", grOut[0].CopiesAdded, grOut[1].CopiesAdded)
	}
	dune, err := libStore.GetWork(setup.Context(), aliceID, manual.ID)
	if err != nil {
		t.Fatal(err)
	}
	bobDune, err := libStore.GetWork(setup.Context(), bob.ID, manual.ID)
	if err != nil || len(bobDune.Copies) != 1 || bobDune.Copies[0].Quantity != 3 || bobDune.Copies[0].OwnerUserID != bob.ID {
		t.Fatalf("bob Dune %+v %v", bobDune, err)
	}
	total := 0
	for _, c := range dune.Copies {
		total += c.Quantity
	}
	if len(dune.Copies) != 2 || total != 3 {
		t.Fatalf("dune copies = %+v total=%d, want 2 rows totaling 3", dune.Copies, total)
	}
	if dune.Copies[0].Source != "manual" || dune.Copies[0].Quantity != 1 || dune.Copies[0].Format != "paperback" {
		t.Fatalf("manual copy modified: %+v", dune.Copies[0])
	}
}

func validISBN13(n int) string {
	base := fmt.Sprintf("9780441%05d", n)
	sum := 0
	for i := range 12 {
		d := int(base[i] - '0')
		if i%2 == 1 {
			d *= 3
		}
		sum += d
	}
	return base + strconv.Itoa((10-sum%10)%10)
}

func cancelAfterFirstWork(t *testing.T, conn *sql.DB) (context.Context, context.CancelFunc, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			var n int
			if err := conn.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM works").Scan(&n); err == nil && n >= 1 {
				cancel()
				return
			}
			time.Sleep(100 * time.Microsecond)
		}
	}()
	return ctx, cancel, func() {
		close(stop)
		<-done
	}
}

func newCanceledImportTestServer(t *testing.T) (http.Handler, *sql.DB, *http.Cookie, func()) {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	var mu sync.Mutex
	isbnHits := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/isbn/") {
			mu.Lock()
			isbnHits++
			mu.Unlock()
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"totalItems":0}`))
	}))
	t.Cleanup(upstream.Close)
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	resolver := metadata.NewResolver(metadata.Config{OpenLibraryBase: upstream.URL, GoogleBooksBase: upstream.URL, HTTPClient: upstream.Client()})
	enricher := metadata.NewEnricher(lib, resolver)
	srv := enricherWakes(t, newTestServer(Config{Auth: auth.NewStore(conn), Library: lib, Resolver: resolver}), enricher)

	setup := httptest.NewRequest("POST", "/api/v1/auth/setup", strings.NewReader(`{"email":"admin@example.test","display_name":"Admin","password":"password123"}`))
	setup.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, setup)
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup: %d %s", rec.Code, rec.Body.String())
	}

	waitForHit := func() {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			hits := isbnHits
			mu.Unlock()
			if hits > 0 {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatal("enricher never woke after canceled import")
	}
	return srv, conn, rec.Result().Cookies()[0], waitForHit
}

func TestCSVImportCanceledNotifiesEnricher(t *testing.T) {
	t.Parallel()
	const totalRows = 150
	var sg, gr strings.Builder
	sg.WriteString("Title,Authors,ISBN/UID,Read Status\n")
	gr.WriteString("Title,Author,ISBN13,Exclusive Shelf\n")
	for i := range totalRows {
		isbn := validISBN13(i)
		fmt.Fprintf(&sg, "Book %d,Writer,%s,to-read\n", i, isbn)
		fmt.Fprintf(&gr, "Book %d,Writer,=\"%s\",to-read\n", i, isbn)
	}
	for _, tc := range []struct {
		name string
		path string
		body string
	}{
		{name: "storygraph", path: "/api/v1/import/storygraph", body: sg.String()},
		{name: "goodreads", path: "/api/v1/import/goodreads", body: gr.String()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, conn, cookie, waitForHit := newCanceledImportTestServer(t)
			ctx, cancel, stopWatch := cancelAfterFirstWork(t, conn)
			defer cancel()
			req := httptest.NewRequestWithContext(ctx, "POST", tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "text/csv")
			req.AddCookie(cookie)
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			stopWatch()
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), context.Canceled.Error()) {
				t.Fatalf("POST %s = %d %s, want 400 with context canceled", tc.path, rec.Code, rec.Body.String())
			}
			waitForHit()
			var total int
			if err := conn.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM works`).Scan(&total); err != nil || total < 1 || total >= totalRows {
				t.Fatalf("works total = %d err=%v, want 1 <= total < %d", total, err, totalRows)
			}
		})
	}
}

func TestImportConcurrentLimit429(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	srv := newTestServer(Config{Auth: auth.NewStore(conn), Library: library.NewStore(conn, dir)})
	setup := httptest.NewRequest("POST", "/api/v1/auth/setup", strings.NewReader(`{"email":"c@example.test","display_name":"C","password":"password123"}`))
	setup.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, setup)
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup: %d %s", rec.Code, rec.Body.String())
	}
	cookie := rec.Result().Cookies()[0]

	releases := make([]func(), 0, maxConcurrentImports)
	for range maxConcurrentImports {
		release, ok := srv.acquireImportSlot()
		if !ok {
			t.Fatal("failed to acquire initial import slot")
		}
		releases = append(releases, release)
	}
	t.Cleanup(func() {
		for _, r := range releases {
			r()
		}
	})

	// A separate Server has independent import slots.
	other := newTestServer(Config{})
	if rel, ok := other.acquireImportSlot(); !ok {
		t.Fatal("other server import slot blocked by saturated server")
	} else {
		rel()
	}

	for _, tc := range []struct {
		path string
		ct   string
		body string
	}{
		{"/api/v1/import/storygraph", "text/csv", "Title,Authors\nBook,Writer\n"},
		{"/api/v1/import/goodreads", "text/csv", "Title,Author,Exclusive Shelf\nBook,Writer,read\n"},
		{"/api/v1/import/isbns", "text/plain", "9780441172719\n"},
	} {
		req := httptest.NewRequest("POST", tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", tc.ct)
		req.AddCookie(cookie)
		r := httptest.NewRecorder()
		srv.ServeHTTP(r, req)
		if r.Code != http.StatusTooManyRequests || r.Header().Get("Retry-After") == "" || !strings.Contains(r.Body.String(), "concurrent imports") {
			t.Fatalf("POST %s = %d retry=%q %s, want 429 with error message", tc.path, r.Code, r.Header().Get("Retry-After"), r.Body.String())
		}
	}

	// Releasing one slot allows a subsequent import through (including >1 MiB multipart spill).
	releases[0]()
	releases = releases[1:]
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	f, err := mw.CreateFormFile("file", "books.csv")
	if err != nil {
		t.Fatal(err)
	}
	csv := "Title,Authors\nSpilled,Writer\n"
	if _, err := io.WriteString(f, csv+strings.Repeat("\n", (1<<20)+128)); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/api/v1/import/storygraph", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.AddCookie(cookie)
	r := httptest.NewRecorder()
	srv.ServeHTTP(r, req)
	if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"works_created":1`) {
		t.Fatalf("import after release = %d %s, want 200 with works_created:1", r.Code, r.Body.String())
	}
}

func newImportTestServer(t *testing.T, email string) (*Server, *sql.DB, string, *http.Cookie) {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	srv := newTestServer(Config{Auth: auth.NewStore(conn), Library: library.NewStore(conn, dir)})
	body := fmt.Sprintf(`{"email":%q,"display_name":"Test","password":"password123"}`, email)
	setup := httptest.NewRequest("POST", "/api/v1/auth/setup", strings.NewReader(body))
	setup.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, setup)
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup: %d %s", rec.Code, rec.Body.String())
	}
	return srv, conn, dir, rec.Result().Cookies()[0]
}

func TestCSVImportRowLimit400(t *testing.T) {
	t.Parallel()
	srv, conn, _, cookie := newImportTestServer(t, "lim@example.test")
	for _, tc := range []struct {
		path, header, row string
	}{
		{"/api/v1/import/storygraph", "Title,Authors\n", ",Writer\n"},
		{"/api/v1/import/goodreads", "Title,Author,Exclusive Shelf\n", ",Writer,read\n"},
	} {
		var b strings.Builder
		b.WriteString(tc.header)
		for range importer.MaxCSVRows + 1 {
			b.WriteString(tc.row)
		}
		req := httptest.NewRequest("POST", tc.path, strings.NewReader(b.String()))
		req.Header.Set("Content-Type", "text/csv")
		req.AddCookie(cookie)
		r := httptest.NewRecorder()
		srv.ServeHTTP(r, req)
		want := fmt.Sprintf("%s (%d)", importer.ErrTooManyRows.Error(), importer.MaxCSVRows)
		if r.Code != http.StatusBadRequest || !strings.Contains(r.Body.String(), want) {
			t.Fatalf("POST %s = %d %s, want 400 with %q", tc.path, r.Code, r.Body.String(), want)
		}
	}
	var count int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM works`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("works = %d err=%v, want 0", count, err)
	}
}

func buildImportMultipartBody(t *testing.T, field, filename, content string) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if field != "" {
		f, err := mw.CreateFormFile(field, filename)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(f, content); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf, mw.FormDataContentType()
}

func assertRedactedTempFileError(t *testing.T, label string, rec *httptest.ResponseRecorder, forbidden ...string) {
	t.Helper()
	body := rec.Body.String()
	if rec.Code != http.StatusInternalServerError || !strings.Contains(body, internalErrMsg) {
		t.Fatalf("%s = %d %s, want 500 %q", label, rec.Code, body, internalErrMsg)
	}
	for _, leak := range forbidden {
		if strings.Contains(body, leak) {
			t.Fatalf("%s leaked %q: %s", label, leak, body)
		}
	}
}

func TestCSVImportTempFileSpoolErrorRedacted(t *testing.T) {
	// Serial: mutates process-wide TMPDIR.
	srv, _, dir, cookie := newImportTestServer(t, "spool@example.test")
	missingTmp := filepath.Join(dir, "missing-spool-dir")
	t.Setenv("TMPDIR", missingTmp)
	payload := "Title,Authors\nBig,Writer\n" + strings.Repeat("\n", (1<<20)+64)
	forbidden := []string{missingTmp, "missing-spool-dir", "multipart-", "onshelf-import", "no such file"}
	for _, path := range []string{"/api/v1/import/storygraph", "/api/v1/import/goodreads"} {
		req := httptest.NewRequest("POST", path, strings.NewReader(payload))
		req.Header.Set("Content-Type", "text/csv")
		req.AddCookie(cookie)
		r := httptest.NewRecorder()
		srv.ServeHTTP(r, req)
		assertRedactedTempFileError(t, "POST "+path+" (raw)", r, forbidden...)

		mpBody, mpCT := buildImportMultipartBody(t, "file", "books.csv", payload)
		mpReq := httptest.NewRequest("POST", path, mpBody)
		mpReq.Header.Set("Content-Type", mpCT)
		mpReq.AddCookie(cookie)
		mpRec := httptest.NewRecorder()
		srv.ServeHTTP(mpRec, mpReq)
		assertRedactedTempFileError(t, "POST "+path+" (multipart)", mpRec, forbidden...)
	}
}

func TestCSVImportMultipartSpilledOpenErrorRedacted(t *testing.T) {
	t.Parallel()
	payload := "Title,Authors\nSpilled,Writer\n" + strings.Repeat("\n", maxMultipartMemory+64)
	mpBody, mpCT := buildImportMultipartBody(t, "file", "books.csv", payload)
	req := httptest.NewRequest("POST", "/api/v1/import/storygraph", mpBody)
	req.Header.Set("Content-Type", mpCT)
	if err := req.ParseMultipartForm(maxMultipartMemory); err != nil {
		t.Fatalf("ParseMultipartForm: %v", err)
	}
	// Remove the spilled temp file so FormFile("file") fails with os.PathError.
	if err := req.MultipartForm.RemoveAll(); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}
	rec := httptest.NewRecorder()
	_, _, err := openImportBody(rec, req)
	if !errors.Is(err, importer.ErrTempFile) {
		t.Fatalf("openImportBody err = %v, want ErrTempFile", err)
	}
	writeCSVRequestError(rec, err)
	assertRedactedTempFileError(t, "openImportBody missing temp file", rec, "multipart-", "no such file")

	// Missing 'file' field on a valid multipart body still returns 400.
	otherBody, otherCT := buildImportMultipartBody(t, "other", "books.csv", "Title,Authors\nA,B\n")
	otherReq := httptest.NewRequest("POST", "/api/v1/import/storygraph", otherBody)
	otherReq.Header.Set("Content-Type", otherCT)
	otherRec := httptest.NewRecorder()
	_, _, err = openImportBody(otherRec, otherReq)
	if !errors.Is(err, errMissingFileField) {
		t.Fatalf("missing file err = %v, want errMissingFileField", err)
	}
	writeCSVRequestError(otherRec, err)
	if otherRec.Code != http.StatusBadRequest {
		t.Fatalf("missing file status = %d %s, want 400", otherRec.Code, otherRec.Body.String())
	}
}

func TestCSVImportRequestErrorClassification(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want int
		msg  string
	}{
		{"max_bytes", &http.MaxBytesError{Limit: importer.MaxCSVBytes}, http.StatusRequestEntityTooLarge, importer.ErrCSVTooLarge.Error()},
		{"temp_file", fmt.Errorf("%w: parse multipart: open /secret/multipart-123: permission denied", importer.ErrTempFile), http.StatusInternalServerError, internalErrMsg},
		{"missing_file", errMissingFileField, http.StatusBadRequest, errMissingFileField.Error()},
		{"malformed", errors.New("multipart: NextPart: EOF"), http.StatusBadRequest, "multipart: NextPart: EOF"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			writeCSVRequestError(rec, tc.err)
			if rec.Code != tc.want || !strings.Contains(rec.Body.String(), tc.msg) {
				t.Fatalf("got %d %s, want %d containing %q", rec.Code, rec.Body.String(), tc.want, tc.msg)
			}
			if tc.want == http.StatusInternalServerError && strings.Contains(rec.Body.String(), "/secret") {
				t.Fatalf("leaked path: %s", rec.Body.String())
			}
		})
	}
}

func TestCSVImportErrorClassification(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want int
		msg  string
	}{
		{"max_bytes", &http.MaxBytesError{Limit: importer.MaxCSVBytes}, http.StatusRequestEntityTooLarge, importer.ErrCSVTooLarge.Error()},
		{"csv_too_large", importer.ErrCSVTooLarge, http.StatusRequestEntityTooLarge, importer.ErrCSVTooLarge.Error()},
		{"temp_file", fmt.Errorf("%w: create: open /secret/path: permission denied", importer.ErrTempFile), http.StatusInternalServerError, internalErrMsg},
		{"wrapped_temp_file", fmt.Errorf("read csv: %w: seek: bad fd", importer.ErrTempFile), http.StatusInternalServerError, internalErrMsg},
		{"too_many_rows", fmt.Errorf("%w (%d)", importer.ErrTooManyRows, importer.MaxCSVRows), http.StatusBadRequest, importer.ErrTooManyRows.Error()},
		{"too_many_isbns", fmt.Errorf("%w (%d)", importer.ErrTooManyISBNs, importer.MaxISBNTokens), http.StatusBadRequest, importer.ErrTooManyISBNs.Error()},
		{"invalid_input", library.ErrInvalidInput, http.StatusBadRequest, library.ErrInvalidInput.Error()},
		{"canceled", context.Canceled, http.StatusBadRequest, context.Canceled.Error()},
		{"deadline", context.DeadlineExceeded, http.StatusBadRequest, context.DeadlineExceeded.Error()},
		{"parse_err", &csv.ParseError{Line: 2, Err: csv.ErrQuote}, http.StatusBadRequest, csv.ErrQuote.Error()},
		{"missing_col", errors.New("missing required 'Title' column in StoryGraph CSV"), http.StatusBadRequest, "missing required 'Title'"},
		{"read_header", errors.New("read csv header: EOF"), http.StatusBadRequest, "read csv header: EOF"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			writeCSVImportError(rec, tc.err)
			var payload struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatalf("decode %q: %v", rec.Body.String(), err)
			}
			if rec.Code != tc.want || !strings.Contains(payload.Error, tc.msg) {
				t.Fatalf("got %d %q, want %d containing %q", rec.Code, payload.Error, tc.want, tc.msg)
			}
			if tc.want == http.StatusInternalServerError && strings.Contains(payload.Error, "/secret/path") {
				t.Fatalf("leaked path: %s", payload.Error)
			}
		})
	}
}
