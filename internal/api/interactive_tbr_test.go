package api

import (
	"encoding/json"
	"net/http"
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
