package api

import (
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/library"
)

func TestContentWarningsRESTLifecycleAndValidation(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)

	// Empty work returns non-nil empty content_warnings array on GET /works/{id} and /check.
	res, body := f.restAs(f.adminKey, "GET", "/api/v1/works/"+f.workA, nil)
	if res.StatusCode != http.StatusOK || !strings.Contains(string(body), `"content_warnings":[]`) {
		t.Fatalf("initial GET work = %d: %s", res.StatusCode, body)
	}
	res, body = f.restAs(f.adminKey, "GET", "/api/v1/check?q=9780441478125", nil)
	if res.StatusCode != http.StatusOK || !strings.Contains(string(body), `"content_warnings":[]`) {
		t.Fatalf("initial GET check = %d: %s", res.StatusCode, body)
	}

	// Non-JSON Content-Type rejected with 415 on writes.
	req, _ := http.NewRequest("POST", f.url+"/api/v1/works/"+f.workA+"/content-warnings", strings.NewReader(`{"label":"Fire"}`))
	req.Header.Set("Authorization", "Bearer "+f.adminKey)
	req.Header.Set("Content-Type", "text/plain")
	if res, body := f.do(req); res.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("POST text/plain = %d, want 415: %s", res.StatusCode, body)
	}

	// Create canonical and custom warnings.
	res, body = f.restAs(f.adminKey, "POST", "/api/v1/works/"+f.workA+"/content-warnings", map[string]any{
		"label": "Animal abuse", "severity": "moderate", "note": "Brief scene", "source_url": "https://example.test/cw",
	})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("POST canonical cw = %d: %s", res.StatusCode, body)
	}
	var cw1 library.ContentWarning
	if err := json.Unmarshal(body, &cw1); err != nil {
		t.Fatalf("decode cw1: %v", err)
	}
	if cw1.WorkID != f.workA || cw1.Domain != "Animals" || cw1.Severity != "moderate" || cw1.Source != "manual" {
		t.Fatalf("cw1 = %+v", cw1)
	}

	res, body = f.restAs(f.adminKey, "POST", "/api/v1/works/"+f.workA+"/content-warnings", map[string]any{
		"label": "Admin Only Custom", "severity": "graphic",
	})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("POST custom cw = %d: %s", res.StatusCode, body)
	}
	var cw2 library.ContentWarning
	if err := json.Unmarshal(body, &cw2); err != nil {
		t.Fatalf("decode cw2: %v", err)
	}
	if cw2.Domain != "" || cw2.Severity != "graphic" {
		t.Fatalf("cw2 = %+v", cw2)
	}

	// Bad severity, bad URL, unknown field, duplicate label -> 400.
	for name, payload := range map[string]map[string]any{
		"bad severity": {"label": "Fire", "severity": "extreme"},
		"bad url":      {"label": "Fire", "source_url": "javascript:alert(1)"},
		"unknown":      {"label": "Fire", "extra": true},
		"duplicate":    {"label": "  animal   ABUSE "},
	} {
		res, body := f.restAs(f.adminKey, "POST", "/api/v1/works/"+f.workA+"/content-warnings", payload)
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: POST = %d, want 400: %s", name, res.StatusCode, body)
		}
	}

	// Another user's private work (workB is unowned/untracked by Sam) -> 404 on write and read.
	res, body = f.restAs(f.memberKey, "POST", "/api/v1/works/"+f.workB+"/content-warnings", map[string]any{"label": "Fire"})
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("member POST private workB = %d, want 404: %s", res.StatusCode, body)
	}
	res, body = f.restAs(f.memberKey, "PATCH", "/api/v1/content-warnings/"+cw1.ID, map[string]any{"label": "Fire"})
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("member PATCH private workA warning = %d, want 404: %s", res.StatusCode, body)
	}
	res, body = f.restAs(f.memberKey, "DELETE", "/api/v1/content-warnings/"+cw1.ID, nil)
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("member DELETE private workA warning = %d, want 404: %s", res.StatusCode, body)
	}

	// Check GET /works/{id} and GET /check return warnings ordered graphic -> moderate.
	detail := f.restWork(f.adminKey, f.workA)
	if got := warningLabels(detail.ContentWarnings); !slices.Equal(got, []string{"Admin Only Custom", "Animal abuse"}) {
		t.Fatalf("GET work warnings = %v", got)
	}
	res, body = f.restAs(f.adminKey, "GET", "/api/v1/check?q=9780441478125", nil)
	var chk library.CheckResult
	if res.StatusCode != http.StatusOK || json.Unmarshal(body, &chk) != nil || chk.Work == nil {
		t.Fatalf("GET check = %d: %s", res.StatusCode, body)
	}
	if got := warningLabels(chk.Work.ContentWarnings); !slices.Equal(got, []string{"Admin Only Custom", "Animal abuse"}) {
		t.Fatalf("GET check warnings = %v", got)
	}

	// Vocabulary is scoped to visible works: admin sees household labels; Sam sees canonical only.
	var adminVocab, memberVocab library.ContentWarningVocabulary
	res, body = f.restAs(f.adminKey, "GET", "/api/v1/content-warnings", nil)
	if res.StatusCode != http.StatusOK || json.Unmarshal(body, &adminVocab) != nil {
		t.Fatalf("admin GET vocab = %d: %s", res.StatusCode, body)
	}
	if len(adminVocab.Canonical) == 0 || adminVocab.TaxonomyVersion == "" || len(adminVocab.Household) != 2 {
		t.Fatalf("admin vocab = version:%q canonical:%d household:%+v", adminVocab.TaxonomyVersion, len(adminVocab.Canonical), adminVocab.Household)
	}
	res, body = f.restAs(f.memberKey, "GET", "/api/v1/content-warnings", nil)
	if res.StatusCode != http.StatusOK || json.Unmarshal(body, &memberVocab) != nil {
		t.Fatalf("member GET vocab = %d: %s", res.StatusCode, body)
	}
	if len(memberVocab.Canonical) != len(adminVocab.Canonical) || len(memberVocab.Household) != 0 {
		t.Fatalf("member vocab leaked household labels: %+v", memberVocab.Household)
	}

	// Optional ?q= matches canonical aliases and filters household labels to visible works.
	var filteredVocab library.ContentWarningVocabulary
	res, body = f.restAs(f.adminKey, "GET", "/api/v1/content-warnings?q=arson", nil)
	if res.StatusCode != http.StatusOK || json.Unmarshal(body, &filteredVocab) != nil {
		t.Fatalf("GET vocab?q=arson = %d: %s", res.StatusCode, body)
	}
	if len(filteredVocab.Canonical) != 1 || filteredVocab.Canonical[0].ID != "violence.arson-fire" || filteredVocab.Canonical[0].Domain != "Violence & Crime" {
		t.Fatalf("vocab?q=arson canonical = %+v", filteredVocab.Canonical)
	}
	if len(filteredVocab.Household) != 0 {
		t.Fatalf("vocab?q=arson household = %+v, want empty", filteredVocab.Household)
	}
	res, body = f.restAs(f.adminKey, "GET", "/api/v1/content-warnings?q=custom", nil)
	if res.StatusCode != http.StatusOK || json.Unmarshal(body, &filteredVocab) != nil {
		t.Fatalf("GET vocab?q=custom = %d: %s", res.StatusCode, body)
	}
	if !slices.Equal(filteredVocab.Household, []library.LabelCount{{Label: "Admin Only Custom", Count: 1}}) {
		t.Fatalf("vocab?q=custom household = %+v", filteredVocab.Household)
	}
	res, body = f.restAs(f.memberKey, "GET", "/api/v1/content-warnings?q=custom", nil)
	if res.StatusCode != http.StatusOK || json.Unmarshal(body, &filteredVocab) != nil {
		t.Fatalf("member GET vocab?q=custom = %d: %s", res.StatusCode, body)
	}
	if len(filteredVocab.Household) != 0 {
		t.Fatalf("member vocab?q=custom leaked household labels: %+v", filteredVocab.Household)
	}

	// PATCH is a full replace of editable fields (omitted note/source_url/severity clear).
	res, body = f.restAs(f.adminKey, "PATCH", "/api/v1/content-warnings/"+cw1.ID, map[string]any{"label": "Fire"})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("PATCH cw1 = %d: %s", res.StatusCode, body)
	}
	var updated library.ContentWarning
	if err := json.Unmarshal(body, &updated); err != nil {
		t.Fatalf("decode updated cw1: %v", err)
	}
	if updated.Label != "Fire" || updated.Domain != "Violence & Crime" || updated.Severity != "" || updated.Note != "" || updated.SourceURL != "" {
		t.Fatalf("updated cw1 = %+v", updated)
	}

	// PATCH bad URL -> 400.
	res, body = f.restAs(f.adminKey, "PATCH", "/api/v1/content-warnings/"+cw1.ID, map[string]any{"label": "Fire", "source_url": "ftp://example.test/x"})
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("PATCH bad url = %d, want 400: %s", res.StatusCode, body)
	}

	// DELETE removes the warning; repeat delete -> 404.
	res, body = f.restAs(f.adminKey, "DELETE", "/api/v1/content-warnings/"+cw1.ID, nil)
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE cw1 = %d: %s", res.StatusCode, body)
	}
	res, body = f.restAs(f.adminKey, "DELETE", "/api/v1/content-warnings/"+cw1.ID, nil)
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("repeat DELETE cw1 = %d, want 404: %s", res.StatusCode, body)
	}
}

