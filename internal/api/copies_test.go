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

func TestCopyDeleteAndOwnershipIsolation(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	res, body := f.rest("POST", "/api/v1/works/"+f.workA+"/copies", f.adminCookie, map[string]any{"format": "hardcover", "quantity": 2, "lent_to": "Alice"})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create: %d %s", res.StatusCode, body)
	}
	var c library.Copy
	if err := json.Unmarshal(body, &c); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/copies/" + c.ID

	// A household member cannot see or touch the owner's manual copy.
	if res, body := f.restAs(f.memberKey, "PATCH", path, map[string]any{"quantity": 9}); res.StatusCode != http.StatusNotFound {
		t.Fatalf("member patch = %d: %s", res.StatusCode, body)
	}
	if res, body := f.restAs(f.memberKey, "DELETE", path, nil); res.StatusCode != http.StatusNotFound {
		t.Fatalf("member delete = %d: %s", res.StatusCode, body)
	}
	var quantity int
	var lentTo string
	if err := f.conn.QueryRow(`SELECT quantity, lent_to FROM copies WHERE id = ?`, c.ID).Scan(&quantity, &lentTo); err != nil {
		t.Fatal(err)
	}
	if quantity != 2 || lentTo != "Alice" {
		t.Fatalf("owner copy changed by member: quantity=%d lent_to=%q", quantity, lentTo)
	}

	// The owner deletes it, and the row leaves persistence.
	if res, body := f.rest("DELETE", path, f.adminCookie, nil); res.StatusCode != http.StatusNoContent {
		t.Fatalf("owner delete = %d: %s", res.StatusCode, body)
	}
	var n int
	if err := f.conn.QueryRow(`SELECT COUNT(*) FROM copies WHERE id = ?`, c.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("copy rows after delete = %d, %v", n, err)
	}
	if res, body := f.rest("DELETE", "/api/v1/copies/missing", f.adminCookie, nil); res.StatusCode != http.StatusNotFound {
		t.Fatalf("missing delete = %d: %s", res.StatusCode, body)
	}
}
