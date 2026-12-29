package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/llm"
)

type extractionFixture struct {
	*mcpFixture
	conn      *sql.DB
	settings  *llm.Store
	extractor *llm.Extractor
	llmURL    string
	wakeMu    sync.Mutex
	wakes     []WorkerKind
}

func (f *extractionFixture) takeWakes() []WorkerKind {
	f.wakeMu.Lock()
	defer f.wakeMu.Unlock()
	out := f.wakes
	f.wakes = nil
	return out
}

// newExtractionFixture wires an Extractor and wake-recording hook against an LLM
// that never answers, so any save that waited on extraction would hang.
func newExtractionFixture(t *testing.T) *extractionFixture {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	settings, err := llm.NewStore(conn, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	hang := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // lets the server notice request cancelation
		<-r.Context().Done()
	}))
	t.Cleanup(hang.Close)
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	lib.SetLLMEnabledLookup(llm.EnabledTx)
	f := &extractionFixture{
		mcpFixture: &mcpFixture{t: t, conn: conn},
		conn:       conn,
		settings:   settings,
		extractor:  llm.NewExtractor(lib, settings),
		llmURL:     hang.URL,
	}
	srv := newTestServer(Config{Auth: auth.NewStore(conn), Library: lib, LLM: settings})
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := WithWorkerWake(r.Context(), func(kind WorkerKind) {
			f.wakeMu.Lock()
			f.wakes = append(f.wakes, kind)
			f.wakeMu.Unlock()
		})
		srv.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(hs.Close)
	f.url = hs.URL

	res, body := f.rest("POST", "/api/v1/auth/setup", nil, map[string]string{"email": "alex@example.test", "display_name": "Alex Reader", "password": "password123"})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("setup = %d: %s", res.StatusCode, body)
	}
	f.adminCookie = res.Cookies()[0]
	f.adminKey = f.createKey(f.adminCookie)
	if res, body := f.rest("POST", "/api/v1/users", f.adminCookie, map[string]string{"email": "sam@example.test", "display_name": "Sam", "password": "password123"}); res.StatusCode != http.StatusCreated {
		t.Fatalf("create member = %d: %s", res.StatusCode, body)
	}
	res, body = f.rest("POST", "/api/v1/auth/login", nil, map[string]string{"email": "sam@example.test", "password": "password123"})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("member login = %d: %s", res.StatusCode, body)
	}
	f.memberKey = f.createKey(res.Cookies()[0])
	f.workA = f.createWork(map[string]any{"title": "Work A", "status": "read"})
	f.workB = f.createWork(map[string]any{"title": "Work B", "status": "read"})
	return f
}

func (f *extractionFixture) setEnabled(enabled bool) {
	f.t.Helper()
	if _, err := f.settings.Save(context.Background(), llm.Update{Enabled: enabled, BaseURL: f.llmURL, ModelID: "m"}); err != nil {
		f.t.Fatal(err)
	}
}

