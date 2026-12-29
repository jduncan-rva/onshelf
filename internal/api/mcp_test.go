package api

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/metadata"
)

type mcpFixture struct {
	t           *testing.T
	url         string
	adminCookie *http.Cookie
	adminKey    string
	memberKey   string
	workA       string // owned, admin tbr
	workB       string // not owned
	conn        *sql.DB
}

func newMCPFixture(t *testing.T) *mcpFixture {
	t.Helper()
	return newMCPFixtureWith(t, metadata.NewResolver(metadata.Config{Disabled: true}))
}

func newMCPFixtureWith(t *testing.T, resolver *metadata.Resolver) *mcpFixture {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	hs := httptest.NewServer(newTestServer(Config{
		Auth:     auth.NewStore(conn),
		Library:  library.NewStore(conn, filepath.Join(dir, "covers")),
		Resolver: resolver,
	}))
	t.Cleanup(hs.Close) // registered last, runs before db close
	f := &mcpFixture{t: t, url: hs.URL, conn: conn}

	res, body := f.rest("POST", "/api/v1/auth/setup", nil, map[string]string{
		"email": "alex@example.test", "display_name": "Alex Reader", "password": "password123",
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
	if res.StatusCode != http.StatusOK {
		t.Fatalf("member login = %d: %s", res.StatusCode, body)
	}
	f.memberKey = f.createKey(res.Cookies()[0])

	f.workA = f.createWork(map[string]any{
		"title": "The Left Hand of Darkness", "authors": []string{"Ursula K. Le Guin"},
		"isbn": "9780441478125", "format": "paperback", "owned": true, "status": "tbr",
	})
	f.workB = f.createWork(map[string]any{"title": "Kindred", "authors": []string{"Octavia E. Butler"}, "isbn": "9780807083697"})
	return f
}

func (f *mcpFixture) rest(method, path string, cookie *http.Cookie, body any) (*http.Response, []byte) {
	f.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req, _ := http.NewRequest(method, f.url+path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	return f.do(req)
}

func (f *mcpFixture) do(req *http.Request) (*http.Response, []byte) {
	f.t.Helper()
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatalf("%s %s: %v", req.Method, req.URL, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res, b
}

func (f *mcpFixture) createKey(cookie *http.Cookie) string {
	f.t.Helper()
	res, body := f.rest("POST", "/api/v1/api-keys", cookie, map[string]string{"name": "mcp"})
	if res.StatusCode != http.StatusCreated {
		f.t.Fatalf("create key = %d: %s", res.StatusCode, body)
	}
	var out struct{ Token string }
	_ = json.Unmarshal(body, &out)
	return out.Token
}

func (f *mcpFixture) createWork(in map[string]any) string {
	f.t.Helper()
	res, body := f.rest("POST", "/api/v1/works", f.adminCookie, in)
	if res.StatusCode != http.StatusCreated {
		f.t.Fatalf("create work = %d: %s", res.StatusCode, body)
	}
	var w library.WorkDetail
	_ = json.Unmarshal(body, &w)
	return w.ID
}

// restWork reads a work through the REST API as the key's owner.
func (f *mcpFixture) restWork(key, id string) library.WorkDetail {
	f.t.Helper()
	req, _ := http.NewRequest("GET", f.url+"/api/v1/works/"+id, nil)
	req.Header.Set("Authorization", "Bearer "+key)
	res, body := f.do(req)
	if res.StatusCode != http.StatusOK {
		f.t.Fatalf("get work = %d: %s", res.StatusCode, body)
	}
	var w library.WorkDetail
	_ = json.Unmarshal(body, &w)
	return w
}

func (f *mcpFixture) post(headers map[string]string, payload any) (*http.Response, []byte) {
	f.t.Helper()
	b, _ := json.Marshal(payload)
	req, _ := http.NewRequest("POST", f.url+"/api/v1/mcp", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return f.do(req)
}

type rpcResponse struct {
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (f *mcpFixture) rpc(key, method string, params any) rpcResponse {
	f.t.Helper()
	res, body := f.post(map[string]string{"Authorization": "Bearer " + key},
		map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if res.StatusCode != http.StatusOK {
		f.t.Fatalf("%s: HTTP %d: %s", method, res.StatusCode, body)
	}
	var out rpcResponse
	if err := json.Unmarshal(body, &out); err != nil {
		f.t.Fatalf("%s: decode %q: %v", method, body, err)
	}
	return out
}

type toolResult struct {
	IsError           bool `json:"isError"`
	Content           []struct{ Text string }
	StructuredContent json.RawMessage `json:"structuredContent"`
}

func (f *mcpFixture) call(key, tool string, args map[string]any) toolResult {
	f.t.Helper()
	r := f.rpc(key, "tools/call", map[string]any{"name": tool, "arguments": args})
	if r.Error != nil {
		f.t.Fatalf("%s: protocol error %+v", tool, r.Error)
	}
	var tr toolResult
	_ = json.Unmarshal(r.Result, &tr)
	return tr
}

// ok calls a tool, requires success, and decodes structured output into dst.
func (f *mcpFixture) ok(key, tool string, args map[string]any, dst any) {
	f.t.Helper()
	tr := f.call(key, tool, args)
	if tr.IsError {
		f.t.Fatalf("%s(%v) failed: %+v", tool, args, tr.Content)
	}
	if err := json.Unmarshal(tr.StructuredContent, dst); err != nil {
		f.t.Fatalf("%s: decode structured content: %v", tool, err)
	}
}

func (f *mcpFixture) fails(key, tool string, args map[string]any, want string) {
	f.t.Helper()
	tr := f.call(key, tool, args)
	if !tr.IsError || len(tr.Content) == 0 || !strings.Contains(tr.Content[0].Text, want) {
		f.t.Fatalf("%s(%v): want tool error containing %q, got %+v", tool, args, want, tr)
	}
}

type searchOut struct {
	Works []library.WorkSummary `json:"works"`
	Total int                   `json:"total"`
}

func TestMCPToolsEndToEnd(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	key := f.adminKey

	var init struct {
		ServerInfo   struct{ Name string } `json:"serverInfo"`
		Capabilities struct {
			Tools *struct{} `json:"tools"`
		} `json:"capabilities"`
	}
	r := f.rpc(key, "initialize", map[string]any{
		"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
		"clientInfo": map[string]string{"name": "test", "version": "1"},
	})
	if r.Error != nil || json.Unmarshal(r.Result, &init) != nil || init.ServerInfo.Name != "onshelf" || init.Capabilities.Tools == nil {
		t.Fatalf("initialize: %+v %s", r.Error, r.Result)
	}

	var list struct {
		Tools []struct {
			Name        string
			Description string
			InputSchema struct {
				Type       string
				Properties map[string]json.RawMessage
			} `json:"inputSchema"`
		}
	}
	r = f.rpc(key, "tools/list", map[string]any{})
	if r.Error != nil || json.Unmarshal(r.Result, &list) != nil {
		t.Fatalf("tools/list: %+v", r.Error)
	}
	var names []string
	for _, tl := range list.Tools {
		if tl.InputSchema.Type != "object" || tl.Description == "" {
			t.Fatalf("tool %s: schema type %q, description %q", tl.Name, tl.InputSchema.Type, tl.Description)
		}
		if tl.Name == "search_library" || tl.Name == "mark_copy_owned" {
			for prop := range tl.InputSchema.Properties {
				if strings.Contains(prop, "shelf") {
					t.Fatalf("%s schema unexpectedly exposes %q property: %+v", tl.Name, prop, tl.InputSchema.Properties)
				}
			}
		}
		if tl.Name == "search_library" {
			var fmtProp, provProp struct {
				Type string   `json:"type"`
				Enum []string `json:"enum"`
			}
			raw, ok := tl.InputSchema.Properties["format"]
			if !ok || json.Unmarshal(raw, &fmtProp) != nil || fmtProp.Type != "string" || !slices.Equal(fmtProp.Enum, []string{"all", "physical", "ebook", "audiobook"}) {
				t.Fatalf("search_library format schema = %s (ok=%v), want string enum [all physical ebook audiobook]", raw, ok)
			}
			raw, ok = tl.InputSchema.Properties["provider"]
			if !ok || json.Unmarshal(raw, &provProp) != nil || provProp.Type != "string" || !slices.Equal(provProp.Enum, []string{"all", "kindle"}) {
				t.Fatalf("search_library provider schema = %s (ok=%v), want string enum [all kindle]", raw, ok)
			}
		}
		names = append(names, tl.Name)
	}
	slices.Sort(names)
	want := []string{"add_content_warning", "add_to_up_next", "check_book", "dismiss_content_warning", "get_impression_stats", "get_up_next", "get_work", "leave_tbr", "list_content_warnings_vocabulary", "log_read_run", "mark_copy_owned", "remove_content_warning", "remove_from_up_next", "reorder_up_next", "restore_content_warning", "search_library", "set_reading_status", "update_content_warning"}
	if !slices.Equal(names, want) {
		t.Fatalf("tools = %v, want %v", names, want)
	}

	var chk library.CheckResult
	f.ok(key, "check_book", map[string]any{"q": "978-0-441-47812-5"}, &chk)
	if chk.Verdict != "owned_unread" || chk.Headline != "Owned (print) · Unread (on your TBR)" || chk.MatchedBy != "isbn13" || chk.Work == nil || chk.Work.ID != f.workA {
		t.Fatalf("check by isbn = %+v", chk)
	}
	if !slices.Equal(chk.Work.OwnedFormats, []string{"paperback"}) || chk.Work.AudiobookshelfURL != "" {
		t.Fatalf("check by isbn ownership = formats=%v url=%q", chk.Work.OwnedFormats, chk.Work.AudiobookshelfURL)
	}
	chk = library.CheckResult{}
	f.ok(key, "check_book", map[string]any{"q": "octavia butler kindred"}, &chk)
	if chk.MatchedBy != "search" || chk.Work == nil || chk.Work.ID != f.workB || chk.Verdict != "not_in_library" {
		t.Fatalf("check by title/author = %+v", chk)
	}

	// All four work statuses round-trip through REST; omitted fields are preserved.
	var ub library.UserBook
	f.ok(key, "set_reading_status", map[string]any{"work_id": f.workB, "status": "tbr", "rating": 4.5, "reflection": "Gripping\n\ngift from mom"}, &ub)
	for _, st := range []string{"reading", "read", "dnf"} {
		f.ok(key, "set_reading_status", map[string]any{"work_id": f.workB, "status": st}, &ub)
		got := f.restWork(key, f.workB).UserBook
		if got.Status != st || got.Reflection != "Gripping\n\ngift from mom" || got.Rating == nil || *got.Rating != 4.5 {
			t.Fatalf("after status %s: REST user_book = %+v", st, got)
		}
	}

	var s searchOut
	f.ok(key, "search_library", map[string]any{"filter": "dnf"}, &s)
	if s.Total != 1 || len(s.Works) != 1 || s.Works[0].ID != f.workB || s.Works[0].UserStatus != "dnf" {
		t.Fatalf("search dnf = %+v", s)
	}
	f.ok(key, "search_library", map[string]any{"q": "darkness", "filter": "owned_unread"}, &s)
	if s.Total != 1 || s.Works[0].ID != f.workA {
		t.Fatalf("search owned_unread = %+v", s)
	}
	f.ok(key, "search_library", map[string]any{"sort": "title", "limit": 1, "offset": 1}, &s)
	if s.Total != 2 || len(s.Works) != 1 || s.Works[0].ID != f.workA {
		t.Fatalf("search paged = %+v", s)
	}

	var c library.Copy
	f.ok(key, "mark_copy_owned", map[string]any{"work_id": f.workB, "format": "hardcover", "quantity": 2}, &c)
	if c.WorkID != f.workB || c.Format != "hardcover" || c.Quantity != 2 {
		t.Fatalf("copy = %+v", c)
	}
	if w := f.restWork(key, f.workB); !w.Owned || len(w.Copies) != 1 || w.Copies[0].Format != "hardcover" || w.Copies[0].Quantity != 2 {
		t.Fatalf("REST work after copy = %+v", w.Copies)
	}

	var run library.ReadRun
	f.ok(key, "log_read_run", map[string]any{"work_id": f.workA, "status": "finished", "finished_at": "2026-12-01", "pages_read": 304}, &run)
	if w := f.restWork(key, f.workA); len(w.ReadRuns) != 1 || w.ReadRuns[0].ID != run.ID || w.ReadRuns[0].FinishedAt != "2026-12-01" || w.UserBook.Status != "read" {
		t.Fatalf("REST work after run: runs=%+v status=%s", w.ReadRuns, w.UserBook.Status)
	}

	var d library.WorkDetail
	f.ok(key, "get_work", map[string]any{"work_id": f.workA}, &d)
	if d.ID != f.workA || len(d.ReadRuns) != 1 || len(d.Copies) != 1 || d.UserBook.Status != "read" {
		t.Fatalf("get_work = %+v", d)
	}

	// Status-only Read stayed snapshot-only; log_completion records today's run once.
	if w := f.restWork(key, f.workB); len(w.ReadRuns) != 0 {
		t.Fatalf("status-only read invented history: %+v", w.ReadRuns)
	}
	for i := 0; i < 2; i++ {
		f.ok(key, "set_reading_status", map[string]any{"work_id": f.workB, "status": "read", "log_completion": true}, &ub)
	}
	if w := f.restWork(key, f.workB); w.UserBook.Status != "read" || len(w.ReadRuns) != 1 || w.ReadRuns[0].Status != "finished" || w.ReadRuns[0].FinishedAt != time.Now().Format("2006-01-02") || w.ReadRuns[0].Source != "manual" {
		t.Fatalf("log_completion: status=%q runs=%+v", w.UserBook.Status, w.ReadRuns)
	}
}

func TestMCPHouseholdPrivacy(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	var ub library.UserBook
	var run library.ReadRun
	f.ok(f.adminKey, "set_reading_status", map[string]any{"work_id": f.workA, "status": "read", "reflection": "admin review\n\nadmin secret", "rating": 5}, &ub)
	f.ok(f.adminKey, "log_read_run", map[string]any{"work_id": f.workA, "finished_at": "2025-01-01"}, &run)
	f.ok(f.memberKey, "set_reading_status", map[string]any{"work_id": f.workA, "status": "reading", "reflection": "sam review\n\nsam secret"}, &ub)
	f.ok(f.memberKey, "log_read_run", map[string]any{"work_id": f.workA, "status": "reading", "started_at": "2026-12-01"}, &run)

	noAdminData := func(name string, tr toolResult) {
		t.Helper()
		raw := string(tr.StructuredContent) + tr.Content[0].Text
		for _, secret := range []string{"admin review", "admin secret", "2025-01-01"} {
			if strings.Contains(raw, secret) {
				t.Fatalf("%s leaked %q to member: %s", name, secret, raw)
			}
		}
	}

	tr := f.call(f.memberKey, "check_book", map[string]any{"q": "9780441478125"})
	noAdminData("check_book", tr)
	var chk library.CheckResult
	_ = json.Unmarshal(tr.StructuredContent, &chk)
	w := chk.Work
	if chk.Verdict != "not_owned_tbr" || w.Owned || len(w.Copies) != 0 || w.UserBook.Reflection != "sam review\n\nsam secret" || len(w.ReadRuns) != 1 || w.ReadRuns[0].ID != run.ID {
		t.Fatalf("member check = %+v", chk)
	}
	if len(chk.HouseholdActivity) != 1 || chk.HouseholdActivity[0].DisplayName != "Alex Reader" || chk.HouseholdActivity[0].Status != "read" {
		t.Fatalf("household summary = %+v", chk.HouseholdActivity)
	}

	tr = f.call(f.memberKey, "get_work", map[string]any{"work_id": f.workA})
	noAdminData("get_work", tr)
	var d map[string]json.RawMessage
	_ = json.Unmarshal(tr.StructuredContent, &d)
	if _, ok := d["household_activity"]; ok {
		t.Fatalf("get_work exposes household_activity: %s", d["household_activity"])
	}
	var detail library.WorkDetail
	_ = json.Unmarshal(tr.StructuredContent, &detail)
	if len(detail.Copies) != 0 || detail.UserBook.Reflection != "sam review\n\nsam secret" {
		t.Fatalf("member get_work copies=%+v user_book=%+v", detail.Copies, detail.UserBook)
	}

	tr = f.call(f.memberKey, "search_library", map[string]any{"q": "darkness"})
	noAdminData("search_library", tr)
	var s searchOut
	_ = json.Unmarshal(tr.StructuredContent, &s)
	if s.Total != 1 || s.Works[0].UserStatus != "reading" || s.Works[0].UserRating != nil || s.Works[0].Owned {
		t.Fatalf("member search = %+v", s)
	}

	// A caller cannot target another user: there is no user argument to set.
	f.fails(f.memberKey, "set_reading_status", map[string]any{"work_id": f.workA, "status": "dnf", "user_id": ub.UserID}, "user_id")
	f.fails(f.memberKey, "log_read_run", map[string]any{"work_id": f.workA, "user_id": "x"}, "user_id")
	admin := f.restWork(f.adminKey, f.workA)
	if admin.UserBook.Status != "read" || admin.UserBook.Reflection != "admin review\n\nadmin secret" || len(admin.ReadRuns) != 1 || admin.ReadRuns[0].FinishedAt != "2025-01-01" {
		t.Fatalf("admin state altered: %+v runs=%+v", admin.UserBook, admin.ReadRuns)
	}
}

func TestMCPAuthAndOrigin(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	mutate := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "set_reading_status", "arguments": map[string]any{"work_id": f.workA, "status": "dnf"}}}
	expect401 := func(name string, req *http.Request) {
		t.Helper()
		res, body := f.do(req)
		if res.StatusCode != http.StatusUnauthorized || !strings.HasPrefix(res.Header.Get("WWW-Authenticate"), "Bearer") {
			t.Fatalf("%s: got %d (%q): %s", name, res.StatusCode, res.Header.Get("WWW-Authenticate"), body)
		}
		if st := f.restWork(f.adminKey, f.workA).UserBook.Status; st != "tbr" {
			t.Fatalf("%s: mutation executed, status = %s", name, st)
		}
	}
	newReq := func(method string, auth ...string) *http.Request {
		b, _ := json.Marshal(mutate)
		req, _ := http.NewRequest(method, f.url+"/api/v1/mcp", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		for _, a := range auth {
			req.Header.Add("Authorization", a)
		}
		return req
	}

	expect401("missing header", newReq("POST"))
	expect401("missing header GET", newReq("GET"))
	expect401("missing header DELETE", newReq("DELETE"))
	expect401("basic scheme", newReq("POST", "Basic "+f.adminKey))
	expect401("no token", newReq("POST", "Bearer"))
	expect401("bad token shape", newReq("POST", "Bearer "+f.adminKey+" extra"))
	expect401("duplicate headers", newReq("POST", "Bearer "+f.adminKey, "Bearer "+f.adminKey))
	expect401("invalid key", newReq("POST", "Bearer onshelf_not-a-real-key"))
	cookieReq := newReq("POST")
	cookieReq.AddCookie(f.adminCookie)
	expect401("session cookie only", cookieReq)

	// Lowercase scheme is accepted.
	if res, body := f.do(newReq("POST", "bearer "+f.memberKey)); res.StatusCode != http.StatusOK {
		t.Fatalf("lowercase bearer = %d: %s", res.StatusCode, body)
	}

	// Stateless transport: authenticated GET and DELETE have no stream/session.
	if res, body := f.do(newReq("GET", "Bearer "+f.memberKey)); res.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("authenticated GET = %d: %s", res.StatusCode, body)
	}
	if res, body := f.do(newReq("DELETE", "Bearer "+f.memberKey)); res.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("authenticated DELETE = %d: %s", res.StatusCode, body)
	}

	// Browser requests from untrusted origins are denied even with a valid key.
	evil := newReq("POST", "Bearer "+f.adminKey)
	evil.Header.Set("Origin", "https://evil.example")
	if res, body := f.do(evil); res.StatusCode != http.StatusForbidden {
		t.Fatalf("evil origin = %d: %s", res.StatusCode, body)
	}
	if st := f.restWork(f.adminKey, f.workA).UserBook.Status; st != "tbr" {
		t.Fatalf("evil origin mutated: %s", st)
	}

	// Revoked key: works once, then 401 after deletion via REST.
	key := f.createKey(f.adminCookie)
	if r := f.rpc(key, "tools/list", map[string]any{}); r.Error != nil {
		t.Fatalf("fresh key tools/list: %+v", r.Error)
	}
	res, body := f.rest("GET", "/api/v1/api-keys", f.adminCookie, nil)
	var keys struct {
		APIKeys []auth.APIKey `json:"api_keys"`
	}
	if res.StatusCode != http.StatusOK || json.Unmarshal(body, &keys) != nil {
		t.Fatalf("list keys = %d: %s", res.StatusCode, body)
	}
	for _, k := range keys.APIKeys {
		if strings.HasPrefix(key, k.Prefix) && k.LastUsedAt != nil {
			if res, body := f.rest("DELETE", "/api/v1/api-keys/"+k.ID, f.adminCookie, nil); res.StatusCode != http.StatusNoContent {
				t.Fatalf("revoke = %d: %s", res.StatusCode, body)
			}
		}
	}
	expect401("revoked key", newReq("POST", "Bearer "+key))
}

func oversizedMCPRequest(t *testing.T, url, token, workID string) *http.Request {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "set_reading_status",
			"arguments": map[string]any{
				"work_id":    workID,
				"status":     "dnf",
				"reflection": strings.Repeat("x", mcpMaxBodyBytes),
			},
		},
	})
	if err != nil {
		t.Fatalf("marshal oversized payload: %v", err)
	}
	if len(payload) <= mcpMaxBodyBytes {
		t.Fatalf("payload len %d <= mcpMaxBodyBytes %d", len(payload), mcpMaxBodyBytes)
	}
	req, _ := http.NewRequest(http.MethodPost, url+"/api/v1/mcp", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	return req
}

func TestMCPBodyCap(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	res, body := f.do(oversizedMCPRequest(t, f.url, f.adminKey, f.workA))
	if res.StatusCode != http.StatusRequestEntityTooLarge && res.StatusCode != http.StatusBadRequest {
		t.Fatalf("oversized API-key POST = %d, want 413 or 400: %s", res.StatusCode, body)
	}
	if st := f.restWork(f.adminKey, f.workA).UserBook.Status; st != "tbr" {
		t.Fatalf("oversized API-key POST mutated status to %q", st)
	}
}

func TestMCPInvalidCalls(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	key := f.adminKey

	r := f.rpc(key, "tools/call", map[string]any{"name": "delete_everything", "arguments": map[string]any{}})
	if r.Error == nil {
		t.Fatalf("unknown tool: want protocol error, got %s", r.Result)
	}

	f.fails(key, "check_book", map[string]any{}, "q")
	f.fails(key, "check_book", map[string]any{"q": "  "}, "q is required")
	f.fails(key, "get_work", map[string]any{}, "work_id")
	f.fails(key, "get_work", map[string]any{"work_id": 42}, "work_id")
	f.fails(key, "get_work", map[string]any{"work_id": " "}, "work_id is required")
	f.fails(key, "search_library", map[string]any{"filter": "everything"}, "filter")
	f.fails(key, "search_library", map[string]any{"ownership": "borrowed"}, "ownership")
	f.fails(key, "search_library", map[string]any{"reading_state": "someday"}, "reading_state")
	f.fails(key, "search_library", map[string]any{"filter": "tbr", "ownership": "not_owned"}, "cannot combine")
	f.fails(key, "search_library", map[string]any{"filter": "owned_unread", "reading_state": "read"}, "cannot combine")
	f.fails(key, "search_library", map[string]any{"limit": "ten"}, "limit")
	f.fails(key, "set_reading_status", map[string]any{"work_id": f.workA}, "status")
	f.fails(key, "set_reading_status", map[string]any{"work_id": f.workA, "status": "finished"}, "status")
	f.fails(key, "set_reading_status", map[string]any{"work_id": f.workA, "status": "read", "rating": 7}, "rating")
	f.fails(key, "set_reading_status", map[string]any{"work_id": f.workA, "status": "tbr", "log_completion": true}, "log_completion")
	f.fails(key, "log_read_run", map[string]any{"work_id": f.workA, "status": "read"}, "status")
	f.fails(key, "log_read_run", map[string]any{"work_id": f.workA, "edition_id": "missing-edition"}, "edition")
	f.fails(key, "log_read_run", map[string]any{"work_id": f.workA, "edition_id": f.restWork(key, f.workB).Editions[0].ID}, "does not belong to work")
	f.fails(key, "mark_copy_owned", map[string]any{"work_id": f.workA, "quantity": "two"}, "quantity")

	for tool, args := range map[string]map[string]any{
		"get_work":           {"work_id": "missing"},
		"set_reading_status": {"work_id": "missing", "status": "read"},
		"mark_copy_owned":    {"work_id": "missing"},
		"log_read_run":       {"work_id": "missing"},
	} {
		f.fails(key, tool, args, "work not found")
	}

	w := f.restWork(key, f.workA)
	if w.UserBook.Status != "tbr" || len(w.Copies) != 1 || len(w.ReadRuns) != 0 {
		t.Fatalf("failed calls mutated state: status=%s copies=%d runs=%d", w.UserBook.Status, len(w.Copies), len(w.ReadRuns))
	}
}

// restAs calls the REST API authenticated by the given API key.
func (f *mcpFixture) restAs(key, method, path string, body any) (*http.Response, []byte) {
	f.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req, _ := http.NewRequest(method, f.url+path, &buf)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	return f.do(req)
}

// tagWork replaces the key owner's personal tags on a work via REST.
func (f *mcpFixture) tagWork(key, workID string, tags ...string) {
	f.t.Helper()
	if tags == nil {
		tags = []string{} // explicit empty list clears tags; null leaves them unchanged
	}
	if res, body := f.restAs(key, "PUT", "/api/v1/works/"+workID+"/user-state", map[string]any{"tags": tags}); res.StatusCode != http.StatusOK {
		f.t.Fatalf("tag work = %d: %s", res.StatusCode, body)
	}
}

func TestMCPPrivateTagSearch(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	f.tagWork(f.adminKey, f.workA, "alexpick")

	search := func(key, q string) []string {
		t.Helper()
		var s searchOut
		f.ok(key, "search_library", map[string]any{"q": q}, &s)
		ids := []string{}
		for _, w := range s.Works {
			ids = append(ids, w.ID)
		}
		return ids
	}
	check := func(key, q string) library.CheckResult {
		t.Helper()
		var c library.CheckResult
		f.ok(key, "check_book", map[string]any{"q": q}, &c)
		return c
	}

	if got := search(f.adminKey, "alex darkness"); !slices.Equal(got, []string{f.workA}) {
		t.Fatalf("admin own-tag search = %v", got)
	}
	if got := search(f.memberKey, "alexpick"); len(got) != 0 {
		t.Fatalf("member saw admin tag via search_library: %v", got)
	}
	if c := check(f.memberKey, "alexpick"); c.Work != nil || len(c.Matches) != 0 {
		t.Fatalf("member saw admin tag via check_book: %+v", c)
	}
	if c := check(f.adminKey, "alexpick"); c.Work == nil || c.Work.ID != f.workA || c.MatchedBy != "search" {
		t.Fatalf("admin own-tag check_book = %+v", c)
	}
	if c := check(f.memberKey, "9780441478125"); c.Work == nil || c.Work.ID != f.workA || c.MatchedBy != "isbn13" {
		t.Fatalf("member ISBN check_book = %+v", c)
	}

	f.reveal(f.workB)
	f.tagWork(f.memberKey, f.workB, "samsnext")
	f.tagWork(f.adminKey, f.workA)
	if got := search(f.adminKey, "alexpick"); len(got) != 0 {
		t.Fatalf("admin removed tag still matches: %v", got)
	}
	if got := search(f.memberKey, "sams butler"); !slices.Equal(got, []string{f.workB}) {
		t.Fatalf("member own-tag search = %v", got)
	}
	if got := search(f.adminKey, "samsnext"); len(got) != 0 {
		t.Fatalf("admin saw member tag: %v", got)
	}
}

func TestMCPVisibleLibrary(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	for _, q := range []string{"kindred", "9780807083697"} {
		var out searchOut
		f.ok(f.memberKey, "search_library", map[string]any{"q": q}, &out)
		if out.Total != 0 || len(out.Works) != 0 {
			t.Fatalf("hidden search %q: %+v", q, out)
		}
		var chk library.CheckResult
		f.ok(f.memberKey, "check_book", map[string]any{"q": q}, &chk)
		if chk.Work != nil || chk.Verdict != "not_in_library" || chk.MatchedBy != "none" || len(chk.HouseholdActivity) != 0 {
			t.Fatalf("hidden check %q: %+v", q, chk)
		}
	}
	f.fails(f.memberKey, "get_work", map[string]any{"work_id": f.workB}, "not found")
	var own library.CheckResult
	f.ok(f.adminKey, "check_book", map[string]any{"q": "9780807083697"}, &own)
	if own.Work == nil || own.Work.ID != f.workB || len(own.HouseholdActivity) != 0 {
		t.Fatalf("caller-tracked check: %+v", own)
	}
	var out searchOut
	f.ok(f.memberKey, "search_library", map[string]any{}, &out)
	if out.Total != 0 || len(out.Works) != 0 {
		t.Fatalf("member list: %+v", out)
	}
	var chk library.CheckResult
	f.ok(f.memberKey, "check_book", map[string]any{"q": "9780441478125"}, &chk)
	if chk.Work == nil || len(chk.HouseholdActivity) != 1 || chk.HouseholdActivity[0].Status != "unread" {
		t.Fatalf("owned check: %+v", chk)
	}
}

func TestAPIDeleteWorkGuard(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	f.reveal(f.workB)
	f.tagWork(f.memberKey, f.workB, "samsecret")
	res, body := f.restAs(f.adminKey, "DELETE", "/api/v1/works/"+f.workB, nil)
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("delete = %d: %s", res.StatusCode, body)
	}
	if w := f.restWork(f.memberKey, f.workB); !slices.Equal(w.Tags, []string{"samsecret"}) {
		t.Fatalf("member tags lost: %+v", w)
	}
	if res, body := f.restAs(f.memberKey, "DELETE", "/api/v1/works/"+f.workB, nil); res.StatusCode != http.StatusNoContent {
		t.Fatalf("last owner delete %d %s", res.StatusCode, body)
	}
	f.fails(f.memberKey, "get_work", map[string]any{"work_id": f.workB}, "not found")
}

func TestMCPUpNext(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	var out upNextResult
	f.fails(f.memberKey, "add_to_up_next", map[string]any{"work_id": f.workB}, "not found")
	f.ok(f.adminKey, "add_to_up_next", map[string]any{"work_id": f.workA}, &out)
	f.ok(f.adminKey, "add_to_up_next", map[string]any{"work_id": f.workB, "position": 1}, &out)
	if out.Total != 2 || out.Works[0].ID != f.workB {
		t.Fatalf("add: %+v", out)
	}
	f.ok(f.memberKey, "get_up_next", map[string]any{}, &out)
	if out.Total != 0 || len(out.Works) != 0 {
		t.Fatalf("queue leaked: %+v", out)
	}
	f.fails(f.memberKey, "remove_from_up_next", map[string]any{"work_id": f.workA}, "not found")
	f.ok(f.adminKey, "reorder_up_next", map[string]any{"work_ids": []string{f.workA, f.workB}}, &out)
	if out.Works[0].ID != f.workA {
		t.Fatalf("order: %+v", out)
	}
	f.ok(f.adminKey, "remove_from_up_next", map[string]any{"work_id": f.workA}, &out)
	if out.Total != 1 || out.Works[0].UpNextPosition == nil || *out.Works[0].UpNextPosition != 1 {
		t.Fatalf("remove: %+v", out)
	}
}

func TestMCPGenreFilter(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	if res, body := f.restAs(f.adminKey, "PATCH", "/api/v1/works/"+f.workA, map[string]any{"genres": []string{"Sci-Fi"}}); res.StatusCode != http.StatusOK {
		t.Fatalf("patch workA = %d: %s", res.StatusCode, body)
	}
	if res, body := f.restAs(f.adminKey, "PATCH", "/api/v1/works/"+f.workB, map[string]any{"genres": []string{"Sci-Fi", "Historical"}}); res.StatusCode != http.StatusOK {
		t.Fatalf("patch workB = %d: %s", res.StatusCode, body)
	}
	var out searchOut
	f.ok(f.adminKey, "search_library", map[string]any{"genre": "  sci-fi "}, &out)
	if out.Total != 2 || len(out.Works) != 2 {
		t.Fatalf("admin genre search = %+v", out)
	}
	f.ok(f.memberKey, "search_library", map[string]any{"genre": "sci-fi"}, &out)
	if out.Total != 0 || len(out.Works) != 0 {
		t.Fatalf("member genre search = %+v", out)
	}
	f.ok(f.memberKey, "search_library", map[string]any{"genre": "historical"}, &out)
	if out.Total != 0 || len(out.Works) != 0 {
		t.Fatalf("member hidden genre search = %+v", out)
	}
}

func TestMCPUnownedTBRFilter(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	workC := f.createWork(map[string]any{"title": "Unowned Wish", "authors": []string{"Anon"}, "status": "tbr"})
	f.ok(f.adminKey, "set_reading_status", map[string]any{"work_id": f.workB, "status": "tbr"}, &struct{}{})
	f.reveal(f.workB)
	f.ok(f.memberKey, "set_reading_status", map[string]any{"work_id": f.workB, "status": "tbr"}, &struct{}{})

	var admin searchOut
	f.ok(f.adminKey, "search_library", map[string]any{"filter": "unowned_tbr"}, &admin)
	if admin.Total != 2 || len(admin.Works) != 2 || admin.Works[0].ID == f.workA || admin.Works[1].ID == f.workA {
		t.Fatalf("admin unowned_tbr = %+v", admin)
	}
	var member searchOut
	f.ok(f.memberKey, "search_library", map[string]any{"filter": "unowned_tbr"}, &member)
	if member.Total != 1 || len(member.Works) != 1 || member.Works[0].ID != f.workB {
		t.Fatalf("member unowned_tbr = %+v", member)
	}
	var narrowed searchOut
	f.ok(f.adminKey, "search_library", map[string]any{"filter": "unowned_tbr", "q": "Unowned Wish"}, &narrowed)
	if narrowed.Total != 1 || narrowed.Works[0].ID != workC {
		t.Fatalf("admin unowned_tbr with q = %+v", narrowed)
	}
}

func TestDateAddedRESTAndMCP(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	c := f.createWork(map[string]any{"title": "Darkness Alpha", "owned": true})
	for _, x := range []struct{ key, id, date string }{
		{f.adminKey, f.workA, "2024-01-01"}, {f.adminKey, c, "2025-01-01"},
		{f.memberKey, f.workA, "2026-01-01"}, {f.memberKey, c, "2023-01-01"},
	} {
		if res, body := f.restAs(x.key, "PUT", "/api/v1/works/"+x.id+"/user-state", map[string]any{"date_added": x.date}); res.StatusCode != http.StatusOK {
			t.Fatalf("set date: %d %s", res.StatusCode, body)
		}
	}
	for _, tc := range []struct {
		key  string
		want []string
	}{{f.adminKey, []string{c, f.workA}}, {f.memberKey, []string{f.workA, c}}} {
		for offset, id := range tc.want {
			var m searchOut
			f.ok(tc.key, "search_library", map[string]any{"q": "darkness", "sort": "added", "limit": 1, "offset": offset}, &m)
			if m.Total != 2 || len(m.Works) != 1 || m.Works[0].ID != id {
				t.Fatalf("MCP page %d: %+v", offset, m)
			}
			req, _ := http.NewRequest("GET", f.url+"/api/v1/works?q=darkness&sort=added&limit=1&offset="+string(rune('0'+offset)), nil)
			req.Header.Set("Authorization", "Bearer "+tc.key)
			res, body := f.do(req)
			var out searchOut
			if res.StatusCode != http.StatusOK || json.Unmarshal(body, &out) != nil || out.Total != 2 || len(out.Works) != 1 || out.Works[0].ID != id {
				t.Fatalf("REST page %d: %d %s", offset, res.StatusCode, body)
			}
		}
	}
}

func TestMCPComposableFilters(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	ownedRead := f.createWork(map[string]any{"title": "Owned Read", "authors": []string{"Alpha"}, "owned": true, "format": "paperback", "status": "read"})
	wish := f.createWork(map[string]any{"title": "Wish Book", "authors": []string{"Beta"}, "status": "tbr"})
	audioOwned := f.createWork(map[string]any{"title": "Audio Book", "authors": []string{"Gamma"}, "owned": true, "format": "audiobook", "status": "reading"})
	f.ok(f.adminKey, "add_to_up_next", map[string]any{"work_id": wish, "position": 1}, &struct{}{})
	f.ok(f.adminKey, "add_to_up_next", map[string]any{"work_id": f.workA, "position": 2}, &struct{}{})
	f.reveal(f.workB)
	f.ok(f.memberKey, "set_reading_status", map[string]any{"work_id": f.workB, "status": "tbr"}, &struct{}{})

	idsOf := func(key string, args map[string]any) ([]string, int) {
		t.Helper()
		var out searchOut
		f.ok(key, "search_library", args, &out)
		ids := make([]string, len(out.Works))
		for i, w := range out.Works {
			ids[i] = w.ID
		}
		return ids, out.Total
	}

	for _, tc := range []struct {
		name string
		key  string
		args map[string]any
		want []string
	}{
		{"admin_owned_read", f.adminKey, map[string]any{"ownership": "owned", "reading_state": "read"}, []string{ownedRead}},
		{"admin_owned_tbr", f.adminKey, map[string]any{"ownership": "owned", "reading_state": "tbr"}, []string{f.workA}},
		{"admin_wishlist", f.adminKey, map[string]any{"ownership": "not_owned", "reading_state": "tbr"}, []string{wish}},
		{"admin_legacy_unowned_tbr", f.adminKey, map[string]any{"filter": "unowned_tbr"}, []string{wish}},
		{"admin_owned_unread", f.adminKey, map[string]any{"ownership": "owned", "reading_state": "unread"}, []string{f.workA}},
		{"admin_legacy_owned_unread", f.adminKey, map[string]any{"filter": "owned_unread"}, []string{f.workA}},
		{"admin_filter_all_with_axis", f.adminKey, map[string]any{"filter": "all", "ownership": "owned", "reading_state": "reading"}, []string{audioOwned}},
		{"admin_up_next_order", f.adminKey, map[string]any{"reading_state": "up_next"}, []string{wish, f.workA}},
		{"admin_owned_up_next", f.adminKey, map[string]any{"ownership": "owned", "reading_state": "up_next"}, []string{f.workA}},
		{"admin_not_owned_physical_empty", f.adminKey, map[string]any{"ownership": "not_owned", "format": "physical"}, []string{}},
		{"admin_not_owned_audiobook_empty", f.adminKey, map[string]any{"ownership": "not_owned", "format": "audiobook"}, []string{}},
		{"member_not_owned_hides_admin_wish", f.memberKey, map[string]any{"ownership": "not_owned"}, []string{f.workB}},
		{"member_wishlist", f.memberKey, map[string]any{"ownership": "not_owned", "reading_state": "tbr"}, []string{f.workB}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, total := idsOf(tc.key, tc.args)
			if total != len(tc.want) || !slices.Equal(got, tc.want) {
				t.Fatalf("got %v total=%d; want %v total=%d", got, total, tc.want, len(tc.want))
			}
		})
	}

	for _, id := range []string{ownedRead, audioOwned} {
		f.ok(f.memberKey, "mark_copy_owned", map[string]any{"work_id": id, "format": "ebook"}, &struct{}{})
	}
	if page, total := idsOf(f.memberKey, map[string]any{"ownership": "owned", "reading_state": "unread", "sort": "title", "limit": 1, "offset": 1}); total != 2 || len(page) != 1 {
		t.Fatalf("paginated member owned+unread: page=%v total=%d", page, total)
	}
	// Acquiring a copy removes wish from Wishlist while keeping TBR.
	f.ok(f.adminKey, "mark_copy_owned", map[string]any{"work_id": wish, "format": "hardcover"}, &struct{}{})
	if got, total := idsOf(f.adminKey, map[string]any{"ownership": "not_owned", "reading_state": "tbr"}); total != 0 || len(got) != 0 {
		t.Fatalf("wishlist after mark_copy_owned = %v total=%d; want empty", got, total)
	}
	if _, total := idsOf(f.adminKey, map[string]any{"ownership": "owned", "reading_state": "tbr"}); total != 2 {
		t.Fatalf("owned+tbr after mark_copy_owned total=%d; want 2", total)
	}
}

