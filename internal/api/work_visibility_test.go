package api

import (
	"database/sql"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestPrivateWorkWritesAreNotFound(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	count := func(table string) (n int) {
		t.Helper()
		if err := f.conn.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE work_id = ? AND user_id = (SELECT id FROM users WHERE email = 'sam@example.test')`, f.workB).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, rt := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/enrich", nil},
		{"POST", "/read-runs", map[string]any{"status": "finished"}},
		{"POST", "/copies", map[string]any{"format": "paperback"}},
		{"PUT", "/user-state", map[string]any{"status": "tbr"}},
	} {
		for _, id := range []string{f.workB, "missing-work"} {
			if res, body := f.restAs(f.memberKey, rt.method, "/api/v1/works/"+id+rt.path, rt.body); res.StatusCode != http.StatusNotFound {
				t.Fatalf("%s %s = %d: %s", rt.method, rt.path, res.StatusCode, body)
			}
		}
	}
	f.fails(f.memberKey, "log_read_run", map[string]any{"work_id": f.workB}, "work not found")
	f.fails(f.memberKey, "set_reading_status", map[string]any{"work_id": f.workB, "status": "tbr"}, "work not found")
	f.fails(f.memberKey, "mark_copy_owned", map[string]any{"work_id": f.workB, "format": "hardcover"}, "work not found")
	if n := count("user_books") + count("read_runs"); n != 0 {
		t.Fatalf("rows written for invisible work: %d", n)
	}
	var copies int
	if err := f.conn.QueryRow(`SELECT COUNT(*) FROM copies WHERE work_id = ?`, f.workB).Scan(&copies); err != nil || copies != 0 {
		t.Fatalf("copies = %d, %v", copies, err)
	}

	// A household-owned work stays attachable.
	if res, body := f.restAs(f.memberKey, "PUT", "/api/v1/works/"+f.workA+"/user-state", map[string]any{"status": "tbr"}); res.StatusCode != http.StatusOK {
		t.Fatalf("owned work user-state = %d: %s", res.StatusCode, body)
	}
}

func TestPrivateWorkDeleteIsNotFound(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	if res, body := f.restAs(f.adminKey, "PUT", "/api/v1/works/"+f.workB+"/user-state", map[string]any{"status": "tbr"}); res.StatusCode != http.StatusOK {
		t.Fatalf("owner user-state = %d: %s", res.StatusCode, body)
	}
	for _, id := range []string{f.workB, "missing-work"} {
		if res, body := f.restAs(f.memberKey, "DELETE", "/api/v1/works/"+id, nil); res.StatusCode != http.StatusNotFound {
			t.Fatalf("member delete %s = %d: %s", id, res.StatusCode, body)
		}
	}
	var works int
	var status string
	if err := f.conn.QueryRow(`SELECT COUNT(*) FROM works WHERE id = ?`, f.workB).Scan(&works); err != nil || works != 1 {
		t.Fatalf("work rows = %d, %v", works, err)
	}
	if err := f.conn.QueryRow(`SELECT status FROM user_books WHERE work_id = ? AND user_id = (SELECT id FROM users WHERE email = 'alex@example.test')`, f.workB).Scan(&status); err != nil || status != "tbr" {
		t.Fatalf("owner state = %q, %v", status, err)
	}
}

func TestCoverAndPhotoVisibility(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	var covers string
	if err := f.conn.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&covers); err != nil {
		t.Fatal(err)
	}
	coversDir := filepath.Join(filepath.Dir(covers), "covers")
	if err := os.MkdirAll(coversDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(coversDir, "c.png"), []byte("\x89PNG\r\n\x1a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := f.conn.Exec(`UPDATE works SET cover_path = 'c.png' WHERE id = ?`, f.workB); err != nil {
		t.Fatal(err)
	}
	if res, _ := f.restAs("", "GET", "/api/v1/covers/"+f.workB, nil); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous cover = %d", res.StatusCode)
	}
	if res, _ := f.restAs(f.memberKey, "GET", "/api/v1/covers/"+f.workB, nil); res.StatusCode != http.StatusNotFound {
		t.Fatalf("invisible cover = %d", res.StatusCode)
	}
	f.reveal(f.workB)
	res, _ := f.restAs(f.memberKey, "GET", "/api/v1/covers/"+f.workB, nil)
	if res.StatusCode != http.StatusOK || res.Header.Get("Cache-Control") != "private, max-age=86400" {
		t.Fatalf("visible cover = %d cc=%q", res.StatusCode, res.Header.Get("Cache-Control"))
	}
}

// reveal makes an unowned work visible to Sam, the fixture member, so tests
// can attach personal state to a work another user created.
func (f *mcpFixture) reveal(workID string) {
	f.t.Helper()
	if _, err := f.conn.Exec(`INSERT OR IGNORE INTO user_books (user_id, work_id, status, date_added, updated_at)
		SELECT id, ?, 'none', '2025-01-01', 0 FROM users WHERE email = 'sam@example.test'`, workID); err != nil {
		f.t.Fatal(err)
	}
}

// revealWorkTo gives userID an empty personal entry so an unowned work
// created by someone else is attachable in direct-store tests.
func revealWorkTo(t *testing.T, conn *sql.DB, userID, workID string) {
	t.Helper()
	if _, err := conn.Exec(`INSERT OR IGNORE INTO user_books (user_id, work_id, status, date_added, updated_at) VALUES (?, ?, 'none', '2025-01-01', 0)`, userID, workID); err != nil {
		t.Fatal(err)
	}
}
