package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/library"
)

func TestInteractiveTBRREST(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	path := "/api/v1/works/" + f.workB + "/user-state"
	for _, initial := range []string{"none", "tbr", "reading", "read", "dnf"} {
		res, body := f.restAs(f.adminKey, "PUT", path, map[string]any{"status": initial})
		if res.StatusCode != 200 {
			t.Fatalf("setup: %s", body)
		}
		res, body = f.restAs(f.adminKey, "PUT", path, map[string]any{"status": "tbr", "status_if_unset": true})
		if res.StatusCode != 200 {
			t.Fatalf("update: %s", body)
		}
		var state library.UserBook
		if err := json.Unmarshal(body, &state); err != nil {
			t.Fatal(err)
		}
		want := initial
		if want == "none" {
			want = "tbr"
		}
		if state.Status != want {
			t.Fatalf("%s: %s", initial, state.Status)
		}
		res, body = f.restAs(f.adminKey, "POST", "/api/v1/works", map[string]any{"title": "Kindred", "isbn": "9780807083697", "status": "tbr", "status_if_unset": true})
		if res.StatusCode != http.StatusCreated {
			t.Fatalf("matched: %s", body)
		}
		var w library.WorkDetail
		if err := json.Unmarshal(body, &w); err != nil {
			t.Fatal(err)
		}
		if w.ID != f.workB || w.UserBook.Status != want {
			t.Fatalf("matched: %+v", w)
		}
	}
	for _, body := range []map[string]any{{"status_if_unset": true}, {"status": "read", "status_if_unset": true}} {
		for _, req := range []struct{ method, path string }{{"POST", "/api/v1/works"}, {"PUT", path}} {
			body["title"] = "Invalid"
			if req.method == "PUT" {
				delete(body, "title")
			}
			res, data := f.restAs(f.adminKey, req.method, req.path, body)
			if res.StatusCode != 400 {
				t.Fatalf("invalid: %d %s", res.StatusCode, data)
			}
		}
	}
	for _, status := range []string{"read", "none"} {
		res, body := f.restAs(f.adminKey, "POST", "/api/v1/works", map[string]any{"title": "Explicit " + status, "status": status})
		if res.StatusCode != 201 {
			t.Fatalf("explicit: %s", body)
		}
		var w library.WorkDetail
		if err := json.Unmarshal(body, &w); err != nil || w.UserBook.Status != status || len(w.ReadRuns) != 0 {
			t.Fatalf("explicit: %+v %v", w, err)
		}
	}
}

func TestInteractiveTBRMatchedAndExplicitREST(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	create := func(key, title, status string, conditional bool) library.WorkDetail {
		t.Helper()
		input := map[string]any{"title": title, "status": status}
		if conditional {
			input["status_if_unset"] = true
		}
		res, body := f.restAs(key, "POST", "/api/v1/works", input)
		if res.StatusCode != http.StatusCreated {
			t.Fatalf("create: %d %s", res.StatusCode, body)
		}
		var w library.WorkDetail
		if err := json.Unmarshal(body, &w); err != nil {
			t.Fatal(err)
		}
		return w
	}
	original := create(f.adminKey, "Direct matched REST", "none", false)
	for _, key := range []string{f.adminKey, f.memberKey} {
		w := create(key, "Direct matched REST", "tbr", true)
		if w.ID != original.ID || w.UserBook.Status != "tbr" {
			t.Fatalf("matched: %+v", w)
		}
	}
	w := create(f.adminKey, "Direct new REST", "tbr", true)
	if w.UserBook.Status != "tbr" || len(w.ReadRuns) != 0 {
		t.Fatalf("new: %+v", w)
	}
	path := "/api/v1/works/" + original.ID + "/user-state"
	res, body := f.restAs(f.adminKey, "PUT", path, map[string]any{"status": "read"})
	if res.StatusCode != 200 {
		t.Fatalf("setup: %s", body)
	}
	w = create(f.adminKey, "Direct matched REST", "tbr", false)
	if w.ID != original.ID || w.UserBook.Status != "tbr" {
		t.Fatalf("explicit create: %+v", w)
	}
	res, body = f.restAs(f.adminKey, "PUT", path, map[string]any{"status": "read"})
	if res.StatusCode != 200 {
		t.Fatalf("setup: %s", body)
	}
	res, body = f.restAs(f.adminKey, "PUT", path, map[string]any{"status": "tbr"})
	var state library.UserBook
	if res.StatusCode != 200 {
		t.Fatalf("update: %s", body)
	}
	if err := json.Unmarshal(body, &state); err != nil || state.Status != "tbr" {
		t.Fatalf("explicit update: %+v %v", state, err)
	}
}

