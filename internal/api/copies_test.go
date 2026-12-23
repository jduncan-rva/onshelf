package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/library"
)

func TestCopyPartialPatch(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	res, body := f.rest("POST", "/api/v1/works/"+f.workA+"/copies", f.adminCookie, map[string]any{"format": "hardcover", "quantity": 3, "lent_to": "Alice", "notes": "signed", "acquired_at": "2026-01-01"})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create: %d %s", res.StatusCode, body)
	}
	var c library.Copy
	if err := json.Unmarshal(body, &c); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/copies/" + c.ID
	patch := func(input map[string]any, status int) {
		t.Helper()
		r, b := f.rest("PATCH", path, f.adminCookie, input)
		if r.StatusCode != status {
			t.Fatalf("patch %v: %d %s", input, r.StatusCode, b)
		}
		if status == http.StatusOK {
			if err := json.Unmarshal(b, &c); err != nil {
				t.Fatal(err)
			}
		}
	}
	patch(map[string]any{"quantity": 4, "format": "  ", "edition_id": "ignored", "source": "ignored"}, 200)
	if c.Format != "hardcover" || c.Quantity != 4 || c.LentTo != "Alice" || c.Notes != "signed" || c.AcquiredAt != "2026-01-01" || c.Source != "manual" {
		t.Fatalf("preservation: %+v", c)
	}
	patch(map[string]any{"lent_to": "", "notes": "", "acquired_at": ""}, 200)
	if c.LentTo != "" || c.Notes != "" || c.AcquiredAt != "" || c.Format != "hardcover" || c.Quantity != 4 {
		t.Fatalf("clear: %+v", c)
	}
	patch(map[string]any{"format": "unknown"}, 400)
	patch(map[string]any{"unexpected": true}, 400)
	r, _ := f.rest("PATCH", "/api/v1/copies/missing", f.adminCookie, map[string]any{})
	if r.StatusCode != 404 {
		t.Fatalf("missing: %d", r.StatusCode)
	}
}
