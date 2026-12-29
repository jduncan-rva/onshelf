package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/metadata"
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
		{"POST", "/api/v1/works/" + f.workA + "/content-warnings/dismissals", map[string]any{"warning_id": "violence.gore", "label": "Gore"}},
		{"DELETE", "/api/v1/works/" + f.workA + "/content-warnings/dismissals/violence.gore", nil},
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
		{"dismiss_content_warning", map[string]any{"work_id": f.workA, "warning_id": "violence.gore", "label": "Gore"}},
		{"restore_content_warning", map[string]any{"work_id": f.workA, "warning_id": "violence.gore"}},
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
		"    ContentWarningAssertion:",
		"    DismissedContentWarning:",
		"    DismissContentWarningInput:",
		"    OfflineContentWarning:",
		"    ContentWarningInput:",
		"    ContentWarningVocabulary:",
		"  /content-warnings:",
		"      parameters:",
		"        - name: q",
		"  /works/{id}/content-warnings:",
		"  /works/{id}/content-warnings/dismissals:",
		"  /works/{id}/content-warnings/dismissals/{warning_id}:",
		"  /content-warnings/{id}:",
		"content_warnings:",
		"content_warning_status:",
		"dismissed_content_warnings:",
		"openwarnings_id:",
		"verified_none",
		"unreviewed",
	} {
		if !strings.Contains(spec, want) {
			t.Errorf("openapi.yaml missing %q", want)
		}
	}
}

type stubOWLookup struct {
	mu    sync.RWMutex
	byKey map[string]*library.OpenWarningsResult
}

func newStubOWLookup(entries map[string]*library.OpenWarningsResult) *stubOWLookup {
	cp := make(map[string]*library.OpenWarningsResult, len(entries))
	for k, v := range entries {
		cp[k] = v
	}
	return &stubOWLookup{byKey: cp}
}

func (s *stubOWLookup) set(entries map[string]*library.OpenWarningsResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := make(map[string]*library.OpenWarningsResult, len(entries))
	for k, v := range entries {
		cp[k] = v
	}
	s.byKey = cp
}

func (s *stubOWLookup) lookup(q library.OpenWarningsQuery) *library.OpenWarningsResult {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, k := range []string{q.ISBN13, q.ISBN10, q.OpenLibraryWorkID, q.Title} {
		if k != "" {
			if r, ok := s.byKey[k]; ok {
				return r
			}
		}
	}
	return nil
}

func (s *stubOWLookup) LookupBook(_ context.Context, q library.OpenWarningsQuery) (*library.OpenWarningsResult, error) {
	return s.lookup(q), nil
}

func (s *stubOWLookup) LookupBooksBatch(_ context.Context, qs []library.OpenWarningsQuery) ([]*library.OpenWarningsResult, error) {
	out := make([]*library.OpenWarningsResult, len(qs))
	for i, q := range qs {
		out[i] = s.lookup(q)
	}
	return out, nil
}