func TestPersonalReflectionContract(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	path := "/api/v1/works/" + f.workA + "/user-state"
	for _, field := range []string{"review", "private_notes", "moods", "pace"} {
		args := map[string]any{field: nil}
		res, body := f.rest("PUT", path, f.adminCookie, args)
		if res.StatusCode != 400 || !strings.Contains(string(body), "reflection") || !strings.Contains(string(body), "impression") {
			t.Fatalf("REST %s: %d %s", field, res.StatusCode, body)
		}
		args["work_id"] = f.workA
		args["status"] = "read"
		f.fails(f.adminKey, "set_reading_status", args, "reflection and impression")
	}
	i := library.Impression{Summary: "Beautiful prose", Moods: []string{"reflective"}, Worked: []string{"writing"}, Dragged: []string{}}
	args := map[string]any{"status": "read", "reflection": "Personal thought", "impression": i}
	res, body := f.rest("PUT", path, f.adminCookie, args)
	if res.StatusCode != 200 {
		t.Fatalf("REST impression: %d %s", res.StatusCode, body)
	}
	var ub library.UserBook
	if err := json.Unmarshal(body, &ub); err != nil || !ub.ImpressionLocked || ub.Impression == nil || ub.Impression.Summary != i.Summary || ub.Reflection != "Personal thought" {
		t.Fatalf("REST state: %s %v", body, err)
	}
	args["work_id"] = f.workA
	args["reflection"] = "MCP thought"
	f.ok(f.adminKey, "set_reading_status", args, &ub)
	if !ub.ImpressionLocked || ub.Reflection != "MCP thought" || ub.Impression == nil || ub.Impression.Summary != i.Summary {
		t.Fatalf("MCP state: %+v", ub)
	}
	i.Dragged = []string{"writing"}
	args["impression"] = i
	f.fails(f.adminKey, "set_reading_status", args, "disjoint")
	delete(args, "work_id")
	res, body = f.rest("PUT", path, f.adminCookie, args)
	if res.StatusCode != 400 || !strings.Contains(string(body), "disjoint") {
		t.Fatalf("invalid impression: %d %s", res.StatusCode, body)
	}
}