func TestContentWarningsMCPTools(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)

	var cw library.ContentWarning
	f.ok(f.adminKey, "add_content_warning", map[string]any{
		"work_id": f.workA, "label": "Gore", "severity": "graphic", "note": "Chapter 4", "source_url": "https://example.test/gore",
	}, &cw)
	if cw.Domain != "Violence & Crime" || cw.Severity != "graphic" || cw.Source != "manual" {
		t.Fatalf("add_content_warning = %+v", cw)
	}

	// Bad severity/URL and private work errors.
	f.fails(f.adminKey, "add_content_warning", map[string]any{"work_id": f.workA, "label": "Fire", "severity": "extreme"}, "severity")
	f.fails(f.adminKey, "add_content_warning", map[string]any{"work_id": f.workA, "label": "Fire", "source_url": "javascript:alert(1)"}, "source_url")
	f.fails(f.memberKey, "add_content_warning", map[string]any{"work_id": f.workB, "label": "Fire"}, "not found")
	f.fails(f.memberKey, "update_content_warning", map[string]any{"id": cw.ID, "label": "Fire"}, "content warning not found")
	f.fails(f.memberKey, "remove_content_warning", map[string]any{"id": cw.ID}, "content warning not found")

	// get_work and check_book surface content_warnings via WorkDetail.
	var detail library.WorkDetail
	f.ok(f.adminKey, "get_work", map[string]any{"work_id": f.workA}, &detail)
	if got := warningLabels(detail.ContentWarnings); !slices.Equal(got, []string{"Gore"}) {
		t.Fatalf("mcp get_work warnings = %v", got)
	}
	var chk library.CheckResult
	f.ok(f.adminKey, "check_book", map[string]any{"q": "9780441478125"}, &chk)
	if chk.Work == nil || !slices.Equal(warningLabels(chk.Work.ContentWarnings), []string{"Gore"}) {
		t.Fatalf("mcp check_book warnings = %+v", chk.Work)
	}

	// list_content_warnings_vocabulary reflects visibility.
	var vocab library.ContentWarningVocabulary
	f.ok(f.adminKey, "list_content_warnings_vocabulary", map[string]any{}, &vocab)
	if len(vocab.Canonical) == 0 || !slices.Equal(vocab.Household, []library.LabelCount{{Label: "Gore", Count: 1}}) {
		t.Fatalf("admin mcp vocab = %+v", vocab.Household)
	}
	f.ok(f.memberKey, "list_content_warnings_vocabulary", map[string]any{}, &vocab)
	if len(vocab.Household) != 0 {
		t.Fatalf("member mcp vocab leaked: %+v", vocab.Household)
	}

	// Full replace update and delete.
	f.ok(f.adminKey, "update_content_warning", map[string]any{"id": cw.ID, "label": "Blood", "severity": "minor"}, &cw)
	if cw.Label != "Blood" || cw.Severity != "minor" || cw.Note != "" || cw.SourceURL != "" {
		t.Fatalf("update_content_warning = %+v", cw)
	}
	var deleted struct{ Deleted bool }
	f.ok(f.adminKey, "remove_content_warning", map[string]any{"id": cw.ID}, &deleted)
	if !deleted.Deleted {
		t.Fatalf("remove_content_warning = %+v", deleted)
	}
}

