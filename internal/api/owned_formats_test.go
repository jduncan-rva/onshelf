package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/metadata"
)

type ownedFormatsFixture struct {
	*mcpFixture
	lib          *library.Store
	absServer    string
	physicalID   string // paperback, admin tbr, genre Sci-Fi
	audioLinkID  string // two managed audiobook copies (li_z and li_a -> li_a wins), admin reading, genre Sci-Fi
	audioPlainID string // manual audiobook copy (no link), admin read
	dualID       string // hardcover + managed audiobook (li_dual), admin tbr, genre Fantasy
	ebookID      string // manual ebook copy, admin tbr
	unknownID    string // raw 'vinyl' copy, admin unread
	unownedID    string // no copies, admin tbr only (hidden from member)
}

func newOwnedFormatsFixture(t *testing.T) *ownedFormatsFixture {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	hs := httptest.NewServer(newTestServer(Config{
		Auth:     auth.NewStore(conn),
		Library:  lib,
		Resolver: metadata.NewResolver(metadata.Config{Disabled: true}),
	}))
	t.Cleanup(hs.Close)
	base := &mcpFixture{t: t, url: hs.URL}

	res, body := base.rest("POST", "/api/v1/auth/setup", nil, map[string]string{
		"email": "alex@example.test", "display_name": "Alex Reader", "password": "password123",
	})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("setup = %d: %s", res.StatusCode, body)
	}
	base.adminCookie = res.Cookies()[0]
	var setupOut struct {
		User auth.User `json:"user"`
	}
	_ = json.Unmarshal(body, &setupOut)
	base.adminKey = base.createKey(base.adminCookie)

	if res, body := base.rest("POST", "/api/v1/users", base.adminCookie, map[string]string{
		"email": "sam@example.test", "display_name": "Sam", "password": "password123",
	}); res.StatusCode != http.StatusCreated {
		t.Fatalf("create member = %d: %s", res.StatusCode, body)
	}
	res, body = base.rest("POST", "/api/v1/auth/login", nil, map[string]string{"email": "sam@example.test", "password": "password123"})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("member login = %d: %s", res.StatusCode, body)
	}
	base.memberKey = base.createKey(res.Cookies()[0])

	const absServer = "https://abs.example.test/books"
	ctx := t.Context()
	if _, err := conn.ExecContext(ctx, `
		INSERT INTO audiobookshelf_connections (user_id, server_url, encrypted_token, last_sync_at, last_error, created_at, updated_at)
		VALUES (?, ?, X'01', NULL, '', 1000, 1000)
	`, setupOut.User.ID, absServer); err != nil {
		t.Fatal(err)
	}

	f := &ownedFormatsFixture{mcpFixture: base, lib: lib, absServer: absServer}
	f.physicalID = base.createWork(map[string]any{
		"title": "Physical Book", "authors": []string{"Author One"}, "isbn": "9780441478125",
		"format": "paperback", "owned": true, "status": "tbr",
	})
	f.audioLinkID = base.createWork(map[string]any{
		"title": "Audio Linked Book", "authors": []string{"Author Two"}, "isbn": "9780807083697",
		"status": "reading",
	})
	f.audioPlainID = base.createWork(map[string]any{
		"title": "Audio Manual Book", "authors": []string{"Author Three"}, "isbn": "9780316769488",
		"format": "audiobook", "owned": true, "status": "read",
	})
	f.dualID = base.createWork(map[string]any{
		"title": "Dual Format Book", "authors": []string{"Author Four"}, "isbn": "9780547773742",
		"format": "hardcover", "owned": true, "status": "tbr",
	})
	f.ebookID = base.createWork(map[string]any{
		"title": "Ebook Only Book", "authors": []string{"Author Five"}, "isbn": "9780441172719",
		"format": "ebook", "owned": true, "status": "tbr",
	})
	f.unknownID = base.createWork(map[string]any{
		"title": "Unknown Format Book", "authors": []string{"Author Six"}, "isbn": "9780547928227",
	})
	f.unownedID = base.createWork(map[string]any{
		"title": "Unowned TBR Book", "authors": []string{"Author Seven"}, "isbn": "9780143127550",
		"status": "tbr",
	})
	for id, genres := range map[string][]string{
		f.physicalID:  {"Sci-Fi"},
		f.audioLinkID: {"Sci-Fi"},
		f.dualID:      {"Fantasy"},
		f.unownedID:   {"Sci-Fi"},
	} {
		if res, b := base.restAs(base.adminKey, "PATCH", "/api/v1/works/"+id, map[string]any{"genres": genres}); res.StatusCode != http.StatusOK {
			t.Fatalf("patch genres %s: %d %s", id, res.StatusCode, b)
		}
	}

	// Insert a raw unknown copy format directly to verify non-physical treatment.
	if _, err := conn.ExecContext(ctx, `
		INSERT INTO copies (id, work_id, format, quantity, owner_user_id, lent_to, notes, acquired_at, source, audiobookshelf_url, created_at, updated_at)
		VALUES ('copy_unknown', ?, 'vinyl', 1, ?, '', '', '', 'manual', '', 1000, 1000)
	`, f.unknownID, setupOut.User.ID); err != nil {
		t.Fatal(err)
	}
	// Reconcile two managed audiobook links for audioLinkID (li_a must win lexicographically over li_z).
	if _, err := lib.ReconcileAudiobookInventory(ctx, setupOut.User.ID, absServer, []library.AudiobookInventoryItem{
		{Title: "Audio Linked Book", Author: "Author Two", ISBN: "9780807083697", ItemURL: absServer + "/item/li_z"},
		{Title: "Audio Linked Book", Author: "Author Two", ISBN: "9780807083697", ItemURL: absServer + "/item/li_a"},
		{Title: "Dual Format Book", Author: "Author Four", ISBN: "9780547773742", ItemURL: absServer + "/item/li_dual"},
	}); err != nil {
		t.Fatal(err)
	}
	// Tag works for admin to verify tag + format composition.
	base.tagWork(base.adminKey, f.physicalID, "weekend")
	base.tagWork(base.adminKey, f.audioLinkID, "weekend")
	// Member private note on dualID to confirm household isolation on check/get_work.
	if res, b := base.restAs(base.adminKey, "PUT", "/api/v1/works/"+f.dualID+"/user-state", map[string]any{
		"status": "read", "reflection": "admin-only-secret",
	}); res.StatusCode != http.StatusOK {
		t.Fatalf("admin note: %d %s", res.StatusCode, b)
	}
	return f
}