// job returns the extraction status and job ID, or "" when none exists.
func (f *extractionFixture) job(userEmail, workID string) (string, string) {
	f.t.Helper()
	var status string
	var gen string
	err := f.conn.QueryRow(`SELECT e.status, e.job_id FROM impression_extractions e JOIN users u ON u.id = e.user_id WHERE u.email = ? AND e.work_id = ?`, userEmail, workID).Scan(&status, &gen)
	if err == sql.ErrNoRows {
		return "", ""
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return status, gen
}

func (f *extractionFixture) post(path string, cookie *http.Cookie, key string) (int, string) {
	f.t.Helper()
	req, _ := http.NewRequest("POST", f.url+path, nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	res, body := f.do(req)
	return res.StatusCode, string(body)
}

func (f *extractionFixture) importCSV(path, csv string) {
	f.t.Helper()
	req, _ := http.NewRequest("POST", f.url+path, strings.NewReader(csv))
	req.Header.Set("Content-Type", "text/csv")
	req.AddCookie(f.adminCookie)
	if res, body := f.do(req); res.StatusCode != http.StatusOK {
		f.t.Fatalf("import %s = %d: %s", path, res.StatusCode, body)
	}
}

func (f *extractionFixture) workID(title string) string {
	f.t.Helper()
	var id string
	if err := f.conn.QueryRow(`SELECT id FROM works WHERE title = ?`, title).Scan(&id); err != nil {
		f.t.Fatalf("work %q: %v", title, err)
	}
	return id
}

func TestImpressionExtractionEnqueuesWithoutBlockingSaves(t *testing.T) {
	t.Parallel()
	f := newExtractionFixture(t)
	const admin = "alex@example.test"
	f.setEnabled(true)
	f.takeWakes()

	start := time.Now()
	res, body := f.rest("PUT", "/api/v1/works/"+f.workA+"/user-state", f.adminCookie, map[string]any{"reflection": "Loved the ending"})
	if res.StatusCode != http.StatusOK || time.Since(start) > 5*time.Second {
		t.Fatalf("REST save = %d after %s: %s", res.StatusCode, time.Since(start), body)
	}
	if w := f.takeWakes(); !slices.Contains(w, WorkerExtractor) {
		t.Fatalf("REST save wakes = %v, want %v", w, WorkerExtractor)
	}
	var ub library.UserBook
	_ = json.Unmarshal(body, &ub)
	if ub.ImpressionExtraction == nil || ub.ImpressionExtraction.Status != library.ExtractionPending {
		t.Fatalf("REST response extraction %+v", ub.ImpressionExtraction)
	}
	// Run a pass concurrently against the hanging LLM to prove saves do not wait on it.
	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.extractor.RunOnce(runCtx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	if w := f.restWork(f.adminKey, f.workA); w.UserBook.ImpressionExtraction == nil || w.UserBook.ImpressionExtraction.Status != library.ExtractionPending {
		t.Fatalf("GET work extraction %+v", w.UserBook.ImpressionExtraction)
	}
	_, first := f.job(admin, f.workA)
	if res, _ := f.rest("PUT", "/api/v1/works/"+f.workA+"/user-state", f.adminCookie, map[string]any{"reflection": "Loved the ending", "status": "read"}); res.StatusCode != http.StatusOK {
		t.Fatal("status-only save failed")
	}
	if st, gen := f.job(admin, f.workA); st != library.ExtractionPending || gen != first {
		t.Fatalf("unchanged reflection re-enqueued: %s %s", st, gen)
	}

	var mcpBook library.UserBook
	f.takeWakes()
	f.ok(f.adminKey, "set_reading_status", map[string]any{"work_id": f.workB, "status": "read", "reflection": "Via MCP"}, &mcpBook)
	if mcpBook.ImpressionExtraction == nil || mcpBook.ImpressionExtraction.Status != library.ExtractionPending {
		t.Fatalf("MCP extraction %+v", mcpBook.ImpressionExtraction)
	}
	if w := f.takeWakes(); !slices.Contains(w, WorkerExtractor) {
		t.Fatalf("MCP save wakes = %v, want %v", w, WorkerExtractor)
	}

	goodreads := "Title,Author,Exclusive Shelf,My Review\nGR Book,Writer,read,Great fun\n"
	f.importCSV("/api/v1/import/goodreads", goodreads)
	st, imported := f.job(admin, f.workID("GR Book"))
	if st != library.ExtractionPending {
		t.Fatalf("goodreads import: %s", st)
	}
	f.importCSV("/api/v1/import/goodreads", goodreads)
	if _, gen := f.job(admin, f.workID("GR Book")); gen != imported {
		t.Fatalf("idempotent re-import re-enqueued: job %s", gen)
	}
	f.importCSV("/api/v1/import/storygraph", "Title,Authors,Read Status,Moods,Pace,Review\nSG Book,Writer,read,dark,fast,Grim\n")
	if st, _ := f.job(admin, f.workID("SG Book")); st != "" {
		t.Fatalf("locked StoryGraph impression queued %q", st)
	}
}

func TestImpressionExtractRoutes(t *testing.T) {
	t.Parallel()
	f := newExtractionFixture(t)
	const admin, member = "alex@example.test", "sam@example.test"
	extract := "/api/v1/works/" + f.workA + "/impression/extract"
	backfill := "/api/v1/impression-extractions/backfill"

	// Disabled: saves still succeed, and both routes return 409.
	if res, body := f.rest("PUT", "/api/v1/works/"+f.workA+"/user-state", f.adminCookie, map[string]any{"reflection": "Mine", "impression": map[string]any{"moods": []string{"sad"}}}); res.StatusCode != http.StatusOK {
		t.Fatalf("save = %d: %s", res.StatusCode, body)
	}
	f.reveal(f.workB)
	f.ok(f.memberKey, "set_reading_status", map[string]any{"work_id": f.workB, "status": "read", "reflection": "Sam's"}, &library.UserBook{})
	for _, path := range []string{extract, backfill} {
		if code, body := f.post(path, f.adminCookie, ""); code != http.StatusConflict || !strings.Contains(body, "disabled") {
			t.Fatalf("disabled %s = %d: %s", path, code, body)
		}
	}
	if st, _ := f.job(admin, f.workA); st != "" {
		t.Fatalf("manual impression queued %q", st)
	}
	if st, _ := f.job(member, f.workB); st != library.ExtractionFailed {
		t.Fatalf("disabled save status %q, want failed", st)
	}

	f.setEnabled(true)
	if code, body := f.post(extract, nil, f.memberKey); code != http.StatusNotFound {
		t.Fatalf("member re-extract of admin-only state = %d: %s", code, body)
	}
	code, body := f.post(extract, f.adminCookie, "")
	var ub library.UserBook
	_ = json.Unmarshal([]byte(body), &ub)
	if code != http.StatusAccepted || ub.ImpressionLocked || ub.Impression == nil || ub.ImpressionExtraction == nil || ub.ImpressionExtraction.Status != library.ExtractionPending {
		t.Fatalf("re-extract = %d: %s", code, body)
	}

	_, adminJob := f.job(admin, f.workA)
	// Backfill is caller-scoped: Sam's unlocked reflection queues; Alex's (already pending) does not repeat.
	if code, body := f.post(backfill, nil, f.memberKey); code != http.StatusAccepted || !strings.Contains(body, `"queued":1`) {
		t.Fatalf("member backfill = %d: %s", code, body)
	}
	if st, gen := f.job(admin, f.workA); st != library.ExtractionPending || gen != adminJob {
		t.Fatalf("member backfill touched admin job: %s %s", st, gen)
	}
	if st, _ := f.job(member, f.workB); st != library.ExtractionPending {
		t.Fatalf("member job %q", st)
	}
	if code, body := f.post(backfill, f.adminCookie, ""); code != http.StatusAccepted || !strings.Contains(body, `"queued":0`) {
		t.Fatalf("admin backfill = %d: %s", code, body)
	}
}

func TestMCPSetReadingStatusWakesExtractor(t *testing.T) {
	t.Parallel()
	f := newExtractionFixture(t)
	const admin = "alex@example.test"
	// Fail fast: the worker must record an outcome, not hang on the never-answering LLM.
	fail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(fail.Close)
	f.llmURL = fail.URL
	f.setEnabled(true)
	f.takeWakes()

	var ub library.UserBook
	f.ok(f.adminKey, "set_reading_status", map[string]any{"work_id": f.workB, "status": "read", "reflection": "Via MCP"}, &ub)
	if ub.ImpressionExtraction == nil || ub.ImpressionExtraction.Status != library.ExtractionPending {
		t.Fatalf("MCP extraction %+v", ub.ImpressionExtraction)
	}
	if w := f.takeWakes(); !slices.Contains(w, WorkerExtractor) {
		t.Fatalf("MCP save wakes = %v, want %v", w, WorkerExtractor)
	}
	f.extractor.RunOnce(t.Context())
	if st, _ := f.job(admin, f.workB); st != library.ExtractionFailed {
		t.Fatalf("extraction status %q, want failed", st)
	}
}