func TestOpenWarningsOverlayParityDismissalsAndRefresh(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search.json" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"docs":[
			{"key":"/works/cand-warn","title":"Warned Candidate","author_name":["Cand Author"],"isbn":["9780441013593"]},
			{"key":"/works/cand-clean","title":"Clean Candidate","author_name":["Cand Author"],"isbn":["9780143127741"]}
		]}`))
	}))
	t.Cleanup(upstream.Close)

	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	owStub := newStubOWLookup(map[string]*library.OpenWarningsResult{
		"9780441478125": {
			WorkID:        "ow-work-a",
			MatchedBy:     "isbn13",
			WarningStatus: library.ContentWarningStatusHasWarnings,
			Warnings: []library.OpenWarningsRolledUpWarning{
				{
					WarningID:     "violence.gore",
					Label:         "Gore",
					Domain:        "Violence & Crime",
					Severity:      "graphic",
					Sources:       []string{"btw"},
					SourceLabel:   "BookTriggerWarnings",
					SourceURL:     "https://btw.example.test/lhod",
					Note:          "Dataset note v1",
					LastUpdatedAt: "2026-12-20T00:00:00Z",
					Assertions: []library.ContentWarningAssertion{
						{SourceID: "btw", SourceLabel: "BookTriggerWarnings", Severity: "graphic", SourceURL: "https://btw.example.test/lhod"},
					},
				},
				{
					WarningID:     "violence.arson-fire",
					Label:         "Arson / fire",
					Domain:        "Violence & Crime",
					Severity:      "minor",
					Sources:       []string{"community"},
					SourceLabel:   "OpenWarnings Community",
					LastUpdatedAt: "2026-12-20T00:00:00Z",
				},
			},
		},
		"9780441013593": {
			WorkID:        "ow-cand-warn",
			MatchedBy:     "isbn13",
			WarningStatus: library.ContentWarningStatusHasWarnings,
			Warnings: []library.OpenWarningsRolledUpWarning{
				{WarningID: "grief.death", Label: "Death", Domain: "Death & Grief", Severity: "moderate", Sources: []string{"btw"}, SourceLabel: "BookTriggerWarnings"},
			},
		},
		"9780143127741": {
			WorkID:        "ow-cand-clean",
			MatchedBy:     "isbn13",
			WarningStatus: library.ContentWarningStatusVerifiedNone,
			Warnings:      []library.OpenWarningsRolledUpWarning{},
		},
		"9780547773742": {
			WorkID:        "ow-verified-none",
			MatchedBy:     "isbn13",
			WarningStatus: library.ContentWarningStatusVerifiedNone,
			Warnings:      []library.OpenWarningsRolledUpWarning{},
		},
	})
	lib.SetOpenWarningsLookup(owStub)

	hs := httptest.NewServer(newTestServer(Config{
		Auth:     auth.NewStore(conn),
		Library:  lib,
		Resolver: metadata.NewResolver(metadata.Config{OpenLibraryBase: upstream.URL, GoogleBooksBase: upstream.URL, HTTPClient: upstream.Client()}),
	}))
	t.Cleanup(hs.Close)
	f := &mcpFixture{t: t, url: hs.URL, conn: conn}

	res, body := f.rest("POST", "/api/v1/auth/setup", nil, map[string]string{
		"email": "alex@example.test", "display_name": "Alex", "password": "password123",
	})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("setup = %d: %s", res.StatusCode, body)
	}
	f.adminCookie = res.Cookies()[0]
	f.adminKey = f.createKey(f.adminCookie)
	if res, body := f.rest("POST", "/api/v1/users", f.adminCookie, map[string]string{
		"email": "sam@example.test", "display_name": "Sam", "password": "password123",
	}); res.StatusCode != http.StatusCreated {
		t.Fatalf("create member = %d: %s", res.StatusCode, body)
	}
	res, body = f.rest("POST", "/api/v1/auth/login", nil, map[string]string{"email": "sam@example.test", "password": "password123"})
	f.memberKey = f.createKey(res.Cookies()[0])

	f.workA = f.createWork(map[string]any{
		"title": "Left Hand", "authors": []string{"Ursula K. Le Guin"},
		"isbn": "9780441478125", "format": "paperback", "owned": true, "status": "tbr",
	})
	workClean := f.createWork(map[string]any{
		"title": "Clean Book", "authors": []string{"Clean Author"},
		"isbn": "9780547773742", "format": "paperback", "owned": true, "status": "tbr",
	})
	workUnmatched := f.createWork(map[string]any{
		"title": "Unmatched Book", "authors": []string{"Unknown Author"},
		"isbn": "9780316769488", "format": "paperback", "owned": true, "status": "tbr",
	})

	// REST & MCP parity on owned work with overlay.
	restDetail := f.restWork(f.adminKey, f.workA)
	var mcpDetail library.WorkDetail
	f.ok(f.adminKey, "get_work", map[string]any{"work_id": f.workA}, &mcpDetail)
	if !reflect.DeepEqual(restDetail, mcpDetail) {
		t.Fatalf("get_work REST/MCP drift:\n%+v\n%+v", restDetail, mcpDetail)
	}
	if restDetail.ContentWarningStatus != library.ContentWarningStatusHasWarnings || len(restDetail.ContentWarnings) != 2 {
		t.Fatalf("workA initial overlay = status:%q warnings:%+v", restDetail.ContentWarningStatus, restDetail.ContentWarnings)
	}
	if restDetail.ContentWarnings[0].Origin != library.ContentWarningOriginOpenWarnings || restDetail.ContentWarnings[0].WarningID != "violence.gore" {
		t.Fatalf("workA[0] = %+v", restDetail.ContentWarnings[0])
	}

	// Verified none vs unreviewed on owned works.
	if d := f.restWork(f.adminKey, workClean); d.ContentWarningStatus != library.ContentWarningStatusVerifiedNone || len(d.ContentWarnings) != 0 {
		t.Fatalf("verified_none work = status:%q warnings:%+v", d.ContentWarningStatus, d.ContentWarnings)
	}
	if d := f.restWork(f.adminKey, workUnmatched); d.ContentWarningStatus != library.ContentWarningStatusUnreviewed || len(d.ContentWarnings) != 0 {
		t.Fatalf("unmatched work = status:%q warnings:%+v", d.ContentWarningStatus, d.ContentWarnings)
	}

	// REST & MCP parity on unowned upstream candidates.
	restCheck := func(q string) library.CheckResult {
		t.Helper()
		res, body := f.restAs(f.adminKey, "GET", "/api/v1/check?q="+url.QueryEscape(q), nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET check %q = %d: %s", q, res.StatusCode, body)
		}
		var out library.CheckResult
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	const candQ = "cand author novel"
	rc := restCheck(candQ)
	var mc library.CheckResult
	f.ok(f.adminKey, "check_book", map[string]any{"q": candQ}, &mc)
	if !reflect.DeepEqual(rc, mc) {
		t.Fatalf("check_book candidate REST/MCP drift:\n%+v\n%+v", rc, mc)
	}
	if len(rc.Candidates) != 2 || rc.ContentWarningStatus != library.ContentWarningStatusHasWarnings || len(rc.ContentWarnings) != 1 {
		t.Fatalf("top-level candidate overlay = %+v", rc)
	}
	if rc.Candidates[0].ContentWarningStatus != library.ContentWarningStatusHasWarnings || rc.Candidates[0].ContentWarnings[0].WarningID != "grief.death" {
		t.Fatalf("cand[0] = %+v", rc.Candidates[0])
	}
	if rc.Candidates[1].ContentWarningStatus != library.ContentWarningStatusVerifiedNone || len(rc.Candidates[1].ContentWarnings) != 0 {
		t.Fatalf("cand[1] = %+v", rc.Candidates[1])
	}

	// Dismissal REST validation & privacy.
	req, _ := http.NewRequest("POST", f.url+"/api/v1/works/"+f.workA+"/content-warnings/dismissals", strings.NewReader(`{"warning_id":"violence.gore"}`))
	req.Header.Set("Authorization", "Bearer "+f.adminKey)
	req.Header.Set("Content-Type", "text/plain")
	if res, body := f.do(req); res.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("dismiss text/plain = %d, want 415: %s", res.StatusCode, body)
	}
	for name, payload := range map[string]any{
		"empty id": map[string]any{"warning_id": ""},
		"unknown":  map[string]any{"warning_id": "violence.gore", "extra": 1},
	} {
		if res, body := f.restAs(f.adminKey, "POST", "/api/v1/works/"+f.workA+"/content-warnings/dismissals", payload); res.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s dismiss = %d, want 400: %s", name, res.StatusCode, body)
		}
	}
	if res, body := f.restAs(f.memberKey, "POST", "/api/v1/works/"+workUnmatched+"/content-warnings/dismissals", map[string]any{"warning_id": "violence.gore"}); res.StatusCode != http.StatusNotFound {
		t.Fatalf("member dismiss private work = %d, want 404: %s", res.StatusCode, body)
	}

	// Dismiss violence.gore (idempotent 201).
	res, body = f.restAs(f.adminKey, "POST", "/api/v1/works/"+f.workA+"/content-warnings/dismissals", map[string]any{"warning_id": "violence.gore", "label": "Gore"})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("POST dismiss = %d: %s", res.StatusCode, body)
	}
	var d1, d2 library.DismissedContentWarning
	if err := json.Unmarshal(body, &d1); err != nil || d1.WarningID != "violence.gore" {
		t.Fatalf("d1 = %+v (%v)", d1, err)
	}
	res, body = f.restAs(f.adminKey, "POST", "/api/v1/works/"+f.workA+"/content-warnings/dismissals", map[string]any{"warning_id": "violence.gore", "label": "Gore"})
	if res.StatusCode != http.StatusCreated || json.Unmarshal(body, &d2) != nil || d2.CreatedAt != d1.CreatedAt {
		t.Fatalf("idempotent POST dismiss = %d %+v (want created_at %d)", res.StatusCode, d2, d1.CreatedAt)
	}

	// Override violence.arson-fire via MCP add_content_warning with openwarnings_id, then edit twice via REST PATCH.
	var ov library.ContentWarning
	f.ok(f.adminKey, "add_content_warning", map[string]any{
		"work_id": f.workA, "openwarnings_id": "violence.arson-fire", "label": "Arson / fire", "severity": "moderate", "note": "Local override",
	}, &ov)
	if ov.Origin != library.ContentWarningOriginLocal || ov.WarningID != "violence.arson-fire" {
		t.Fatalf("override = %+v", ov)
	}
	for _, note := range []string{"Edit 1", "Edit 2"} {
		res, body = f.restAs(f.adminKey, "PATCH", "/api/v1/content-warnings/"+ov.ID, map[string]any{"label": "Arson / fire", "severity": "minor", "note": note})
		if res.StatusCode != http.StatusOK || json.Unmarshal(body, &ov) != nil || ov.WarningID != "violence.arson-fire" {
			t.Fatalf("PATCH %s lost openwarnings_id: %d %+v", note, res.StatusCode, ov)
		}
	}

	// Simulate dataset refresh: both gore (dismissed) and arson-fire (overridden) keep local decisions.
	owStub.set(map[string]*library.OpenWarningsResult{
		"9780441478125": {
			WorkID:        "ow-work-a",
			MatchedBy:     "isbn13",
			WarningStatus: library.ContentWarningStatusHasWarnings,
			Warnings: []library.OpenWarningsRolledUpWarning{
				{WarningID: "violence.gore", Label: "Gore", Domain: "Violence & Crime", Severity: "graphic", Note: "v2"},
				{WarningID: "violence.arson-fire", Label: "Arson / fire", Domain: "Violence & Crime", Severity: "graphic", Note: "v2"},
			},
		},
	})
	afterRefresh := f.restWork(f.adminKey, f.workA)
	if len(afterRefresh.ContentWarnings) != 1 || afterRefresh.ContentWarnings[0].Origin != library.ContentWarningOriginLocal || afterRefresh.ContentWarnings[0].Note != "Edit 2" {
		t.Fatalf("after refresh warnings = %+v", afterRefresh.ContentWarnings)
	}
	if len(afterRefresh.DismissedContentWarnings) != 1 || afterRefresh.DismissedContentWarnings[0].WarningID != "violence.gore" {
		t.Fatalf("after refresh dismissed = %+v", afterRefresh.DismissedContentWarnings)
	}

	// Deleting the local override records a dismissal atomically; status becomes unreviewed (not verified_none).
	if res, body := f.restAs(f.adminKey, "DELETE", "/api/v1/content-warnings/"+ov.ID, nil); res.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE override = %d: %s", res.StatusCode, body)
	}
	afterDelete := f.restWork(f.adminKey, f.workA)
	if len(afterDelete.ContentWarnings) != 0 || afterDelete.ContentWarningStatus != library.ContentWarningStatusUnreviewed || len(afterDelete.DismissedContentWarnings) != 2 {
		t.Fatalf("after deleting override = status:%q warnings:%+v dismissed:%+v", afterDelete.ContentWarningStatus, afterDelete.ContentWarnings, afterDelete.DismissedContentWarnings)
	}

	// Restore via REST and MCP.
	if res, body := f.restAs(f.memberKey, "DELETE", "/api/v1/works/"+workUnmatched+"/content-warnings/dismissals/violence.gore", nil); res.StatusCode != http.StatusNotFound {
		t.Fatalf("member restore private work = %d, want 404: %s", res.StatusCode, body)
	}
	if res, body := f.restAs(f.adminKey, "DELETE", "/api/v1/works/"+f.workA+"/content-warnings/dismissals/violence.gore", nil); res.StatusCode != http.StatusNoContent {
		t.Fatalf("REST restore = %d: %s", res.StatusCode, body)
	}
	if res, body := f.restAs(f.adminKey, "DELETE", "/api/v1/works/"+f.workA+"/content-warnings/dismissals/violence.gore", nil); res.StatusCode != http.StatusNotFound {
		t.Fatalf("repeat REST restore = %d, want 404: %s", res.StatusCode, body)
	}
	var restored struct{ Restored bool }
	f.ok(f.adminKey, "restore_content_warning", map[string]any{"work_id": f.workA, "warning_id": "violence.arson-fire"}, &restored)
	if !restored.Restored {
		t.Fatalf("MCP restore = %+v", restored)
	}
	f.fails(f.adminKey, "restore_content_warning", map[string]any{"work_id": f.workA, "warning_id": "violence.arson-fire"}, "not found")
	finalDetail := f.restWork(f.adminKey, f.workA)
	if len(finalDetail.ContentWarnings) != 2 || len(finalDetail.DismissedContentWarnings) != 0 {
		t.Fatalf("after restore = warnings:%+v dismissed:%+v", finalDetail.ContentWarnings, finalDetail.DismissedContentWarnings)
	}

	// MCP dismiss and clearing via add_content_warning with openwarnings_id.
	var mcpDismissed library.DismissedContentWarning
	f.ok(f.adminKey, "dismiss_content_warning", map[string]any{"work_id": f.workA, "warning_id": "violence.gore", "label": "Gore"}, &mcpDismissed)
	if mcpDismissed.WarningID != "violence.gore" {
		t.Fatalf("MCP dismiss = %+v", mcpDismissed)
	}
	f.ok(f.adminKey, "add_content_warning", map[string]any{"work_id": f.workA, "openwarnings_id": "violence.gore", "label": "Gore", "severity": "minor"}, &ov)
	afterReAdd := f.restWork(f.adminKey, f.workA)
	if len(afterReAdd.DismissedContentWarnings) != 0 {
		t.Fatalf("add_content_warning with openwarnings_id did not clear dismissal: %+v", afterReAdd.DismissedContentWarnings)
	}
}

func warningLabels(items []library.ContentWarning) []string {
	out := make([]string, len(items))
	for i, cw := range items {
		out[i] = cw.Label
	}
	return out
}