func TestImpressionFilterRESTAndMCPParity(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	var state library.UserBook
	f.ok(f.adminKey, "set_reading_status", map[string]any{"work_id": f.workA, "status": "dnf", "reflection": "private reflection", "impression": map[string]any{"summary": "admin taste", "moods": []string{"dark"}, "pace": "slow", "worked": []string{"writing"}, "dragged": []string{"plot"}, "dnf_reason": "pacing", "keep": "unhaul"}}, &state)
	f.ok(f.memberKey, "set_reading_status", map[string]any{"work_id": f.workA, "status": "dnf", "reflection": "member reflection secret", "impression": map[string]any{"summary": "member taste secret", "moods": []string{"funny"}, "pace": "fast", "worked": []string{"ending"}, "dragged": []string{"narration"}, "dnf_reason": "content", "keep": "one_and_done"}}, &state)
	f.tagWork(f.adminKey, f.workA, "focus")
	if res, body := f.restAs(f.adminKey, "PATCH", "/api/v1/works/"+f.workA, map[string]any{"genres": []string{"Sci-fi"}}); res.StatusCode != 200 {
		t.Fatalf("genre: %d %s", res.StatusCode, body)
	}
	for _, tc := range []struct{ name, own, other string }{
		{"mood", "dark", "funny"}, {"pace", "slow", "fast"}, {"worked", "writing", "ending"}, {"dragged", "plot", "narration"}, {"dnf_reason", "pacing", "content"}, {"keep", "unhaul", "one_and_done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, label := range []string{tc.own, tc.other} {
				want := 0
				if label == tc.own {
					want = 1
				}
				res, body := f.restAs(f.adminKey, "GET", "/api/v1/works?ownership=owned&reading_state=dnf&format=physical&genre=Sci-fi&tag=focus&q=darkness&sort=title&limit=1&"+tc.name+"="+label, nil)
				var rest, mcp searchOut
				if res.StatusCode != 200 || json.Unmarshal(body, &rest) != nil || rest.Total != want || len(rest.Works) != want {
					t.Fatalf("REST %s: %d %s", label, res.StatusCode, body)
				}
				f.ok(f.adminKey, "search_library", map[string]any{"ownership": "owned", "reading_state": "dnf", "format": "physical", "genre": "Sci-fi", "tag": "focus", "q": "darkness", "sort": "title", "limit": 1, tc.name: label}, &mcp)
				if mcp.Total != rest.Total || len(mcp.Works) != len(rest.Works) || (want == 1 && mcp.Works[0].ID != rest.Works[0].ID) {
					t.Fatalf("MCP mismatch: %+v vs %+v", mcp, rest)
				}
			}
			res, body := f.restAs(f.adminKey, "GET", "/api/v1/works?"+tc.name+"=unknown", nil)
			if res.StatusCode != 400 {
				t.Fatalf("invalid %s: %d %s", tc.name, res.StatusCode, body)
			}
			f.fails(f.adminKey, "search_library", map[string]any{tc.name: "unknown"}, tc.name)
		})
	}
	res, body := f.restAs(f.adminKey, "GET", "/api/v1/impression-facets", nil)
	var facets map[string][]library.LabelCount
	if res.StatusCode != 200 || json.Unmarshal(body, &facets) != nil || len(facets) != 6 {
		t.Fatalf("facets: %d %s", res.StatusCode, body)
	}
	for name, label := range map[string]string{"mood": "dark", "pace": "slow", "worked": "writing", "dragged": "plot", "dnf_reason": "pacing", "keep": "unhaul"} {
		if !slices.Equal(facets[name], []library.LabelCount{{Label: label, Count: 1}}) {
			t.Fatalf("%s facets: %+v", name, facets[name])
		}
	}
	assertImpressionPrivacy(t, f)
	assertImpressionStatsParity(t, f)
}

