package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/library"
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
