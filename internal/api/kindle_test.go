package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/library"
)

func listWorkTitles(t *testing.T, f *mcpFixture, key, path string) []string {
	t.Helper()
	res, body := f.restAs(key, "GET", path, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d: %s", path, res.StatusCode, body)
	}
	var out library.SearchResult
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	titles := make([]string, len(out.Works))
	for i, w := range out.Works {
		titles[i] = w.Title
	}
	slices.Sort(titles)
	return titles
}

func mcpWorkTitles(t *testing.T, f *mcpFixture, key string, args map[string]any) []string {
	t.Helper()
	var out library.SearchResult
	f.ok(key, "search_library", args, &out)
	titles := make([]string, len(out.Works))
	for i, w := range out.Works {
		titles[i] = w.Title
	}
	slices.Sort(titles)
	return titles
}

func TestKindleRESTAndMCPCopyLifecycle(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)

	// REST create with Kindle provider defaults unset status to TBR and sets kindle_url.
	res, body := f.restAs(f.adminKey, "POST", "/api/v1/works", map[string]any{
		"title": "Kindle REST Book", "owned": true, "provider": " kindle ", "asin": " b00kndl001 ",
	})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("POST /works kindle = %d: %s", res.StatusCode, body)
	}
	var created library.WorkDetail
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatalf("decode created work: %v", err)
	}
	wantURL := library.KindleURL("B00KNDL001")
	if created.UserStatus != "tbr" || created.KindleURL != wantURL || len(created.Copies) != 1 ||
		created.Copies[0].Provider != library.ProviderKindle || created.Copies[0].KindleASIN != "B00KNDL001" || created.Copies[0].Format != "ebook" {
		t.Fatalf("created kindle work = status=%q url=%q copies=%+v", created.UserStatus, created.KindleURL, created.Copies)
	}

	// CheckBook exposes kindle_url on work; plain Audible ASIN never produces kindle_url.
	res, body = f.restAs(f.adminKey, "GET", "/api/v1/check?q=B00KNDL001", nil)
	var chk library.CheckResult
	if res.StatusCode != http.StatusOK || json.Unmarshal(body, &chk) != nil || chk.Work == nil || chk.Work.KindleURL != wantURL {
		t.Fatalf("GET /check kindle = %d %s", res.StatusCode, body)
	}
	res, body = f.restAs(f.adminKey, "POST", "/api/v1/works", map[string]any{
		"title": "Audible Only", "owned": true, "format": "audiobook", "asin": "B00AAAA001",
	})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("POST /works audible = %d: %s", res.StatusCode, body)
	}
	var audible library.WorkDetail
	if err := json.Unmarshal(body, &audible); err != nil {
		t.Fatalf("decode audible work: %v", err)
	}
	if audible.KindleURL != "" {
		t.Fatalf("audible-only kindle_url = %q, want empty", audible.KindleURL)
	}

	// Lower-sorting Audible ASIN on the same work never wins over a Kindle ebook ASIN.
	res, body = f.restAs(f.adminKey, "POST", "/api/v1/works/"+audible.ID+"/copies", map[string]any{
		"provider": "kindle", "kindle_asin": "B00ZZZZ001",
	})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("POST kindle copy on audible work = %d: %s", res.StatusCode, body)
	}
	var kc library.Copy
	if err := json.Unmarshal(body, &kc); err != nil {
		t.Fatalf("decode kindle copy: %v", err)
	}
	res, body = f.restAs(f.adminKey, "GET", "/api/v1/works/"+audible.ID, nil)
	var both library.WorkDetail
	if res.StatusCode != http.StatusOK || json.Unmarshal(body, &both) != nil || both.KindleURL != library.KindleURL("B00ZZZZ001") {
		t.Fatalf("GET both work = %d %s; want kindle ASIN URL", res.StatusCode, body)
	}

	// PATCH rebind, unbind, and clear provider off ebook.
	var rebound, unbound, cleared library.Copy
	res, body = f.restAs(f.adminKey, "PATCH", "/api/v1/copies/"+kc.ID, map[string]any{"kindle_asin": "B00ZZZZ002"})
	if res.StatusCode != http.StatusOK || json.Unmarshal(body, &rebound) != nil || rebound.KindleASIN != "B00ZZZZ002" {
		t.Fatalf("PATCH rebind = %d %s", res.StatusCode, body)
	}
	res, body = f.restAs(f.adminKey, "PATCH", "/api/v1/copies/"+kc.ID, map[string]any{"format": "paperback"})
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("PATCH format off ebook on kindle copy = %d %s, want 400", res.StatusCode, body)
	}
	res, body = f.restAs(f.adminKey, "PATCH", "/api/v1/copies/"+kc.ID, map[string]any{"kindle_asin": ""})
	if res.StatusCode != http.StatusOK || json.Unmarshal(body, &unbound) != nil || unbound.KindleASIN != "" || unbound.Provider != library.ProviderKindle {
		t.Fatalf("PATCH unbind = %d %s", res.StatusCode, body)
	}
	res, body = f.restAs(f.adminKey, "PATCH", "/api/v1/copies/"+kc.ID, map[string]any{"provider": "", "format": "paperback"})
	if res.StatusCode != http.StatusOK || json.Unmarshal(body, &cleared) != nil || cleared.Provider != "" || cleared.Format != "paperback" {
		t.Fatalf("PATCH clear provider = %d %s", res.StatusCode, body)
	}

	// Invalid REST copy payloads return 400.
	for name, payload := range map[string]map[string]any{
		"unknown provider":    {"format": "ebook", "provider": "kobo"},
		"kindle on audiobook": {"format": "audiobook", "provider": "kindle"},
		"asin without kindle": {"format": "ebook", "kindle_asin": "B00NEWASN1"},
		"invalid asin":        {"provider": "kindle", "kindle_asin": "0441172717"},
		"audible asin":        {"provider": "kindle", "kindle_asin": "B00AAAA001"},
	} {
		res, body = f.restAs(f.adminKey, "POST", "/api/v1/works/"+audible.ID+"/copies", payload)
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status = %d %s, want 400", name, res.StatusCode, body)
		}
	}

	// MCP mark_copy_owned creates a Kindle copy, defaults unset status to TBR, and rejects invalid input.
	var mcpCopy library.Copy
	f.ok(f.adminKey, "mark_copy_owned", map[string]any{
		"work_id": f.workB, "provider": "kindle", "kindle_asin": "b00mcpk001",
	}, &mcpCopy)
	if mcpCopy.Provider != library.ProviderKindle || mcpCopy.Format != "ebook" || mcpCopy.KindleASIN != "B00MCPK001" {
		t.Fatalf("mcp kindle copy = %+v", mcpCopy)
	}
	var gotWork library.WorkDetail
	f.ok(f.adminKey, "get_work", map[string]any{"work_id": f.workB}, &gotWork)
	if gotWork.UserStatus != "tbr" || gotWork.KindleURL != library.KindleURL("B00MCPK001") {
		t.Fatalf("mcp get_work = status=%q url=%q", gotWork.UserStatus, gotWork.KindleURL)
	}
	f.fails(f.adminKey, "mark_copy_owned", map[string]any{"work_id": f.workB, "provider": "kobo"}, "provider")
	f.fails(f.adminKey, "mark_copy_owned", map[string]any{"work_id": f.workB, "provider": "kindle", "format": "paperback"}, "ebook")
	f.fails(f.adminKey, "mark_copy_owned", map[string]any{"work_id": f.workB, "provider": "kindle", "kindle_asin": "bad"}, "ASIN")
	f.fails(f.adminKey, "mark_copy_owned", map[string]any{"work_id": f.workB, "provider": "kindle", "kindle_asin": "B00KNDL001"}, "another work")
}