func assertImpressionPrivacy(t *testing.T, f *mcpFixture) {
	t.Helper()
	for _, path := range []string{"/api/v1/works/" + f.workA, "/api/v1/check?q=9780441478125", "/api/v1/export/json", "/api/v1/export/storygraph", "/api/v1/offline-snapshot"} {
		res, body := f.rest("GET", path, f.adminCookie, nil)
		if res.StatusCode != 200 || strings.Contains(string(body), "member taste secret") || strings.Contains(string(body), "member reflection secret") || strings.Contains(string(body), "funny") || strings.Contains(string(body), "one_and_done") {
			t.Fatalf("privacy %s: %d %s", path, res.StatusCode, body)
		}
	}
}

func assertImpressionStatsParity(t *testing.T, f *mcpFixture) {
	t.Helper()
	f.fails(f.adminKey, "get_impression_stats", map[string]any{"user_id": "someone"}, "user_id")
	f.fails(f.adminKey, "get_impression_stats", map[string]any{"year": "bad"}, "year")
	var run library.ReadRun
	f.ok(f.adminKey, "log_read_run", map[string]any{"work_id": f.workA, "status": "dnf", "finished_at": "2026-01-01"}, &run)
	f.ok(f.memberKey, "log_read_run", map[string]any{"work_id": f.workA, "status": "dnf", "finished_at": "2026-01-01"}, &run)
	res, body := f.restAs(f.adminKey, "GET", "/api/v1/stats?year=2026", nil)
	var stats library.StatsResponse
	if res.StatusCode != 200 || json.Unmarshal(body, &stats) != nil {
		t.Fatalf("stats: %d %s", res.StatusCode, body)
	}
	var taste library.ImpressionStatsResponse
	f.ok(f.adminKey, "get_impression_stats", map[string]any{"year": "2026"}, &taste)
	if !reflect.DeepEqual(taste.ImpressionBreakdowns, stats.ImpressionBreakdowns) || !slices.Equal(taste.DNFReasonBreakdown.Year, []library.LabelCount{{Label: "pacing", Count: 1}}) {
		t.Fatalf("stats parity: %+v vs %+v", taste, stats.ImpressionBreakdowns)
	}
}