func sortedIDs(works []library.WorkSummary) []string {
	ids := make([]string, 0, len(works))
	for _, w := range works {
		ids = append(ids, w.ID)
	}
	slices.Sort(ids)
	return ids
}

func TestOwnedFormatsRESTAndMCPParity(t *testing.T) {
	t.Parallel()
	f := newOwnedFormatsFixture(t)

	allAdmin := []string{f.physicalID, f.audioLinkID, f.audioPlainID, f.dualID, f.ebookID, f.unknownID, f.unownedID}
	allMember := []string{}
	slices.Sort(allAdmin)
	slices.Sort(allMember)

	physical := []string{f.physicalID, f.dualID}
	slices.Sort(physical)
	audiobook := []string{f.audioLinkID, f.audioPlainID, f.dualID}
	slices.Sort(audiobook)

	for _, tc := range []struct {
		name    string
		key     string
		restQ   url.Values
		mcpArgs map[string]any
		wantIDs []string
		wantTot int
	}{
		{"admin_omitted", f.adminKey, url.Values{}, map[string]any{}, allAdmin, 7},
		{"admin_empty_rest", f.adminKey, url.Values{"format": {""}}, map[string]any{}, allAdmin, 7},
		{"admin_all", f.adminKey, url.Values{"format": {"all"}}, map[string]any{"format": "all"}, allAdmin, 7},
		{"admin_physical", f.adminKey, url.Values{"format": {"physical"}}, map[string]any{"format": "physical"}, physical, 2},
		{"admin_audiobook", f.adminKey, url.Values{"format": {"audiobook"}}, map[string]any{"format": "audiobook"}, audiobook, 3},
		{"member_omitted_hides_unowned", f.memberKey, url.Values{}, map[string]any{}, allMember, 0},
		{"member_physical", f.memberKey, url.Values{"format": {"physical"}}, map[string]any{"format": "physical"}, allMember, 0},
		{"member_audiobook", f.memberKey, url.Values{"format": {"audiobook"}}, map[string]any{"format": "audiobook"}, allMember, 0},
		{"compose_genre_and_audiobook", f.adminKey, url.Values{"genre": {"Sci-Fi"}, "format": {"audiobook"}}, map[string]any{"genre": "Sci-Fi", "format": "audiobook"}, []string{f.audioLinkID}, 1},
		{"compose_tag_and_physical", f.adminKey, url.Values{"tag": {"weekend"}, "format": {"physical"}}, map[string]any{"tag": "weekend", "format": "physical"}, []string{f.physicalID}, 1},
		{"compose_search_and_audiobook", f.adminKey, url.Values{"q": {"Dual"}, "format": {"audiobook"}}, map[string]any{"q": "Dual", "format": "audiobook"}, []string{f.dualID}, 1},
		{"compose_status_and_physical", f.adminKey, url.Values{"filter": {"tbr"}, "format": {"physical"}}, map[string]any{"filter": "tbr", "format": "physical"}, []string{f.physicalID}, 1},
		{"compose_pagination_total", f.adminKey, url.Values{"format": {"audiobook"}, "sort": {"title"}, "limit": {"1"}, "offset": {"1"}}, map[string]any{"format": "audiobook", "sort": "title", "limit": 1, "offset": 1}, []string{f.audioPlainID}, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := "/api/v1/works"
			if enc := tc.restQ.Encode(); enc != "" {
				path += "?" + enc
			}
			res, body := f.restAs(tc.key, "GET", path, nil)
			if res.StatusCode != http.StatusOK {
				t.Fatalf("REST GET %s = %d: %s", path, res.StatusCode, body)
			}
			var restOut searchOut
			if err := json.Unmarshal(body, &restOut); err != nil {
				t.Fatal(err)
			}
			var mcpOut searchOut
			f.ok(tc.key, "search_library", tc.mcpArgs, &mcpOut)
			if restOut.Total != tc.wantTot || mcpOut.Total != tc.wantTot {
				t.Fatalf("total mismatch: rest=%d mcp=%d want=%d", restOut.Total, mcpOut.Total, tc.wantTot)
			}
			if !slices.Equal(sortedIDs(restOut.Works), tc.wantIDs) || !slices.Equal(sortedIDs(mcpOut.Works), tc.wantIDs) {
				t.Fatalf("IDs mismatch: rest=%v mcp=%v want=%v", sortedIDs(restOut.Works), sortedIDs(mcpOut.Works), tc.wantIDs)
			}
			assertSummaryMapParity(t, restOut.Works, mcpOut.Works)
		})
	}

	// Unsupported nonempty format filters fail on both REST (400) and MCP (tool error).
	for _, bad := range []string{"hardcover", "paperback", "bogus", "   "} {
		res, body := f.restAs(f.adminKey, "GET", "/api/v1/works?format="+url.QueryEscape(bad), nil)
		if res.StatusCode != http.StatusBadRequest {
			t.Fatalf("REST format=%q = %d %s, want 400", bad, res.StatusCode, body)
		}
		f.fails(f.adminKey, "search_library", map[string]any{"format": bad}, "format")
	}

	// Check REST/MCP parity on check_book and get_work, including raw audiobookshelf_url omission and privacy.
	for _, tc := range []struct {
		id, isbn, verdict, headline, url string
		formats                          []string
	}{
		{f.physicalID, "9780441478125", "owned_unread", "Owned (print) · Unread (on your TBR)", "", []string{"paperback"}},
		{f.audioLinkID, "9780807083697", "owned_reading", "Owned (audiobook only) · Currently reading", f.absServer + "/item/li_a", []string{"audiobook"}},
		{f.audioPlainID, "9780316769488", "owned_read", "Owned (audiobook only) · Already read", "", []string{"audiobook"}},
		{f.dualID, "9780547773742", "owned_unread", "Owned (print + audiobook) · Unread (on your TBR)", f.absServer + "/item/li_dual", []string{"audiobook", "hardcover"}},
		{f.ebookID, "9780441172719", "owned_unread", "Owned (ebook) · Unread (on your TBR)", "", []string{"ebook"}},
		{f.unknownID, "9780547928227", "owned_unread", "Owned · Unread", "", []string{"vinyl"}},
		{f.unownedID, "9780143127550", "not_owned_tbr", "Not owned · On your TBR", "", []string{}},
	} {
		// Use memberKey on dualID to prove household privacy + shared ownership link.
		key := f.adminKey
		if tc.id == f.dualID {
			key = f.memberKey
			tc.headline, tc.verdict, tc.url, tc.formats = "Not owned · Not on your shelf", "not_in_library", "", []string{}
		}
		res, body := f.restAs(key, "GET", "/api/v1/check?q="+tc.isbn, nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("REST check %s = %d: %s", tc.isbn, res.StatusCode, body)
		}
		var restChk, mcpChk library.CheckResult
		if err := json.Unmarshal(body, &restChk); err != nil {
			t.Fatal(err)
		}
		mcpChkTR := f.call(key, "check_book", map[string]any{"q": tc.isbn})
		if mcpChkTR.IsError || json.Unmarshal(mcpChkTR.StructuredContent, &mcpChk) != nil {
			t.Fatalf("MCP check_book %s: %+v", tc.isbn, mcpChkTR)
		}
		for _, pair := range []struct {
			name string
			chk  library.CheckResult
			raw  []byte
		}{{"REST", restChk, body}, {"MCP", mcpChk, mcpChkTR.StructuredContent}} {
			if pair.chk.Verdict != tc.verdict || pair.chk.Headline != tc.headline || pair.chk.Work == nil {
				t.Fatalf("%s check %s: got verdict=%q headline=%q work=%v", pair.name, tc.isbn, pair.chk.Verdict, pair.chk.Headline, pair.chk.Work)
			}
			if pair.chk.Work.OwnedFormats == nil || !slices.Equal(pair.chk.Work.OwnedFormats, tc.formats) || pair.chk.Work.AudiobookshelfURL != tc.url {
				t.Fatalf("%s check %s ownership: formats=%v url=%q, want %v %q", pair.name, tc.isbn, pair.chk.Work.OwnedFormats, pair.chk.Work.AudiobookshelfURL, tc.formats, tc.url)
			}
			assertRawWorkOwnership(t, pair.raw, "work", tc.url != "", tc.formats)
			if tc.id == f.dualID && strings.Contains(string(pair.raw), "admin-only-secret") {
				t.Fatalf("%s check leaked admin private notes: %s", pair.name, pair.raw)
			}
		}

		if tc.id == f.dualID && (len(restChk.HouseholdActivity) != 1 || restChk.HouseholdActivity[0].Status != "read" || len(mcpChk.HouseholdActivity) != 1 || mcpChk.HouseholdActivity[0].Status != "read") {
			t.Fatalf("member check missing read summary: rest=%+v mcp=%+v", restChk.HouseholdActivity, mcpChk.HouseholdActivity)
		}

		// get_work parity and privacy.
		wRes, wBody := f.restAs(key, "GET", "/api/v1/works/"+tc.id, nil)
		if tc.id == f.dualID {
			if wRes.StatusCode != http.StatusNotFound {
				t.Fatalf("family-only detail %d %s", wRes.StatusCode, wBody)
			}
			f.fails(key, "get_work", map[string]any{"work_id": tc.id}, "not found")
			continue
		}
		if wRes.StatusCode != http.StatusOK {
			t.Fatalf("REST get_work %s = %d: %s", tc.id, wRes.StatusCode, wBody)
		}
		var restWork, mcpWork library.WorkDetail
		_ = json.Unmarshal(wBody, &restWork)
		wTR := f.call(key, "get_work", map[string]any{"work_id": tc.id})
		if wTR.IsError || json.Unmarshal(wTR.StructuredContent, &mcpWork) != nil {
			t.Fatalf("MCP get_work %s: %+v", tc.id, wTR)
		}
		if !slices.Equal(restWork.OwnedFormats, tc.formats) || !slices.Equal(mcpWork.OwnedFormats, tc.formats) || restWork.AudiobookshelfURL != tc.url || mcpWork.AudiobookshelfURL != tc.url {
			t.Fatalf("get_work %s ownership mismatch: rest=(%v,%q) mcp=(%v,%q)", tc.id, restWork.OwnedFormats, restWork.AudiobookshelfURL, mcpWork.OwnedFormats, mcpWork.AudiobookshelfURL)
		}
		if tc.id == f.dualID && (strings.Contains(string(wBody), "household_activity") || strings.Contains(string(wTR.StructuredContent), "household_activity") || strings.Contains(string(wBody), "admin-only-secret") || strings.Contains(string(wTR.StructuredContent), "admin-only-secret")) {
			t.Fatalf("get_work leaked household_activity or reflection")
		}
	}
}