func TestKindleFiltersASINSearchAndLeaveTBR(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)

	res, body := f.restAs(f.adminKey, "POST", "/api/v1/works", map[string]any{
		"title": "Admin Kindle", "owned": true, "provider": "kindle", "asin": "B00ADM0001",
	})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create admin kindle = %d: %s", res.StatusCode, body)
	}
	var adminKindle library.WorkDetail
	_ = json.Unmarshal(body, &adminKindle)

	res, body = f.restAs(f.adminKey, "POST", "/api/v1/works", map[string]any{
		"title": "Plain Ebook", "owned": true, "format": "ebook",
	})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create plain ebook = %d: %s", res.StatusCode, body)
	}
	res, body = f.restAs(f.adminKey, "POST", "/api/v1/works", map[string]any{
		"title": "Admin Audio", "owned": true, "format": "audiobook", "asin": "B00AUD0001",
	})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create admin audio = %d: %s", res.StatusCode, body)
	}

	// Member owns a Kindle copy on workA (shared) and a private Kindle work.
	f.ok(f.memberKey, "mark_copy_owned", map[string]any{"work_id": f.workA, "provider": "kindle", "kindle_asin": "B00MEM0001"}, &library.Copy{})
	res, body = f.restAs(f.memberKey, "POST", "/api/v1/works", map[string]any{
		"title": "Member Kindle", "owned": true, "provider": "kindle", "asin": "B00MEM0002",
	})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create member kindle = %d: %s", res.StatusCode, body)
	}

	// REST format=ebook and provider=kindle with cross-user isolation.
	if got := listWorkTitles(t, f, f.adminKey, "/api/v1/works?format=ebook"); !slices.Equal(got, []string{"Admin Kindle", "Plain Ebook"}) {
		t.Fatalf("REST format=ebook = %v", got)
	}
	if got := listWorkTitles(t, f, f.adminKey, "/api/v1/works?provider=kindle"); !slices.Equal(got, []string{"Admin Kindle"}) {
		t.Fatalf("REST provider=kindle = %v", got)
	}
	if got := listWorkTitles(t, f, f.memberKey, "/api/v1/works?provider=kindle"); !slices.Equal(got, []string{"Member Kindle", "The Left Hand of Darkness"}) {
		t.Fatalf("member REST provider=kindle = %v", got)
	}
	// Exact ASIN q via REST; member's ASIN stays invisible to admin.
	if got := listWorkTitles(t, f, f.adminKey, "/api/v1/works?q=+b00adm0001+"); !slices.Equal(got, []string{"Admin Kindle"}) {
		t.Fatalf("REST exact ASIN = %v", got)
	}
	if got := listWorkTitles(t, f, f.adminKey, "/api/v1/works?q=B00AUD0001"); !slices.Equal(got, []string{"Admin Audio"}) {
		t.Fatalf("REST exact audio ASIN = %v", got)
	}
	if got := listWorkTitles(t, f, f.adminKey, "/api/v1/works?q=B00MEM0002"); len(got) != 0 {
		t.Fatalf("admin saw member ASIN: %v", got)
	}
	for _, path := range []string{"/api/v1/works?format=kobo", "/api/v1/works?provider=kobo"} {
		if res, _ := f.restAs(f.adminKey, "GET", path, nil); res.StatusCode != http.StatusBadRequest {
			t.Errorf("%s status = %d, want 400", path, res.StatusCode)
		}
	}

	// MCP search_library mirrors REST filters and exact ASIN search.
	if got := mcpWorkTitles(t, f, f.adminKey, map[string]any{"format": "ebook"}); !slices.Equal(got, []string{"Admin Kindle", "Plain Ebook"}) {
		t.Fatalf("MCP format=ebook = %v", got)
	}
	if got := mcpWorkTitles(t, f, f.adminKey, map[string]any{"provider": "kindle"}); !slices.Equal(got, []string{"Admin Kindle"}) {
		t.Fatalf("MCP provider=kindle = %v", got)
	}
	if got := mcpWorkTitles(t, f, f.adminKey, map[string]any{"q": " b00adm0001 "}); !slices.Equal(got, []string{"Admin Kindle"}) {
		t.Fatalf("MCP exact ASIN = %v", got)
	}
	f.fails(f.adminKey, "search_library", map[string]any{"format": "kobo"}, "format")
	f.fails(f.adminKey, "search_library", map[string]any{"provider": "kobo"}, "provider")

	// MCP tools/list advertises the expanded format enum, provider enum, and mark_copy_owned Kindle fields.
	assertKindleMCPSchema(t, f)

	// leave-tbr retains Kindle copies while deleting confirmed print copies.
	var printCopy library.Copy
	f.ok(f.adminKey, "mark_copy_owned", map[string]any{"work_id": adminKindle.ID, "format": "paperback"}, &printCopy)
	res, body = f.restAs(f.adminKey, "POST", "/api/v1/works/"+adminKindle.ID+"/leave-tbr", map[string]any{
		"copies": []map[string]any{{"id": printCopy.ID, "format": printCopy.Format, "quantity": printCopy.Quantity}},
	})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("leave-tbr = %d: %s", res.StatusCode, body)
	}
	var after library.WorkDetail
	f.ok(f.adminKey, "get_work", map[string]any{"work_id": adminKindle.ID}, &after)
	if after.UserStatus != "none" || len(after.Copies) != 1 || after.Copies[0].Provider != library.ProviderKindle || after.KindleURL != library.KindleURL("B00ADM0001") {
		t.Fatalf("after leave-tbr = status=%q copies=%+v url=%q", after.UserStatus, after.Copies, after.KindleURL)
	}
}