func TestPrintAcquisitionTBRRESTAndMCP(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	status := func(key, id string) string {
		t.Helper()
		return f.restWork(key, id).UserBook.Status
	}

	f.reveal(f.workB)
	// REST copy add keeps the copy-only response and defaults the caller only.
	res, body := f.restAs(f.memberKey, "POST", "/api/v1/works/"+f.workB+"/copies", map[string]any{"format": "paperback"})
	var created map[string]any
	if res.StatusCode != http.StatusCreated || json.Unmarshal(body, &created) != nil || created["format"] != "paperback" || created["user_book"] != nil || created["status"] != nil {
		t.Fatalf("REST copy: %d %s", res.StatusCode, body)
	}
	if got := status(f.memberKey, f.workB); got != "tbr" {
		t.Fatalf("member after REST copy: %q", got)
	}
	if got := status(f.adminKey, f.workB); got != "none" {
		t.Fatalf("admin affected by member copy: %q", got)
	}

	// MCP: print preserves an active status; digital leaves unset alone; print defaults unset.
	if res, body := f.restAs(f.adminKey, "PUT", "/api/v1/works/"+f.workB+"/user-state", map[string]any{"status": "reading"}); res.StatusCode != http.StatusOK {
		t.Fatalf("setup reading: %s", body)
	}
	var c library.Copy
	f.ok(f.adminKey, "mark_copy_owned", map[string]any{"work_id": f.workB, "format": "hardcover"}, &c)
	if got := status(f.adminKey, f.workB); c.Format != "hardcover" || got != "reading" {
		t.Fatalf("MCP active preserved: %+v %q", c, got)
	}
	digital := f.createWork(map[string]any{"title": "Digital Only"})
	f.ok(f.adminKey, "mark_copy_owned", map[string]any{"work_id": digital, "format": "ebook"}, &c)
	if got := status(f.adminKey, digital); got != "none" {
		t.Fatalf("MCP ebook: %q", got)
	}
	f.ok(f.adminKey, "mark_copy_owned", map[string]any{"work_id": digital}, &c)
	if got := status(f.adminKey, digital); c.Format != "paperback" || got != "tbr" {
		t.Fatalf("MCP default print: %+v %q", c, got)
	}

	// Bulk ISBN and StoryGraph imports default the importing caller's new print copies.
	upload := func(path, contentType, data string) {
		t.Helper()
		req, _ := http.NewRequest("POST", f.url+path, strings.NewReader(data))
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("Authorization", "Bearer "+f.memberKey)
		if res, body := f.do(req); res.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d %s", path, res.StatusCode, body)
		}
	}
	upload("/api/v1/import/isbns?format=hardcover", "text/plain", "9780441478125\n")
	if got := status(f.memberKey, f.workA); got != "tbr" {
		t.Fatalf("member after ISBN import: %q", got)
	}
	csv := "Title,Authors,Format,Read Status,Owned?\nSG Blank,Writer,paperback,,Yes\nSG Read,Writer,hardcover,read,Yes\n"
	for range 2 {
		upload("/api/v1/import/storygraph", "text/csv", csv)
	}
	res, body = f.restAs(f.memberKey, "GET", "/api/v1/works?q=Writer", nil)
	var list struct {
		Works []library.WorkSummary `json:"works"`
		Total int                   `json:"total"`
	}
	if res.StatusCode != http.StatusOK || json.Unmarshal(body, &list) != nil || list.Total != 2 {
		t.Fatalf("storygraph works: %d %s", res.StatusCode, body)
	}
	for _, w := range list.Works {
		want := map[string]string{"SG Blank": "tbr", "SG Read": "read"}[w.Title]
		if w.UserStatus != want || w.OwnedCopies != 1 {
			t.Fatalf("storygraph %s: %+v", w.Title, w)
		}
	}
}