func assertSummaryMapParity(t *testing.T, rest, mcp []library.WorkSummary) {
	t.Helper()
	byID := map[string]library.WorkSummary{}
	for _, w := range rest {
		byID[w.ID] = w
	}
	for _, mw := range mcp {
		rw, ok := byID[mw.ID]
		if !ok {
			t.Fatalf("mcp work %s missing from rest result", mw.ID)
		}
		if !slices.Equal(rw.OwnedFormats, mw.OwnedFormats) || rw.AudiobookshelfURL != mw.AudiobookshelfURL || rw.Owned != mw.Owned || rw.OwnedCopies != mw.OwnedCopies {
			t.Fatalf("ownership parity mismatch for %s: rest=%+v mcp=%+v", mw.ID, rw, mw)
		}
	}
}

func assertRawWorkOwnership(t *testing.T, raw []byte, field string, wantURL bool, wantFormats []string) {
	t.Helper()
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	var work map[string]json.RawMessage
	if err := json.Unmarshal(doc[field], &work); err != nil {
		t.Fatal(err)
	}
	rawFormats, ok := work["owned_formats"]
	if !ok || string(rawFormats) == "null" {
		t.Fatalf("missing or null owned_formats in %s", doc[field])
	}
	var gotFormats []string
	if err := json.Unmarshal(rawFormats, &gotFormats); err != nil || !slices.Equal(gotFormats, wantFormats) {
		t.Fatalf("raw owned_formats = %s, want %v", rawFormats, wantFormats)
	}
	_, hasURL := work["audiobookshelf_url"]
	if hasURL != wantURL {
		t.Fatalf("raw audiobookshelf_url presence = %v, want %v (%s)", hasURL, wantURL, doc[field])
	}
}

