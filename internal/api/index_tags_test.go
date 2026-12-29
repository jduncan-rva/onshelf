package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/llm"
)

func TestWorkTagIndexRoutes(t *testing.T) {
	t.Parallel()
	f := newExtractionFixture(t)
	indexPath := "/api/v1/works/" + f.workA + "/tags/index"
	backfillPath := "/api/v1/works/tags/backfill"

	// Disabled returns 409 for both routes.
	for _, path := range []string{indexPath, backfillPath} {
		if code, body := f.post(path, f.adminCookie, ""); code != http.StatusConflict || !strings.Contains(body, "LLM features are disabled") {
			t.Fatalf("disabled %s = %d: %s", path, code, body)
		}
	}

	f.setEnabled(true)
	// Member cannot index a work they cannot see (workA is admin's unowned work).
	if code, body := f.post(indexPath, nil, f.memberKey); code != http.StatusNotFound {
		t.Fatalf("member index of hidden work = %d: %s", code, body)
	}

	code, body := f.post(indexPath, f.adminCookie, "")
	var detail library.WorkDetail
	if err := json.Unmarshal([]byte(body), &detail); err != nil {
		t.Fatalf("decode detail: %v (%s)", err, body)
	}
	if code != http.StatusAccepted || detail.IndexTagsStatus != "pending" {
		t.Fatalf("index = %d: %s", code, body)
	}

	// Admin backfill queues only workB (workA is already pending).
	if code, body := f.post(backfillPath, f.adminCookie, ""); code != http.StatusAccepted || !strings.Contains(body, `"queued":1`) {
		t.Fatalf("admin backfill = %d: %s", code, body)
	}
	if code, body := f.post(backfillPath, f.adminCookie, ""); code != http.StatusAccepted || !strings.Contains(body, `"queued":0`) {
		t.Fatalf("repeat backfill = %d: %s", code, body)
	}
}

func TestWorkTagIndexBackfillExcludesHiddenWork(t *testing.T) {
	t.Parallel()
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
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	lib.SetLLMEnabledLookup(llm.EnabledTx)
	hs := httptest.NewServer(newTestServer(Config{Auth: auth.NewStore(conn), Library: lib, LLM: settings}))
	t.Cleanup(hs.Close)

	f := &mcpFixture{t: t, url: hs.URL, conn: conn}
	res, body := f.rest("POST", "/api/v1/auth/setup", nil, map[string]string{"email": "alex@example.test", "display_name": "Alex Reader", "password": "password123"})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("setup = %d: %s", res.StatusCode, body)
	}
	f.adminCookie = res.Cookies()[0]
	if res, body := f.rest("POST", "/api/v1/users", f.adminCookie, map[string]string{"email": "sam@example.test", "display_name": "Sam", "password": "password123"}); res.StatusCode != http.StatusCreated {
		t.Fatalf("create member = %d: %s", res.StatusCode, body)
	}
	res, body = f.rest("POST", "/api/v1/auth/login", nil, map[string]string{"email": "sam@example.test", "password": "password123"})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("member login = %d: %s", res.StatusCode, body)
	}
	memberKey := f.createKey(res.Cookies()[0])

	// User A creates an unindexed, unlocked, private unowned work while LLM is disabled.
	hiddenWork := f.createWork(map[string]any{"title": "Hidden Unindexed", "status": "read"})
	if _, err := settings.Save(context.Background(), llm.Update{Enabled: true, BaseURL: "http://127.0.0.1:1", ModelID: "m"}); err != nil {
		t.Fatal(err)
	}

	status := func() string {
		t.Helper()
		var st string
		if err := conn.QueryRow(`SELECT index_tags_status FROM works WHERE id = ?`, hiddenWork).Scan(&st); err != nil {
			t.Fatal(err)
		}
		return st
	}
	if st := status(); st != "" {
		t.Fatalf("setup hidden work index_tags_status = %q, want empty", st)
	}

	backfill := func(cookie *http.Cookie, key string) (int, int, string) {
		t.Helper()
		req, _ := http.NewRequest("POST", f.url+"/api/v1/works/tags/backfill", nil)
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		r, b := f.do(req)
		var resp struct {
			Queued int `json:"queued"`
		}
		if err := json.Unmarshal(b, &resp); err != nil {
			t.Fatalf("decode backfill response: %v (%s)", err, b)
		}
		return r.StatusCode, resp.Queued, string(b)
	}

	if code, queued, raw := backfill(nil, memberKey); code != http.StatusAccepted || queued != 0 {
		t.Fatalf("member backfill = %d queued=%d: %s", code, queued, raw)
	}
	if st := status(); st != "" {
		t.Fatalf("after member backfill hidden work index_tags_status = %q, want empty", st)
	}

	// Confirm the work is eligible when requested by its owner.
	if code, queued, raw := backfill(f.adminCookie, ""); code != http.StatusAccepted || queued != 1 {
		t.Fatalf("admin backfill = %d queued=%d: %s", code, queued, raw)
	}
	if st := status(); st != "pending" {
		t.Fatalf("after admin backfill hidden work index_tags_status = %q, want pending", st)
	}

	// Single-work tag indexing also succeeds with a nil Extractor.
	req, _ := http.NewRequest("POST", f.url+"/api/v1/works/"+hiddenWork+"/tags/index", nil)
	req.AddCookie(f.adminCookie)
	r, b := f.do(req)
	var detail library.WorkDetail
	if err := json.Unmarshal(b, &detail); err != nil {
		t.Fatalf("decode index response: %v (%s)", err, b)
	}
	if r.StatusCode != http.StatusAccepted || detail.IndexTagsStatus != "pending" {
		t.Fatalf("admin index with nil Extractor = %d status=%q: %s", r.StatusCode, detail.IndexTagsStatus, b)
	}
}

func TestAutomaticWorkTagQueueingUsesEnabledSettings(t *testing.T) {
	t.Parallel()
	f := newExtractionFixture(t)
	status := func(id string) string {
		t.Helper()
		var st string
		if err := f.conn.QueryRow(`SELECT index_tags_status FROM works WHERE id = ?`, id).Scan(&st); err != nil {
			t.Fatal(err)
		}
		return st
	}
	if st := status(f.createWork(map[string]any{"title": "Disabled Work"})); st != "" {
		t.Fatalf("disabled create queued %q", st)
	}
	f.setEnabled(true)
	if st := status(f.createWork(map[string]any{"title": "Enabled Work"})); st != "pending" {
		t.Fatalf("enabled create status %q, want pending", st)
	}
}