// seedStructuredWorks adds an owned print work with pages, genres and tags and
// an owned audiobook with a 15h edition; it returns (print, audio) IDs.
func (f *mcpFixture) seedStructuredWorks() (string, string) {
	f.t.Helper()
	printID := f.createWork(map[string]any{"title": "Short Print", "authors": []string{"Ann Leckie"}, "format": "paperback",
		"page_count": 120, "owned": true, "rating": 4.5, "tags": []string{"comfort"}})
	if res, body := f.restAs(f.adminKey, "PATCH", "/api/v1/works/"+printID, map[string]any{"genres": []string{"Fantasy"}, "index_tags": []string{"space"}}); res.StatusCode != http.StatusOK {
		f.t.Fatalf("patch printID = %d: %s", res.StatusCode, body)
	}
	audio := f.createWork(map[string]any{"title": "Long Audio", "authors": []string{"Martha Wells"}, "format": "audiobook", "owned": true})
	if _, err := f.conn.Exec(`INSERT INTO editions (id, work_id, format, duration_seconds, created_at) VALUES ('long-audio', ?, 'audiobook', 54000, 1)`, audio); err != nil {
		f.t.Fatal(err)
	}
	return printID, audio
}

func TestMCPStructuredFilters(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	printID, audio := f.seedStructuredWorks()
	if res, body := f.restAs(f.adminKey, "PATCH", "/api/v1/works/"+f.workA, map[string]any{"genres": []string{"Sci-Fi"}}); res.StatusCode != http.StatusOK {
		t.Fatalf("patch workA = %d: %s", res.StatusCode, body)
	}
	ids := func(out searchOut) []string {
		got := []string{}
		for _, w := range out.Works {
			got = append(got, w.ID)
		}
		slices.Sort(got)
		return got
	}
	sorted := func(v ...string) []string { slices.Sort(v); return v }
	for _, tc := range []struct {
		args map[string]any
		want []string
	}{
		{map[string]any{"genre": "fantasy"}, []string{printID}},
		{map[string]any{"genre": []string{"fantasy", "sci-fi"}}, sorted(printID, f.workA)},
		{map[string]any{"tag": "comfort"}, []string{printID}},
		{map[string]any{"tag": []string{"SPACE", "comfort"}, "title": "short", "author": "leckie"}, []string{printID}},
		{map[string]any{"tag": []string{"space", "missing"}}, []string{}},
		{map[string]any{"length": "long", "format": "audiobook"}, []string{audio}},
		{map[string]any{"min_pages": 100, "max_pages": 120, "min_rating": 4.5, "rated": true}, []string{printID}},
		{map[string]any{"min_duration_minutes": 900}, []string{audio}},
	} {
		var out searchOut
		f.ok(f.adminKey, "search_library", tc.args, &out)
		if got := ids(out); out.Total != len(tc.want) || !slices.Equal(got, tc.want) {
			t.Errorf("search_library(%v) = %v total %d, want %v", tc.args, got, out.Total, tc.want)
		}
	}
	var out searchOut
	f.ok(f.memberKey, "search_library", map[string]any{"tag": "comfort"}, &out)
	if out.Total != 0 {
		t.Fatalf("member saw admin personal tag: %+v", out)
	}
	f.ok(f.adminKey, "search_library", map[string]any{"length": "long"}, &out)
	if len(out.Works) != 1 || out.Works[0].DurationSeconds == nil || *out.Works[0].DurationSeconds != 54000 {
		t.Fatalf("long audio summary = %+v", out.Works)
	}
	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"length": "epic"}, "length"},
		{map[string]any{"min_pages": 1.5}, "min_pages"},
		{map[string]any{"max_duration_minutes": -1}, "duration_minutes"},
		{map[string]any{"min_pages": 10, "max_pages": 5}, "exceeds"},
		{map[string]any{"min_rating": 3.1}, "quarter"},
		{map[string]any{"rated": false, "max_rating": 3}, "rated=false"},
		{map[string]any{"rated": "maybe"}, "rated"},
	} {
		f.fails(f.adminKey, "search_library", tc.args, tc.want)
	}
}