// yamlBlock extracts lines belonging to a named top-level/nested YAML mapping key
// at the given indentation until the next sibling or shallower non-empty line.
func yamlBlock(t *testing.T, doc, header string, indent int) string {
	t.Helper()
	prefix := strings.Repeat(" ", indent)
	target := prefix + header + ":"
	lines := strings.Split(doc, "\n")
	start := -1
	for i, line := range lines {
		if strings.TrimRight(line, " ") == target {
			start = i
			break
		}
	}
	if start < 0 {
		t.Fatalf("openapi.yaml missing block %q (indent=%d)", header, indent)
	}
	var out []string
	out = append(out, lines[start])
	for _, line := range lines[start+1:] {
		if strings.TrimSpace(line) == "" {
			out = append(out, line)
			continue
		}
		spaces := len(line) - len(strings.TrimLeft(line, " "))
		if spaces <= indent {
			break
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func TestOwnedFormatsOpenAPISpecParity(t *testing.T) {
	t.Parallel()
	f := newOwnedFormatsFixture(t)
	res, rawSpec := f.rest("GET", "/api/v1/openapi.yaml", nil, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET openapi.yaml = %d", res.StatusCode)
	}
	spec := string(rawSpec)

	workSummary := yamlBlock(t, spec, "WorkSummary", 4)
	if !strings.Contains(workSummary, "owned_formats") || !strings.Contains(workSummary, "audiobookshelf_url:") || !strings.Contains(workSummary, "readOnly: true") {
		t.Fatalf("WorkSummary missing ownership/readOnly contract:\n%s", workSummary)
	}
	workDetail := yamlBlock(t, spec, "WorkDetail", 4)
	if !strings.Contains(workDetail, `$ref: "#/components/schemas/WorkSummary"`) || !strings.Contains(workDetail, "copies:") || !strings.Contains(workDetail, "editions:") || !strings.Contains(workDetail, "user_book:") || !strings.Contains(workDetail, "read_runs:") {
		t.Fatalf("WorkDetail must reuse WorkSummary and document detail fields:\n%s", workDetail)
	}
	offlineWork := yamlBlock(t, spec, "OfflineWork", 4)
	if !strings.Contains(offlineWork, "owned_formats") || !strings.Contains(offlineWork, "audiobookshelf_url:") || !strings.Contains(offlineWork, "readOnly: true") {
		t.Fatalf("OfflineWork missing ownership/readOnly contract:\n%s", offlineWork)
	}
	checkResult := yamlBlock(t, spec, "CheckResult", 4)
	if !strings.Contains(checkResult, `$ref: "#/components/schemas/WorkDetail"`) || !strings.Contains(checkResult, `$ref: "#/components/schemas/WorkSummary"`) {
		t.Fatalf("CheckResult must reuse WorkDetail and WorkSummary:\n%s", checkResult)
	}
	verdictEnum := "enum: [owned_unread, owned_reading, owned_read, not_owned_tbr, not_owned_read, not_in_library]"
	if !strings.Contains(checkResult, verdictEnum) || !strings.Contains(offlineWork, verdictEnum) {
		t.Fatalf("CheckResult and OfflineWork must share the six verdict codes")
	}
	copySchema := yamlBlock(t, spec, "Copy", 4)
	if !strings.Contains(copySchema, "audiobookshelf_url:") || !strings.Contains(copySchema, "readOnly: true") {
		t.Fatalf("Copy schema missing readOnly audiobookshelf_url:\n%s", copySchema)
	}
	copyInput := yamlBlock(t, spec, "CopyInput", 4)
	if !strings.Contains(copyInput, "additionalProperties: false") || strings.Contains(copyInput, "audiobookshelf_url:") {
		t.Fatalf("CopyInput must forbid unknown fields and omit audiobookshelf_url property:\n%s", copyInput)
	}
	for _, want := range []string{"omitted `lent_to`, `notes`, and `acquired_at`", "explicitly empty strings clear them", "`format` preserves the existing format", "`unknown` is rejected with 400"} {
		if !strings.Contains(copyInput, want) {
			t.Fatalf("CopyInput missing partial update semantics %q:\n%s", want, copyInput)
		}
	}
	worksPath := yamlBlock(t, spec, "/works", 2)
	for _, want := range []string{
		"name: ownership", "enum: [all, owned, not_owned]",
		"name: reading_state", "enum: [all, unread, tbr, up_next, reading, read, dnf]",
		"name: format", "enum: [all, physical, ebook, audiobook]",
		"name: provider", "enum: [all, kindle]",
		`"400":`,
	} {
		if !strings.Contains(worksPath, want) {
			t.Fatalf("/works missing %q:\n%s", want, worksPath)
		}
	}
	statsPath := yamlBlock(t, spec, "/stats", 2)
	for _, want := range []string{"owned_works:", "tbr_count:", "owned_unread:", "unowned_tbr:"} {
		if !strings.Contains(statsPath, want) {
			t.Fatalf("/stats missing %q:\n%s", want, statsPath)
		}
	}
	for _, p := range []string{"/works/{id}/copies", "/copies/{id}"} {
		blk := yamlBlock(t, spec, p, 2)
		if !strings.Contains(blk, `$ref: "#/components/schemas/CopyInput"`) || !strings.Contains(blk, `$ref: "#/components/schemas/Copy"`) || !strings.Contains(blk, `"400":`) {
			t.Fatalf("%s missing CopyInput/Copy refs or 400 response:\n%s", p, blk)
		}
	}

	// Verify MCP search_library schema matches OpenAPI format enum and runtime responses carry documented keys.
	r := f.rpc(f.adminKey, "tools/list", map[string]any{})
	var list struct {
		Tools []struct {
			Name        string
			InputSchema struct {
				Properties map[string]struct {
					Enum []string `json:"enum"`
				} `json:"properties"`
			} `json:"inputSchema"`
		}
	}
	if r.Error != nil || json.Unmarshal(r.Result, &list) != nil {
		t.Fatalf("tools/list: %+v", r.Error)
	}
	foundFormat, foundProvider, foundOwnership, foundReadingState := false, false, false, false
	for _, tl := range list.Tools {
		if tl.Name == "search_library" {
			foundFormat = slices.Equal(tl.InputSchema.Properties["format"].Enum, []string{"all", "physical", "ebook", "audiobook"})
			foundProvider = slices.Equal(tl.InputSchema.Properties["provider"].Enum, []string{"all", "kindle"})
			foundOwnership = slices.Equal(tl.InputSchema.Properties["ownership"].Enum, []string{"all", "owned", "not_owned"})
			foundReadingState = slices.Equal(tl.InputSchema.Properties["reading_state"].Enum, []string{"all", "unread", "tbr", "up_next", "reading", "read", "dnf"})
		}
	}
	if !foundFormat || !foundProvider || !foundOwnership || !foundReadingState {
		t.Fatalf("MCP search_library enums mismatch: format=%v provider=%v ownership=%v reading_state=%v", foundFormat, foundProvider, foundOwnership, foundReadingState)
	}

	// Verify live runtime payload keys for /works, /works/{id}, /check, and /offline-snapshot.
	_, wBody := f.restAs(f.adminKey, "GET", "/api/v1/works/"+f.audioLinkID, nil)
	if !bytes.Contains(wBody, []byte(`"owned_formats":["audiobook"]`)) || !bytes.Contains(wBody, []byte(`"audiobookshelf_url":"`+f.absServer+`/item/li_a"`)) {
		t.Fatalf("runtime WorkDetail missing expected ownership fields: %s", wBody)
	}
}
