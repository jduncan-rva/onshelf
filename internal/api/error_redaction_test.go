package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/importer"
	"github.com/jduncan-rva/onshelf/internal/library"
)

const leakyErr = "SQL logic error: no such table: works (/var/lib/onshelf/onshelf.db)"

func assertRedacted(t *testing.T, what, body string) {
	t.Helper()
	for _, leak := range []string{"SQL", "no such table", "/var/lib", ".db"} {
		if strings.Contains(body, leak) {
			t.Fatalf("%s leaked %q: %s", what, leak, body)
		}
	}
	if !strings.Contains(body, "internal server error") {
		t.Fatalf("%s: want generic message, got %s", what, body)
	}
}

func TestInternalErrorsAreRedacted(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	if _, err := f.conn.Exec(`ALTER TABLE works RENAME TO works_gone`); err != nil {
		t.Fatal(err)
	}

	res, body := f.rest("GET", "/api/v1/works/"+f.workA, f.adminCookie, nil)
	if res.StatusCode != http.StatusInternalServerError {
		t.Fatalf("REST status = %d: %s", res.StatusCode, body)
	}
	assertRedacted(t, "REST", string(body))

	res, body = f.rest("GET", "/api/v1/offline-snapshot", f.adminCookie, nil)
	if res.StatusCode != http.StatusInternalServerError {
		t.Fatalf("snapshot status = %d: %s", res.StatusCode, body)
	}
	assertRedacted(t, "snapshot", string(body))

	tr := f.call(f.adminKey, "get_work", map[string]any{"work_id": f.workA})
	if !tr.IsError || len(tr.Content) == 0 {
		t.Fatalf("get_work: want tool error, got %+v", tr)
	}
	assertRedacted(t, "MCP", tr.Content[0].Text)

	tr = f.call(f.adminKey, "get_up_next", map[string]any{})
	if !tr.IsError || len(tr.Content) == 0 {
		t.Fatalf("get_up_next: want tool error, got %+v", tr)
	}
	assertRedacted(t, "MCP get_up_next", tr.Content[0].Text)

	// Validation errors stay specific.
	f.fails(f.adminKey, "get_work", map[string]any{}, "work_id")
}

func TestCSVImportRedactsInternalErrors(t *testing.T) {
	t.Parallel()
	s := newTestServer(t, Config{})
	run := func(err error) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/v1/import/storygraph", strings.NewReader("x"))
		req = withCaller(req, &auth.User{}, nil)
		s.handleCSVImport(rec, req, func(context.Context, *library.Store, string, io.Reader) (*importer.Summary, error) {
			return nil, err
		})
		return rec
	}
	if rec := run(errors.New(leakyErr)); rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", rec.Code)
	} else {
		assertRedacted(t, "import", rec.Body.String())
	}
	rec := run(errors.New("missing required 'Title' column in StoryGraph CSV"))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "missing required 'Title'") {
		t.Fatalf("validation = %d %s", rec.Code, rec.Body.String())
	}
}
