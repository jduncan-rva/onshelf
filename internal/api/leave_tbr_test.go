package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/library"
)

func TestLeaveTBRRESTAndMCP(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	path := "/api/v1/works/" + f.workA + "/leave-tbr"
	copies := f.restWork(f.adminKey, f.workA).Copies
	if len(copies) != 1 {
		t.Fatalf("fixture copies: %+v", copies)
	}
	confirmed := []map[string]any{{"id": copies[0].ID, "format": copies[0].Format, "quantity": copies[0].Quantity}}
	for _, tc := range []struct {
		key  string
		body any
		want int
	}{
		{f.adminKey, map[string]any{}, http.StatusBadRequest},
		{f.adminKey, map[string]any{"copies": []any{}}, http.StatusConflict},
		{f.adminKey, map[string]any{"copies": []map[string]any{{"id": copies[0].ID, "format": copies[0].Format, "quantity": 2}}}, http.StatusConflict},
		{f.memberKey, map[string]any{"copies": confirmed}, http.StatusNotFound},
	} {
		if res, body := f.restAs(tc.key, "POST", path, tc.body); res.StatusCode != tc.want {
			t.Fatalf("%v: %d %s", tc.body, res.StatusCode, body)
		}
	}
	if got := f.restWork(f.adminKey, f.workA); len(got.Copies) != 1 || got.UserBook.Status != "tbr" {
		t.Fatalf("rejected request mutated: %+v", got)
	}
	res, body := f.restAs(f.adminKey, "POST", path, map[string]any{"copies": confirmed})
	var out struct{ Visible *bool }
	if res.StatusCode != http.StatusOK || json.Unmarshal(body, &out) != nil || out.Visible == nil || *out.Visible {
		t.Fatalf("leave: %d %s", res.StatusCode, body)
	}
	if res, _ := f.restAs(f.adminKey, "GET", "/api/v1/works/"+f.workA, nil); res.StatusCode != http.StatusNotFound {
		t.Fatalf("left work still visible: %d", res.StatusCode)
	}

	var ub library.UserBook
	f.ok(f.adminKey, "set_reading_status", map[string]any{"work_id": f.workB, "status": "tbr", "rating": 4}, &ub)
	var left struct{ Visible bool }
	f.ok(f.adminKey, "leave_tbr", map[string]any{"work_id": f.workB, "copies": []any{}}, &left)
	if !left.Visible {
		t.Fatal("rated work should stay visible")
	}
	if got := f.restWork(f.adminKey, f.workB).UserBook; got.Status != "none" || got.Rating == nil {
		t.Fatalf("personal data lost: %+v", got)
	}
	f.fails(f.adminKey, "leave_tbr", map[string]any{"work_id": f.workB, "copies": []any{}}, "leave_tbr")
}