func TestMCPCheckBookKindleASINLinkAndShortLink(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	const asin = "B00B7NPRY8"
	kindleID := f.createWork(map[string]any{
		"title": "Kindle Dune", "authors": []string{"Frank Herbert"},
		"format": "ebook", "provider": library.ProviderKindle, "asin": asin, "owned": true, "status": "tbr",
	})

	var shortRes library.CheckResult
	f.ok(f.memberKey, "check_book", map[string]any{"q": "https://a.co/d/abc123"}, &shortRes)
	if shortRes.InputKind != library.LookupKindShortLink || shortRes.InputNotice != library.ShortLinkNotice || shortRes.Verdict != "not_in_library" || shortRes.Work != nil {
		t.Fatalf("short link check_book = %+v", shortRes)
	}

	var urlRes library.CheckResult
	f.ok(f.adminKey, "check_book", map[string]any{"q": "https://www.amazon.com/Dune-Frank-Herbert/dp/" + asin}, &urlRes)
	if urlRes.InputKind != library.LookupKindKindleLink || urlRes.ASIN != asin || urlRes.MatchedBy != "asin" || urlRes.Work == nil || urlRes.Work.ID != kindleID {
		t.Fatalf("kindle url check_book = %+v", urlRes)
	}

	var asinRes library.CheckResult
	f.ok(f.adminKey, "check_book", map[string]any{"q": strings.ToLower(asin)}, &asinRes)
	if asinRes.InputKind != library.LookupKindASIN || asinRes.ASIN != asin || asinRes.MatchedBy != "asin" || asinRes.Work == nil || asinRes.Work.ID != kindleID {
		t.Fatalf("bare asin check_book = %+v", asinRes)
	}

	r := f.rpc(f.adminKey, "tools/list", map[string]any{})
	if r.Error != nil {
		t.Fatalf("tools/list: %+v", r.Error)
	}
	var list struct {
		Tools []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(r.Result, &list); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tl := range list.Tools {
		if tl.Name == "check_book" {
			found = true
			if !strings.Contains(tl.Description, "ASIN") || !strings.Contains(tl.Description, "short_link") {
				t.Fatalf("check_book description missing ASIN/short_link guidance: %s", tl.Description)
			}
		}
	}
	if !found {
		t.Fatal("check_book tool not listed")
	}
}