func assertKindleMCPSchema(t *testing.T, f *mcpFixture) {
	t.Helper()
	r := f.rpc(f.adminKey, "tools/list", map[string]any{})
	var list struct {
		Tools []struct {
			Name        string `json:"name"`
			InputSchema struct {
				Properties map[string]struct {
					Enum []string `json:"enum"`
				} `json:"properties"`
			} `json:"inputSchema"`
		} `json:"tools"`
	}
	if r.Error != nil || json.Unmarshal(r.Result, &list) != nil {
		t.Fatalf("tools/list: %+v", r.Error)
	}
	var gotSearch, gotCopy bool
	for _, tl := range list.Tools {
		switch tl.Name {
		case "search_library":
			gotSearch = slices.Equal(tl.InputSchema.Properties["format"].Enum, []string{"all", "physical", "ebook", "audiobook"}) &&
				slices.Equal(tl.InputSchema.Properties["provider"].Enum, []string{"all", "kindle"})
		case "mark_copy_owned":
			_, hasASIN := tl.InputSchema.Properties["kindle_asin"]
			gotCopy = hasASIN && slices.Equal(tl.InputSchema.Properties["provider"].Enum, []string{"", "kindle"})
		}
	}
	if !gotSearch || !gotCopy {
		t.Fatalf("MCP kindle schema mismatch: search_library=%v mark_copy_owned=%v", gotSearch, gotCopy)
	}
}
