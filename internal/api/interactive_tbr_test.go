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