func TestContentWarningsOIDCReadOnlyScope(t *testing.T) {
	t.Parallel()
	f := newBearerFixture(t)
	read := f.idp.mint(t, "sam-sub", "openid onshelf:read", nil)

	// Read-only OIDC token can read vocabulary over REST and MCP.
	if res, body := f.bearer("GET", "/api/v1/content-warnings", read, nil); res.StatusCode != http.StatusOK {
		t.Fatalf("GET /content-warnings = %d: %s", res.StatusCode, body)
	}
	if res, body := f.mcpCall(read, "list_content_warnings_vocabulary", map[string]any{}); res.StatusCode != http.StatusOK || strings.Contains(string(body), `"isError":true`) {
		t.Fatalf("list_content_warnings_vocabulary = %d: %s", res.StatusCode, body)
	}

	const needWrite = `error="insufficient_scope", scope="onshelf:write"`
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/api/v1/works/" + f.workA + "/content-warnings", map[string]any{"label": "Fire"}},
		{"PATCH", "/api/v1/content-warnings/missing", map[string]any{"label": "Fire"}},
		{"DELETE", "/api/v1/content-warnings/missing", nil},
	} {
		res, body := f.bearer(tc.method, tc.path, read, tc.body)
		wantChallenge(t, tc.method+" "+tc.path, res, body, http.StatusForbidden, needWrite, read)
	}
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"add_content_warning", map[string]any{"work_id": f.workA, "label": "Fire"}},
		{"update_content_warning", map[string]any{"id": "missing", "label": "Fire"}},
		{"remove_content_warning", map[string]any{"id": "missing"}},
	} {
		res, body := f.mcpCall(read, tc.tool, tc.args)
		wantChallenge(t, tc.tool, res, body, http.StatusForbidden, needWrite, read)
	}
}

func TestContentWarningsOpenAPIDocumented(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatalf("read openapi.yaml: %v", err)
	}
	spec := string(b)
	for _, want := range []string{
		"    ContentWarning:",
		"    ContentWarningInput:",
		"    ContentWarningVocabulary:",
		"  /content-warnings:",
		"      parameters:",
		"        - name: q",
		"  /works/{id}/content-warnings:",
		"  /content-warnings/{id}:",
		"content_warnings:",
	} {
		if !strings.Contains(spec, want) {
			t.Errorf("openapi.yaml missing %q", want)
		}
	}
}

func warningLabels(items []library.ContentWarning) []string {
	out := make([]string, len(items))
	for i, cw := range items {
		out[i] = cw.Label
	}
	return out
}
