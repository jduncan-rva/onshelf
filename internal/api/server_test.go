package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/metadata"
)

// The no-store policy now comes solely from withSecurityHeaders; these routes
// must still carry it on rejection and redirect responses.
func TestAPINoStoreAndOpenAPIWithoutExplicitHeaders(t *testing.T) {
	t.Parallel()
	f := newRouterFixture(t, nil)

	for _, target := range []string{"/api/v1/tags", "/api/v1/genres"} {
		rec := httptest.NewRecorder()
		f.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusUnauthorized || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s unauth: status=%d cache-control=%q, want 401 no-store", target, rec.Code, rec.Header().Get("Cache-Control"))
		}
	}
	// SSO is not configured here, so start and callback take the disabled redirect.
	for _, target := range []string{"/api/v1/auth/sso/start", "/api/v1/auth/sso/callback"} {
		rec := httptest.NewRecorder()
		f.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/?sso_error=disabled" || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: status=%d location=%q cache-control=%q", target, rec.Code, rec.Header().Get("Location"), rec.Header().Get("Cache-Control"))
		}
	}

	want, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatalf("read openapi.yaml: %v", err)
	}
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/openapi.yaml", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/yaml; charset=utf-8" || !bytes.Equal(rec.Body.Bytes(), want) {
		t.Fatalf("openapi status=%d content-type=%q bodyMatch=%v", rec.Code, rec.Header().Get("Content-Type"), bytes.Equal(rec.Body.Bytes(), want))
	}
}

func TestAPIAuthenticatedTagsGenresNoStore(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	for _, target := range []string{"/api/v1/tags", "/api/v1/genres"} {
		res, body := f.restAs(f.memberKey, http.MethodGet, target, nil)
		if res.StatusCode != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s authed: status=%d cache-control=%q body=%s", target, res.StatusCode, res.Header.Get("Cache-Control"), body)
		}
	}
}

func TestAPIRoundTrip(t *testing.T) {
	t.Parallel()
	f := newRouterFixture(t, nil)

	do := func(method, path string, body any, bearer string) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		f.router.ServeHTTP(rec, req)
		return rec
	}

	if r := do("GET", "/api/v1/health", nil, ""); r.Code != http.StatusOK {
		t.Fatalf("health status = %d", r.Code)
	}
	if r := do("GET", "/api/v1/openapi.yaml", nil, ""); r.Code != http.StatusOK {
		t.Fatalf("openapi status = %d", r.Code)
	}
	if r := do("GET", "/api/v1/works", nil, ""); r.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauth works, got %d", r.Code)
	}

	setupRec := do("POST", "/api/v1/auth/setup", map[string]string{
		"email":        "alex@example.test",
		"display_name": "Alex Reader",
		"password":     "password123",
	}, "")
	if setupRec.Code != http.StatusCreated {
		t.Fatalf("setup = %d: %s", setupRec.Code, setupRec.Body.String())
	}
	cookie := setupRec.Result().Cookies()[0]

	// Create API key via session cookie.
	keyReq := httptest.NewRequest("POST", "/api/v1/api-keys", bytes.NewBufferString(`{"name":"CLI"}`))
	keyReq.Header.Set("Content-Type", "application/json")
	keyReq.AddCookie(cookie)
	keyRec := httptest.NewRecorder()
	f.router.ServeHTTP(keyRec, keyReq)
	if keyRec.Code != http.StatusCreated {
		t.Fatalf("create api key = %d: %s", keyRec.Code, keyRec.Body.String())
	}
	var keyResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(keyRec.Body.Bytes(), &keyResp)

	// Create book and check via Bearer API key.
	createRec := do("POST", "/api/v1/works", map[string]any{
		"title":   "The Left Hand of Darkness",
		"authors": []string{"Ursula K. Le Guin"},
		"isbn":    "9780441478125",
		"format":  "paperback",
		"owned":   true,
		"status":  "tbr",
	}, keyResp.Token)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create work = %d: %s", createRec.Code, createRec.Body.String())
	}

	checkRec := do("GET", "/api/v1/check?q=978-0-441-47812-5", nil, keyResp.Token)
	if checkRec.Code != http.StatusOK {
		t.Fatalf("check = %d: %s", checkRec.Code, checkRec.Body.String())
	}
	var chk library.CheckResult
	_ = json.Unmarshal(checkRec.Body.Bytes(), &chk)
	if chk.Verdict != "owned_unread" || chk.Headline != "Owned (print) · Unread (on your TBR)" {
		t.Fatalf("expected owned_unread with print TBR headline, got %+v", chk)
	}
	if chk.Work == nil || len(chk.Work.OwnedFormats) != 1 || chk.Work.OwnedFormats[0] != "paperback" || chk.Work.AudiobookshelfURL != "" {
		t.Fatalf("unexpected ownership fields on check result: %+v", chk.Work)
	}
	if chk.Work == nil || len(chk.Work.Copies) != 1 || chk.Work.Copies[0].Format != "paperback" || chk.Work.Copies[0].Quantity != 1 {
		t.Fatalf("unexpected copies on check result: %+v", chk.Work)
	}
	if strings.Contains(checkRec.Body.String(), `"shelf`) {
		t.Fatalf("unexpected shelf field in check JSON: %s", checkRec.Body.String())
	}
}

func TestAPIPrivateTagSearch(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	f.tagWork(f.adminKey, f.workA, "alexpick")
	f.tagWork(f.memberKey, f.workA, "samshelf")

	list := func(key, q string) string {
		t.Helper()
		res, body := f.restAs(key, "GET", "/api/v1/works?q="+q, nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("list works %q = %d: %s", q, res.StatusCode, body)
		}
		var out struct {
			Works []library.WorkSummary `json:"works"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("decode list: %v: %s", err, body)
		}
		ids := []string{}
		for _, w := range out.Works {
			ids = append(ids, w.ID)
		}
		return strings.Join(ids, ",")
	}
	check := func(key, q string) library.CheckResult {
		t.Helper()
		res, body := f.restAs(key, "GET", "/api/v1/check?q="+q, nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("check %q = %d: %s", q, res.StatusCode, body)
		}
		var c library.CheckResult
		if err := json.Unmarshal(body, &c); err != nil {
			t.Fatalf("decode check: %v: %s", err, body)
		}
		return c
	}

	for _, tc := range []struct{ key, q, want string }{
		{f.adminKey, "alex", f.workA},
		{f.adminKey, "guin+alexpick", f.workA},
		{f.adminKey, "samshelf", ""},
		{f.memberKey, "samsh", f.workA},
		{f.memberKey, "alexpick", ""},
		{f.memberKey, "kindred", ""},
	} {
		if got := list(tc.key, tc.q); got != tc.want {
			t.Fatalf("list %q = %q, want %q", tc.q, got, tc.want)
		}
	}
	if c := check(f.memberKey, "alexpick"); c.Work != nil || c.Verdict != "not_in_library" {
		t.Fatalf("member check saw admin tag: %+v", c)
	}
	if c := check(f.adminKey, "alexpick"); c.Work == nil || c.Work.ID != f.workA {
		t.Fatalf("admin own-tag check = %+v", c)
	}
	if c := check(f.memberKey, "9780441478125"); c.Work == nil || c.Work.ID != f.workA || c.MatchedBy != "isbn13" {
		t.Fatalf("member ISBN check = %+v", c)
	}
}

func TestAPIVisibleLibrary(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	for _, q := range []string{"kindred", "9780807083697"} {
		res, body := f.restAs(f.memberKey, "GET", "/api/v1/works?q="+q, nil)
		var out searchOut
		if err := json.Unmarshal(body, &out); err != nil || res.StatusCode != http.StatusOK || out.Total != 0 || len(out.Works) != 0 {
			t.Fatalf("hidden search %q: %d %s (%v)", q, res.StatusCode, body, err)
		}
		res, body = f.restAs(f.memberKey, "GET", "/api/v1/check?q="+q, nil)
		var chk library.CheckResult
		if err := json.Unmarshal(body, &chk); err != nil || res.StatusCode != http.StatusOK || chk.Work != nil || chk.Verdict != "not_in_library" || chk.MatchedBy != "none" || len(chk.HouseholdActivity) != 0 {
			t.Fatalf("hidden check %q: %d %s (%v)", q, res.StatusCode, body, err)
		}
	}
	if res, body := f.restAs(f.memberKey, "GET", "/api/v1/works/"+f.workB, nil); res.StatusCode != http.StatusNotFound {
		t.Fatalf("hidden detail: %d %s", res.StatusCode, body)
	}
	if res, body := f.restAs(f.memberKey, "GET", "/api/v1/works/"+f.workA, nil); res.StatusCode != http.StatusNotFound || strings.Contains(string(body), "household_activity") {
		t.Fatalf("owned detail: %d %s", res.StatusCode, body)
	}
	res, body := f.restAs(f.adminKey, "GET", "/api/v1/check?q=9780807083697", nil)
	var own library.CheckResult
	if err := json.Unmarshal(body, &own); err != nil || res.StatusCode != http.StatusOK || own.Work == nil || own.Work.ID != f.workB || len(own.HouseholdActivity) != 0 {
		t.Fatalf("caller-tracked check: %d %s (%v)", res.StatusCode, body, err)
	}
	res, body = f.restAs(f.memberKey, "GET", "/api/v1/check?q=9780441478125", nil)
	var chk library.CheckResult
	if err := json.Unmarshal(body, &chk); err != nil || res.StatusCode != http.StatusOK || chk.Work == nil || len(chk.HouseholdActivity) != 1 || chk.HouseholdActivity[0].Status != "unread" {
		t.Fatalf("owned check: %d %s (%v)", res.StatusCode, body, err)
	}
}

func TestAPIGenresRoundTrip(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)

	// Un-genred work JSON includes "genres":[] (never null).
	res, body := f.restAs(f.adminKey, "GET", "/api/v1/works/"+f.workA, nil)
	if res.StatusCode != http.StatusOK || !strings.Contains(string(body), `"genres":[]`) {
		t.Fatalf("expected empty genres array: %d %s", res.StatusCode, body)
	}

	// PATCH genres normalizes and locks "genres" override.
	res, body = f.restAs(f.adminKey, "PATCH", "/api/v1/works/"+f.workA, map[string]any{
		"genres": []string{"  Sci-Fi ", "sci-fi", "Speculative Fiction"},
	})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("patch workA genres = %d: %s", res.StatusCode, body)
	}
	var d library.WorkDetail
	if err := json.Unmarshal(body, &d); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"genres":["Sci-Fi","Speculative Fiction"]`) || !strings.Contains(strings.Join(d.MetadataOverrides, ","), "genres") {
		t.Fatalf("unexpected patch response: %s", body)
	}

	// Set a genre on workB (visible only to admin, not member).
	res, body = f.restAs(f.adminKey, "PATCH", "/api/v1/works/"+f.workB, map[string]any{
		"genres": []string{"Historical Fiction"},
	})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("patch workB genres = %d: %s", res.StatusCode, body)
	}

	// GET /api/v1/genres respects visibility.
	res, body = f.restAs(f.memberKey, "GET", "/api/v1/genres", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("member genres = %d: %s", res.StatusCode, body)
	}
	var genresOut struct {
		Genres []library.LabelCount `json:"genres"`
	}
	if err := json.Unmarshal(body, &genresOut); err != nil {
		t.Fatal(err)
	}
	if len(genresOut.Genres) != 0 || strings.Contains(string(body), "Historical Fiction") {
		t.Fatalf("member saw unexpected genres: %s", body)
	}

	// Acquiring the shared work exposes its catalog genres to the member only.
	if res, body := f.restAs(f.memberKey, "POST", "/api/v1/works/"+f.workA+"/copies", map[string]any{"format": "ebook"}); res.StatusCode != http.StatusCreated {
		t.Fatalf("member acquisition %d %s", res.StatusCode, body)
	}
	// GET /api/v1/works?genre= filters case-insensitively with whitespace.
	res, body = f.restAs(f.memberKey, "GET", "/api/v1/works?genre=+sci-fi+", nil)
	var listOut searchOut
	if err := json.Unmarshal(body, &listOut); err != nil || res.StatusCode != http.StatusOK || listOut.Total != 1 || listOut.Works[0].ID != f.workA {
		t.Fatalf("member genre filter: %d %s (%v)", res.StatusCode, body, err)
	}
	res, body = f.restAs(f.memberKey, "GET", "/api/v1/works?genre=Historical+Fiction", nil)
	if err := json.Unmarshal(body, &listOut); err != nil || res.StatusCode != http.StatusOK || listOut.Total != 0 {
		t.Fatalf("member hidden genre filter: %d %s (%v)", res.StatusCode, body, err)
	}
}

func TestAPILogoutDeleteSessionError(t *testing.T) {
	t.Parallel()
	f := newRouterFixture(t, nil)
	creds := map[string]string{"email": "alex@example.test", "password": "password123"}
	do := func(path string, body any, cookie *http.Cookie) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		_ = json.NewEncoder(&buf).Encode(body)
		req := httptest.NewRequest("POST", path, &buf)
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		f.router.ServeHTTP(rec, req)
		return rec
	}

	setupRec := do("/api/v1/auth/setup", map[string]string{
		"email": creds["email"], "display_name": "Alex Reader", "password": creds["password"],
	}, nil)
	if setupRec.Code != http.StatusCreated {
		t.Fatalf("setup = %d: %s", setupRec.Code, setupRec.Body.String())
	}

	// Normal logout: 200 and the session cookie is cleared.
	okRec := do("/api/v1/auth/logout", nil, setupRec.Result().Cookies()[0])
	if okRec.Code != http.StatusOK {
		t.Fatalf("logout = %d: %s", okRec.Code, okRec.Body.String())
	}
	if !hasClearedSessionCookie(okRec) {
		t.Fatalf("logout did not clear session cookie: %v", okRec.Result().Cookies())
	}

	// Fresh session, then force DeleteSession to fail by dropping its table.
	loginRec := do("/api/v1/auth/login", creds, nil)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login = %d: %s", loginRec.Code, loginRec.Body.String())
	}
	cookie := loginRec.Result().Cookies()[0]
	if _, err := f.familyDB(cookie).Exec(`DROP TABLE sessions`); err != nil {
		t.Fatalf("drop sessions: %v", err)
	}

	failRec := do("/api/v1/auth/logout", nil, cookie)
	if failRec.Code != http.StatusInternalServerError {
		t.Fatalf("logout with failing store = %d, want 500: %s", failRec.Code, failRec.Body.String())
	}
	if hasClearedSessionCookie(failRec) {
		t.Fatalf("failed logout must not clear session cookie")
	}
}

func hasClearedSessionCookie(rec *httptest.ResponseRecorder) bool {
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.SessionCookieName && c.MaxAge < 0 {
			return true
		}
	}
	return false
}

// familyDB leases the database of the family a routed session cookie names,
// for direct seeding and failure injection; the lease is released at cleanup.
func (f *routerFixture) familyDB(cookie *http.Cookie) *sql.DB {
	f.t.Helper()
	id, ok := auth.SessionFamilyID(cookie.Value)
	if !ok {
		f.t.Fatalf("cookie %q names no family", cookie.Value)
	}
	lease, err := f.pool.Acquire(id)
	if err != nil {
		f.t.Fatalf("acquire family %s: %v", id, err)
	}
	f.t.Cleanup(func() { _ = lease.Release() })
	return lease.DB
}

// actor authenticates a request either with a session cookie or a Bearer key.
type actor struct {
	cookie *http.Cookie
	key    string
}

func (f *mcpFixture) send(method, path string, a actor, body any) (*http.Response, []byte) {
	f.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req, _ := http.NewRequest(method, f.url+path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if a.cookie != nil {
		req.AddCookie(a.cookie)
	}
	if a.key != "" {
		req.Header.Set("Authorization", "Bearer "+a.key)
	}
	return f.do(req)
}

func (f *mcpFixture) memberCookie() *http.Cookie {
	f.t.Helper()
	store := auth.NewStore(f.conn)
	users, err := store.ListUsers(f.t.Context())
	if err != nil {
		f.t.Fatalf("list users: %v", err)
	}
	for _, u := range users {
		if u.Email == "sam@example.test" {
			return sessionCookieFor(f.t, store, u.ID)
		}
	}
	f.t.Fatal("member sam@example.test not seeded")
	return nil
}

func TestAPIRequireAdminRejectsMembers(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	member := actor{cookie: f.memberCookie()}
	memberKey := actor{key: f.memberKey}

	for name, a := range map[string]actor{"session": member, "bearer": memberKey} {
		res, body := f.send("GET", "/api/v1/users", a, nil)
		if res.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "admin access required") {
			t.Fatalf("%s GET /users = %d: %s", name, res.StatusCode, body)
		}
		res, body = f.send("POST", "/api/v1/users", a, map[string]string{
			"email": "evil@example.test", "display_name": "Evil", "password": "password123", "role": "admin",
		})
		if res.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "admin access required") {
			t.Fatalf("%s POST /users = %d: %s", name, res.StatusCode, body)
		}
	}

	res, body := f.send("GET", "/api/v1/users", actor{cookie: f.adminCookie}, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("admin GET /users = %d: %s", res.StatusCode, body)
	}
	if strings.Contains(string(body), "evil@example.test") {
		t.Fatalf("non-admin create left a user row: %s", body)
	}
	var list struct {
		Users []struct{ Email string } `json:"users"`
	}
	_ = json.Unmarshal(body, &list)
	if len(list.Users) != 2 {
		t.Fatalf("expected 2 users (admin + member), got %d: %s", len(list.Users), body)
	}
}

func TestAPIPersonalResourceOwnership(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	admin := actor{cookie: f.adminCookie}
	member := actor{key: f.memberKey}

	// Read run owned by admin on a shared work.
	res, body := f.send("POST", "/api/v1/works/"+f.workA+"/read-runs", admin, map[string]any{
		"status": "finished", "finished_at": "2026-02-01", "pages_read": 300,
	})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("admin add read run = %d: %s", res.StatusCode, body)
	}
	var run library.ReadRun
	_ = json.Unmarshal(body, &run)

	res, body = f.send("PATCH", "/api/v1/read-runs/"+run.ID, member, map[string]any{"status": "dnf"})
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("member PATCH admin run = %d: %s", res.StatusCode, body)
	}
	res, body = f.send("DELETE", "/api/v1/read-runs/"+run.ID, member, nil)
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("member DELETE admin run = %d: %s", res.StatusCode, body)
	}

	work := f.restWork(f.adminKey, f.workA)
	if len(work.ReadRuns) != 1 {
		t.Fatalf("expected admin read run to survive, got %+v", work.ReadRuns)
	}
	got := work.ReadRuns[0]
	if got.ID != run.ID || got.Status != "finished" || got.FinishedAt != "2026-02-01" || got.PagesRead == nil || *got.PagesRead != 300 {
		t.Fatalf("admin read run changed: %+v", got)
	}

	// API keys owned by admin and member.
	createAPIKey := func(a actor, name string) (auth.APIKey, string) {
		t.Helper()
		res, body := f.send("POST", "/api/v1/api-keys", a, map[string]string{"name": name})
		if res.StatusCode != http.StatusCreated {
			t.Fatalf("create %s key = %d: %s", name, res.StatusCode, body)
		}
		var out struct {
			APIKey auth.APIKey `json:"api_key"`
			Token  string      `json:"token"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("decode %s key: %v (%s)", name, err, body)
		}
		return out.APIKey, out.Token
	}
	adminKey, adminToken := createAPIKey(admin, "laptop")
	memberKey, _ := createAPIKey(member, "reader")

	res, body = f.send("DELETE", "/api/v1/api-keys/"+adminKey.ID, member, nil)
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("member DELETE admin key = %d: %s", res.StatusCode, body)
	}

	listAPIKeys := func(a actor) []auth.APIKey {
		t.Helper()
		res, body := f.send("GET", "/api/v1/api-keys", a, nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("list api keys = %d: %s", res.StatusCode, body)
		}
		var out struct {
			APIKeys []auth.APIKey `json:"api_keys"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("decode api keys: %v (%s)", err, body)
		}
		return out.APIKeys
	}
	containsKey := func(keys []auth.APIKey, id, name string) bool {
		return slices.ContainsFunc(keys, func(k auth.APIKey) bool {
			return k.ID == id && (name == "" || k.Name == name)
		})
	}

	adminKeys := listAPIKeys(admin)
	if !containsKey(adminKeys, adminKey.ID, "laptop") {
		t.Fatalf("admin key missing from admin list: %+v", adminKeys)
	}
	if containsKey(adminKeys, memberKey.ID, "") {
		t.Fatalf("member key leaked into admin list: %+v", adminKeys)
	}

	memberKeys := listAPIKeys(member)
	if !containsKey(memberKeys, memberKey.ID, "reader") {
		t.Fatalf("member key missing from member list: %+v", memberKeys)
	}
	if containsKey(memberKeys, adminKey.ID, "") {
		t.Fatalf("admin key leaked into member list: %+v", memberKeys)
	}

	res, body = f.send("GET", "/api/v1/auth/me", actor{key: adminToken}, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("admin key no longer authenticates = %d: %s", res.StatusCode, body)
	}
}

func TestAPIReadRunContracts(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	admin := actor{cookie: f.adminCookie}
	member := actor{key: f.memberKey}

	edA := f.restWork(f.adminKey, f.workA).Editions[0].ID
	edB := f.restWork(f.adminKey, f.workB).Editions[0].ID

	if res, body := f.send("POST", "/api/v1/up-next", admin, map[string]any{"work_id": f.workA}); res.StatusCode != http.StatusOK {
		t.Fatalf("add up next = %d: %s", res.StatusCode, body)
	}

	// Mismatched or missing nonempty edition_id fails atomically with 400.
	for _, badEd := range []string{edB, "missing-edition"} {
		res, body := f.send("POST", "/api/v1/works/"+f.workA+"/read-runs", admin, map[string]any{
			"edition_id": badEd, "status": "finished",
		})
		if res.StatusCode != http.StatusBadRequest {
			t.Fatalf("POST read-run edition %q = %d: %s", badEd, res.StatusCode, body)
		}
		w := f.restWork(f.adminKey, f.workA)
		if len(w.ReadRuns) != 0 || w.UserBook.Status != "tbr" || w.UpNextPosition == nil || *w.UpNextPosition != 1 {
			t.Fatalf("rejected edition %q mutated state: runs=%+v status=%q pos=%v", badEd, w.ReadRuns, w.UserBook.Status, w.UpNextPosition)
		}
	}

	// Empty edition succeeds and stays unset.
	res, body := f.send("POST", "/api/v1/works/"+f.workA+"/read-runs", admin, map[string]any{
		"edition_id": "  ", "status": "dnf", "source": "storygraph",
	})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("POST blank edition = %d: %s", res.StatusCode, body)
	}
	var blank library.ReadRun
	if err := json.Unmarshal(body, &blank); err != nil || blank.EditionID != "" {
		t.Fatalf("blank edition run = %+v (err=%v)", blank, err)
	}

	// Valid edition succeeds, sets status=read, and evicts Up Next.
	res, body = f.send("POST", "/api/v1/works/"+f.workA+"/read-runs", admin, map[string]any{
		"edition_id":       edA,
		"format":           "audiobook",
		"status":           "finished",
		"started_at":       "2026-01-01",
		"finished_at":      "2026-01-12",
		"pages_read":       300,
		"duration_seconds": 1200,
		"source_key":       "manual-1",
	})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("POST valid edition = %d: %s", res.StatusCode, body)
	}
	var created library.ReadRun
	if err := json.Unmarshal(body, &created); err != nil || created.EditionID != edA {
		t.Fatalf("created run = %+v (err=%v)", created, err)
	}
	if w := f.restWork(f.adminKey, f.workA); w.UserBook.Status != "read" || w.UpNextPosition != nil {
		t.Fatalf("expected status=read and evicted queue, got status=%q pos=%v", w.UserBook.Status, w.UpNextPosition)
	}

	findRun := func(id string) library.ReadRun {
		t.Helper()
		for _, r := range f.restWork(f.adminKey, f.workA).ReadRuns {
			if r.ID == id {
				return r
			}
		}
		t.Fatalf("run %s not found", id)
		return library.ReadRun{}
	}
	assertPatch := func(payload map[string]any, check func(raw []byte, got library.ReadRun)) library.ReadRun {
		t.Helper()
		res, body := f.send("PATCH", "/api/v1/read-runs/"+created.ID, admin, payload)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("PATCH %v = %d: %s", payload, res.StatusCode, body)
		}
		var got library.ReadRun
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("decode PATCH response: %v: %s", err, body)
		}
		stored := findRun(created.ID)
		if got.ID != stored.ID || got.EditionID != stored.EditionID || got.Format != stored.Format ||
			got.Status != stored.Status || got.StartedAt != stored.StartedAt || got.FinishedAt != stored.FinishedAt ||
			got.Source != stored.Source || got.SourceKey != stored.SourceKey ||
			got.UserID != stored.UserID || got.WorkID != stored.WorkID || got.CreatedAt != stored.CreatedAt {
			t.Fatalf("PATCH response %+v != stored %+v", got, stored)
		}
		if (got.PagesRead == nil) != (stored.PagesRead == nil) || (got.PagesRead != nil && *got.PagesRead != *stored.PagesRead) {
			t.Fatalf("PATCH pages_read response %v != stored %v", got.PagesRead, stored.PagesRead)
		}
		if (got.DurationSeconds == nil) != (stored.DurationSeconds == nil) || (got.DurationSeconds != nil && *got.DurationSeconds != *stored.DurationSeconds) {
			t.Fatalf("PATCH duration_seconds response %v != stored %v", got.DurationSeconds, stored.DurationSeconds)
		}
		check(body, got)
		return got
	}

	// Partial PATCH preserves edition, dates, format, and metrics.
	assertPatch(map[string]any{"status": "dnf"}, func(_ []byte, got library.ReadRun) {
		if got.Status != "dnf" || got.EditionID != edA || got.Format != "audiobook" ||
			got.StartedAt != "2026-01-01" || got.FinishedAt != "2026-01-12" ||
			got.PagesRead == nil || *got.PagesRead != 300 ||
			got.DurationSeconds == nil || *got.DurationSeconds != 1200 ||
			got.SourceKey != "manual-1" {
			t.Fatalf("status-only PATCH lost history: %+v", got)
		}
	})

	// Explicit zero values persist and round-trip in JSON.
	assertPatch(map[string]any{"pages_read": 0, "duration_seconds": 0}, func(raw []byte, got library.ReadRun) {
		if got.PagesRead == nil || *got.PagesRead != 0 || got.DurationSeconds == nil || *got.DurationSeconds != 0 {
			t.Fatalf("zero PATCH lost zeros: %+v", got)
		}
		if !strings.Contains(string(raw), `"pages_read":0`) || !strings.Contains(string(raw), `"duration_seconds":0`) {
			t.Fatalf("zero PATCH omitted zeros from JSON: %s", raw)
		}
	})

	// Explicit empty strings clear dates; JSON null clears nullable metrics.
	assertPatch(map[string]any{
		"started_at": "", "finished_at": " ", "pages_read": nil, "duration_seconds": nil,
	}, func(_ []byte, got library.ReadRun) {
		if got.StartedAt != "" || got.FinishedAt != "" || got.PagesRead != nil || got.DurationSeconds != nil || got.EditionID != edA {
			t.Fatalf("clear PATCH unexpected result: %+v", got)
		}
	})

	// Null date is treated as omitted and preserves existing date.
	assertPatch(map[string]any{"started_at": "2026-03-01", "pages_read": 42}, func(_ []byte, got library.ReadRun) {
		if got.StartedAt != "2026-03-01" || got.PagesRead == nil || *got.PagesRead != 42 {
			t.Fatalf("set date/pages unexpected: %+v", got)
		}
	})
	last := assertPatch(map[string]any{"started_at": nil}, func(_ []byte, got library.ReadRun) {
		if got.StartedAt != "2026-03-01" || got.PagesRead == nil || *got.PagesRead != 42 || got.EditionID != edA {
			t.Fatalf("null date PATCH did not preserve history: %+v", got)
		}
	})

	// Unknown, immutable, and ill-typed fields fail with 400; member edit fails with 404.
	for _, bad := range []map[string]any{
		{"edition_id": edB},
		{"work_id": f.workB},
		{"source": "goodreads"},
		{"source_key": "other"},
		{"unknown": true},
		{"pages_read": "many"},
	} {
		if res, body := f.send("PATCH", "/api/v1/read-runs/"+created.ID, admin, bad); res.StatusCode != http.StatusBadRequest {
			t.Fatalf("PATCH %v = %d: %s", bad, res.StatusCode, body)
		}
	}
	if res, body := f.send("PATCH", "/api/v1/read-runs/"+created.ID, member, map[string]any{"status": "reading"}); res.StatusCode != http.StatusNotFound {
		t.Fatalf("member PATCH = %d: %s", res.StatusCode, body)
	}
	if stored := findRun(created.ID); stored.StartedAt != last.StartedAt || stored.Status != last.Status || stored.EditionID != edA {
		t.Fatalf("rejected PATCH mutated stored run: %+v", stored)
	}
}

func TestAPIMarkReadLogCompletion(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	admin := actor{cookie: f.adminCookie}
	member := actor{key: f.memberKey}
	path := "/api/v1/works/" + f.workA + "/user-state"
	if res, body := f.send("POST", "/api/v1/up-next", admin, map[string]any{"work_id": f.workA}); res.StatusCode != http.StatusOK {
		t.Fatalf("add up next = %d: %s", res.StatusCode, body)
	}
	for _, bad := range []map[string]any{{"log_completion": true}, {"status": "reading", "log_completion": true}} {
		if res, body := f.send("PUT", path, admin, bad); res.StatusCode != http.StatusBadRequest {
			t.Fatalf("PUT %v = %d: %s", bad, res.StatusCode, body)
		}
	}
	// Member's status-only Read stays snapshot-only and is isolated from admin.
	if res, body := f.send("PUT", path, member, map[string]any{"status": "read", "log_completion": false}); res.StatusCode != http.StatusOK {
		t.Fatalf("member PUT = %d: %s", res.StatusCode, body)
	}
	for i := 0; i < 2; i++ {
		res, body := f.send("PUT", path, admin, map[string]any{"status": "read", "log_completion": true})
		var ub library.UserBook
		if res.StatusCode != http.StatusOK || json.Unmarshal(body, &ub) != nil || ub.Status != "read" || ub.WorkID != f.workA {
			t.Fatalf("PUT completion = %d: %s", res.StatusCode, body)
		}
	}
	w := f.restWork(f.adminKey, f.workA)
	if w.UserBook.Status != "read" || w.UpNextPosition != nil || len(w.ReadRuns) != 1 ||
		w.ReadRuns[0].Status != "finished" || w.ReadRuns[0].FinishedAt != time.Now().Format("2006-01-02") || w.ReadRuns[0].Source != "manual" {
		t.Fatalf("after completion: status=%q pos=%v runs=%+v", w.UserBook.Status, w.UpNextPosition, w.ReadRuns)
	}
	if mw := f.restWork(f.memberKey, f.workA); mw.UserBook.Status != "read" || len(mw.ReadRuns) != 0 {
		t.Fatalf("member state: status=%q runs=%+v", mw.UserBook.Status, mw.ReadRuns)
	}
	if res, body := f.send("DELETE", "/api/v1/read-runs/"+w.ReadRuns[0].ID, member, nil); res.StatusCode != http.StatusNotFound {
		t.Fatalf("member DELETE = %d: %s", res.StatusCode, body)
	}
	if res, body := f.send("DELETE", "/api/v1/read-runs/"+w.ReadRuns[0].ID, admin, nil); res.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE last finished run = %d: %s", res.StatusCode, body)
	}
	// The admin still owns the paperback, so the outcome falls back to TBR.
	if w := f.restWork(f.adminKey, f.workA); w.UserBook.Status != "tbr" || len(w.ReadRuns) != 0 {
		t.Fatalf("after delete: status=%q runs=%+v", w.UserBook.Status, w.ReadRuns)
	}

	// DNF outcome logging is symmetric with Read.
	if res, body := f.send("POST", "/api/v1/up-next", admin, map[string]any{"work_id": f.workA}); res.StatusCode != http.StatusOK {
		t.Fatalf("re-add up next = %d: %s", res.StatusCode, body)
	}
	for i := 0; i < 2; i++ {
		res, body := f.send("PUT", path, admin, map[string]any{"status": "dnf", "log_completion": true})
		var ub library.UserBook
		if res.StatusCode != http.StatusOK || json.Unmarshal(body, &ub) != nil || ub.Status != "dnf" {
			t.Fatalf("PUT dnf completion = %d: %s", res.StatusCode, body)
		}
	}
	dw := f.restWork(f.adminKey, f.workA)
	if dw.UserBook.Status != "dnf" || dw.UpNextPosition != nil || len(dw.ReadRuns) != 1 ||
		dw.ReadRuns[0].Status != "dnf" || dw.ReadRuns[0].FinishedAt != time.Now().Format("2006-01-02") || dw.ReadRuns[0].Source != "manual" {
		t.Fatalf("after dnf completion: status=%q pos=%v runs=%+v", dw.UserBook.Status, dw.UpNextPosition, dw.ReadRuns)
	}
	if res, body := f.send("DELETE", "/api/v1/read-runs/"+dw.ReadRuns[0].ID, admin, nil); res.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE last dnf run = %d: %s", res.StatusCode, body)
	}
	if w := f.restWork(f.adminKey, f.workA); w.UserBook.Status != "tbr" || len(w.ReadRuns) != 0 {
		t.Fatalf("after delete dnf: status=%q runs=%+v", w.UserBook.Status, w.ReadRuns)
	}
	if mw := f.restWork(f.memberKey, f.workA); mw.UserBook.Status != "read" {
		t.Fatalf("member status changed to %q", mw.UserBook.Status)
	}
	// The member owns no copy (the admin's paperback does not count), so it falls back to none.
	if res, body := f.send("PUT", path, member, map[string]any{"status": "dnf", "log_completion": true}); res.StatusCode != http.StatusOK {
		t.Fatalf("member dnf completion = %d: %s", res.StatusCode, body)
	}
	mw := f.restWork(f.memberKey, f.workA)
	if len(mw.ReadRuns) != 1 {
		t.Fatalf("member runs = %+v", mw.ReadRuns)
	}
	if res, body := f.send("DELETE", "/api/v1/read-runs/"+mw.ReadRuns[0].ID, member, nil); res.StatusCode != http.StatusNoContent {
		t.Fatalf("member DELETE last dnf run = %d: %s", res.StatusCode, body)
	}
	if mw := f.restWork(f.memberKey, f.workA); mw.UserBook.Status != "none" {
		t.Fatalf("unowned member after delete dnf: status=%q", mw.UserBook.Status)
	}
}

func sessionCookieValue(cookies []*http.Cookie) string {
	for _, c := range cookies {
		if c.Name == auth.SessionCookieName && c.Value != "" {
			return c.Value
		}
	}
	return ""
}

type setupOutcome struct {
	code   int
	cookie string
	body   string
}

func runConcurrentAPISetup(t *testing.T, sameEmail bool) {
	t.Helper()
	const workers = 8
	// Capacity covers every racing stager, so losers see the setup conflict.
	f := newRouterFixtureCap(t, nil, workers)
	outcomes := make([]setupOutcome, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range workers {
		email := fmt.Sprintf("admin%d@example.test", i)
		if sameEmail {
			email = "admin@example.test"
		}
		wg.Add(1)
		go func(idx int, addr string) {
			defer wg.Done()
			outcomes[idx] = postSetup(f.url, addr, start)
		}(i, email)
	}
	close(start)
	wg.Wait()

	assertSingleSetup(t, outcomes, workers)
	if dirs := f.familyDirs(); len(dirs) != 1 {
		t.Fatalf("family storage = %v, want only the published family", dirs)
	}
	var winner *http.Cookie
	for _, o := range outcomes {
		if o.cookie != "" {
			winner = &http.Cookie{Name: auth.SessionCookieName, Value: o.cookie}
		}
	}
	conn := f.familyDB(winner)
	var userCount, sessionCount int
	if err := conn.QueryRow(`SELECT COUNT(1) FROM users`).Scan(&userCount); err != nil {
		t.Fatalf("count users: %v", err)
	}
	if err := conn.QueryRow(`SELECT COUNT(1) FROM sessions`).Scan(&sessionCount); err != nil {
		t.Fatalf("count sessions: %v", err)
	}
	if userCount != 1 || sessionCount != 1 {
		t.Fatalf("users=%d sessions=%d, want 1 and 1", userCount, sessionCount)
	}
}

func postSetup(baseURL, email string, start <-chan struct{}) setupOutcome {
	payload, _ := json.Marshal(map[string]string{
		"email": email, "display_name": "Admin", "password": "password123",
	})
	<-start
	res, err := http.Post(baseURL+"/api/v1/auth/setup", "application/json", bytes.NewReader(payload))
	if err != nil {
		return setupOutcome{body: err.Error()}
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return setupOutcome{
		code:   res.StatusCode,
		cookie: sessionCookieValue(res.Cookies()),
		body:   string(b),
	}
}

func assertSingleSetup(t *testing.T, outcomes []setupOutcome, workers int) {
	t.Helper()
	var created, conflicts int
	for _, o := range outcomes {
		switch o.code {
		case http.StatusCreated:
			created++
			if o.cookie == "" {
				t.Fatalf("201 response missing session cookie: %s", o.body)
			}
		case http.StatusConflict:
			conflicts++
			if o.cookie != "" {
				t.Fatalf("409 response unexpectedly issued session cookie: %s", o.body)
			}
		default:
			t.Fatalf("unexpected setup status %d: %s", o.code, o.body)
		}
	}
	if created != 1 || conflicts != workers-1 {
		t.Fatalf("created=%d conflicts=%d, want 1 and %d", created, conflicts, workers-1)
	}
}

func TestAPISetupConcurrent(t *testing.T) {
	t.Parallel()
	t.Run("distinct_emails", func(t *testing.T) {
		t.Parallel()
		runConcurrentAPISetup(t, false)
	})
	t.Run("identical_emails", func(t *testing.T) {
		t.Parallel()
		runConcurrentAPISetup(t, true)
	})
}

func (f *routerFixture) getWithAuth(path string, cookie *http.Cookie, authHdr string) (*http.Response, []byte) {
	f.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, f.url+path, nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if authHdr != "" {
		req.Header.Set("Authorization", authHdr)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatalf("GET %s: %v", path, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res, b
}

func (f *routerFixture) createRevokedKey(a reqAuth) string {
	f.t.Helper()
	var created struct {
		APIKey struct {
			ID string `json:"id"`
		} `json:"api_key"`
		Token string `json:"token"`
	}
	_ = json.Unmarshal(f.want(http.StatusCreated, "POST", "/api/v1/api-keys", a, map[string]string{"name": "revoked"}), &created)
	f.want(http.StatusNoContent, "DELETE", "/api/v1/api-keys/"+created.APIKey.ID, a, nil)
	return created.Token
}

func TestAPIAuthPrecedence(t *testing.T) {
	t.Parallel()
	f := newRouterFixture(t, nil)
	admin := f.signIn("/api/v1/auth/setup", "alex@example.test", "password123", "Alex Reader")
	f.want(http.StatusCreated, "POST", "/api/v1/users", admin, map[string]string{"email": "sam@example.test", "display_name": "Sam", "password": "password123"})
	member := f.signIn("/api/v1/auth/login", "sam@example.test", "password123", "")
	adminKey, memberKey := f.apiKey(admin), f.apiKey(member)
	revokedToken := f.createRevokedKey(admin)

	overrideCases := []struct {
		name        string
		cookie      *http.Cookie
		authHdr     string
		wantEmail   string
		usersStatus int
	}{
		{"admin_cookie_member_bearer", admin.cookie, "Bearer " + memberKey, "sam@example.test", http.StatusForbidden},
		{"admin_cookie_member_lower_bearer", admin.cookie, "bearer " + memberKey, "sam@example.test", http.StatusForbidden},
		{"member_cookie_admin_bearer", member.cookie, "Bearer " + adminKey, "alex@example.test", http.StatusOK},
		{"member_cookie_admin_lower_bearer", member.cookie, "bearer " + adminKey, "alex@example.test", http.StatusOK},
		{"admin_cookie_whitespace_fallback", admin.cookie, "   \t  ", "alex@example.test", http.StatusOK},
	}
	for _, tc := range overrideCases {
		t.Run(tc.name, func(t *testing.T) {
			assertAuthOverride(f, tc.cookie, tc.authHdr, tc.wantEmail, tc.usersStatus)
		})
	}
	assertAuthStatus(f, admin.cookie, "   \t  ", true, "alex@example.test")

	rejectCases := []struct {
		name    string
		authHdr string
	}{
		{"invalid_bearer", "Bearer onshelf_invalid"},
		{"revoked_bearer", "Bearer " + revokedToken},
		{"empty_bearer", "Bearer   "},
		{"basic_scheme", "Basic dXNlcjpwYXNz"},
	}
	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			assertAuthFailClosed(f, admin.cookie, tc.authHdr)
		})
	}
}

func assertAuthOverride(f *routerFixture, cookie *http.Cookie, authHdr, wantEmail string, usersStatus int) {
	f.t.Helper()
	r, b := f.getWithAuth("/api/v1/auth/me", cookie, authHdr)
	var me auth.User
	if err := json.Unmarshal(b, &me); err != nil || r.StatusCode != http.StatusOK || me.Email != wantEmail {
		f.t.Fatalf("GET /auth/me = %d %s (err=%v), want %s", r.StatusCode, b, err, wantEmail)
	}
	r, b = f.getWithAuth("/api/v1/users", cookie, authHdr)
	if r.StatusCode != usersStatus {
		f.t.Fatalf("GET /users = %d %s, want %d", r.StatusCode, b, usersStatus)
	}
}

func assertAuthFailClosed(f *routerFixture, cookie *http.Cookie, authHdr string) {
	f.t.Helper()
	for _, path := range []string{"/api/v1/auth/me", "/api/v1/users"} {
		r, b := f.getWithAuth(path, cookie, authHdr)
		if r.StatusCode != http.StatusUnauthorized {
			f.t.Fatalf("GET %s = %d %s, want 401", path, r.StatusCode, b)
		}
	}
	assertAuthStatus(f, cookie, authHdr, false, "")
}

func assertAuthStatus(f *routerFixture, cookie *http.Cookie, authHdr string, wantAuth bool, wantEmail string) {
	f.t.Helper()
	r, b := f.getWithAuth("/api/v1/auth/status", cookie, authHdr)
	var st struct {
		Authenticated bool       `json:"authenticated"`
		User          *auth.User `json:"user"`
	}
	if err := json.Unmarshal(b, &st); err != nil || r.StatusCode != http.StatusOK {
		f.t.Fatalf("GET /auth/status = %d %s (err=%v)", r.StatusCode, b, err)
	}
	if st.Authenticated != wantAuth {
		f.t.Fatalf("GET /auth/status authenticated=%v, want %v: %s", st.Authenticated, wantAuth, b)
	}
	if wantEmail == "" && st.User != nil {
		f.t.Fatalf("GET /auth/status user=%+v, want nil", st.User)
	}
	if wantEmail != "" && (st.User == nil || st.User.Email != wantEmail) {
		f.t.Fatalf("GET /auth/status user=%+v, want %s", st.User, wantEmail)
	}
}

// TestAPIEnrichmentRequeueWakesEnricher proves CSV import attaching a new ISBN
// edition and PATCH setting a new ISBN wake the running enricher well before its
// 30s ticker.
func TestAPIEnrichmentRequeueWakesEnricher(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	var mu sync.Mutex
	var isbnHits []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/isbn/") {
			mu.Lock()
			isbnHits = append(isbnHits, r.URL.Path)
			mu.Unlock()
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"totalItems":0}`))
	}))
	t.Cleanup(upstream.Close)
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	resolver := metadata.NewResolver(metadata.Config{OpenLibraryBase: upstream.URL, GoogleBooksBase: upstream.URL, HTTPClient: upstream.Client()})
	enricher := metadata.NewEnricher(lib, resolver)
	srv := enricherWakes(t, newTestServer(t, Config{Auth: auth.NewStore(conn), Library: lib, Resolver: resolver}), enricher)

	do := func(method, path, contentType, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}
	store := auth.NewStore(conn)
	alex, err := store.SetupAdmin(t.Context(), "alex@example.test", "Alex Reader", "password123")
	if err != nil {
		t.Fatal(err)
	}
	cookie := sessionCookieFor(t, store, alex.ID)
	// Created directly in the store so no wake signal is buffered before Start.
	work, err := lib.CreateWork(t.Context(), alex.ID, library.CreateWorkInput{Title: "Primer", Authors: []string{"Ann Writer"}, ISBN: "9780441172719"})
	if err != nil {
		t.Fatal(err)
	}
	waitForHit := func(path string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			found := slices.Contains(isbnHits, path)
			mu.Unlock()
			if found {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("enricher never looked up %s", path)
	}
	waitComplete := func() {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			got, err := lib.GetWork(t.Context(), alex.ID, work.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.EnrichmentStatus == "complete" {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("work never completed enrichment")
	}
	enricher.RunOnce(t.Context())
	waitForHit("/isbn/9780441172719.json")
	waitComplete()

	csv := "Title,Authors,Contributors,ISBN/UID,Format,Read Status,Date Added,Last Date Read,Dates Read,Read Count,Moods,Pace,Star Rating,Review,Tags,Owned?\n" +
		"Primer,Ann Writer,,9780765326355,,to-read,,,,,,,,,,No\n"
	if rec := do("POST", "/api/v1/import/storygraph", "text/csv", csv, cookie); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"works_updated":1`) {
		t.Fatalf("import = %d: %s", rec.Code, rec.Body.String())
	}
	waitForHit("/isbn/9780765326355.json")
	waitComplete()

	if rec := do("PATCH", "/api/v1/works/"+work.ID, "application/json", `{"isbn":"9780316769488"}`, cookie); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"enrichment_status":"pending"`) {
		t.Fatalf("patch = %d: %s", rec.Code, rec.Body.String())
	}
	// The PATCH edits the oldest edition of the now multi-edition work.
	waitForHit("/isbn/9780316769488.json")
	waitComplete()
}

func TestAPIUnownedTBRFilter(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	workC := f.createWork(map[string]any{"title": "Unowned Wish", "authors": []string{"Anon"}, "status": "tbr"})
	if res, body := f.restAs(f.adminKey, "PUT", "/api/v1/works/"+f.workB+"/user-state", map[string]any{"status": "tbr"}); res.StatusCode != http.StatusOK {
		t.Fatalf("admin tbr workB = %d: %s", res.StatusCode, body)
	}
	f.reveal(f.workB)
	if res, body := f.restAs(f.memberKey, "PUT", "/api/v1/works/"+f.workB+"/user-state", map[string]any{"status": "tbr"}); res.StatusCode != http.StatusOK {
		t.Fatalf("member tbr workB = %d: %s", res.StatusCode, body)
	}

	filtered := func(key string) (ids []string, total int) {
		t.Helper()
		res, body := f.restAs(key, "GET", "/api/v1/works?filter=unowned_tbr", nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("list unowned_tbr = %d: %s", res.StatusCode, body)
		}
		var out struct {
			Works []library.WorkSummary `json:"works"`
			Total int                   `json:"total"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("decode list: %v: %s", err, body)
		}
		for _, w := range out.Works {
			ids = append(ids, w.ID)
		}
		return ids, out.Total
	}
	stats := func(key string) int {
		t.Helper()
		res, body := f.restAs(key, "GET", "/api/v1/stats", nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("stats = %d: %s", res.StatusCode, body)
		}
		var out library.StatsResponse
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("decode stats: %v: %s", err, body)
		}
		return out.Summary.UnownedTBR
	}

	// workA is owned by the household, so only the unowned tbr works count.
	ids, total := filtered(f.adminKey)
	want := []string{f.workB, workC}
	slices.Sort(ids)
	slices.Sort(want)
	if !slices.Equal(ids, want) || total != 2 || stats(f.adminKey) != total {
		t.Fatalf("admin unowned_tbr ids=%v total=%d stats=%d", ids, total, stats(f.adminKey))
	}
	if ids, total := filtered(f.memberKey); !slices.Equal(ids, []string{f.workB}) || total != 1 || stats(f.memberKey) != total {
		t.Fatalf("member unowned_tbr ids=%v total=%d", ids, total)
	}
}

func TestAPIComposableFilters(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	// Seed additional works: workA is owned (admin tbr, member missing row), workB is unowned (admin read, member missing row/hidden).
	ownedRead := f.createWork(map[string]any{"title": "Owned Read", "authors": []string{"Alpha"}, "owned": true, "format": "paperback", "status": "read"})
	wish := f.createWork(map[string]any{"title": "Wish Book", "authors": []string{"Beta"}, "status": "tbr"})
	audioOwned := f.createWork(map[string]any{"title": "Audio Book", "authors": []string{"Gamma"}, "owned": true, "format": "audiobook", "status": "reading"})
	// Admin queues wish (1) then workA (2).
	for _, entry := range []map[string]any{{"work_id": wish, "position": 1}, {"work_id": f.workA, "position": 2}} {
		if res, body := f.restAs(f.adminKey, "POST", "/api/v1/up-next", entry); res.StatusCode != http.StatusOK {
			t.Fatalf("queue %v = %d: %s", entry, res.StatusCode, body)
		}
	}
	f.reveal(f.workB)
	// Member tracks workB as tbr so member has a visible unowned wish distinct from admin's hidden wish.
	if res, body := f.restAs(f.memberKey, "PUT", "/api/v1/works/"+f.workB+"/user-state", map[string]any{"status": "tbr"}); res.StatusCode != http.StatusOK {
		t.Fatalf("member tbr = %d: %s", res.StatusCode, body)
	}

	get := func(key string, q url.Values) (ids []string, total int) {
		t.Helper()
		path := "/api/v1/works"
		if enc := q.Encode(); enc != "" {
			path += "?" + enc
		}
		res, body := f.restAs(key, "GET", path, nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", path, res.StatusCode, body)
		}
		var out searchOut
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		for _, w := range out.Works {
			ids = append(ids, w.ID)
		}
		return ids, out.Total
	}

	// Cross-axis, legacy equivalence, queue order, format intersection, and privacy.
	for _, tc := range []struct {
		name string
		key  string
		q    url.Values
		want []string
	}{
		{"admin_owned_read", f.adminKey, url.Values{"ownership": {"owned"}, "reading_state": {"read"}}, []string{ownedRead}},
		{"admin_owned_tbr", f.adminKey, url.Values{"ownership": {"owned"}, "reading_state": {"tbr"}}, []string{f.workA}},
		{"admin_wishlist", f.adminKey, url.Values{"ownership": {"not_owned"}, "reading_state": {"tbr"}}, []string{wish}},
		{"admin_legacy_unowned_tbr", f.adminKey, url.Values{"filter": {"unowned_tbr"}}, []string{wish}},
		{"admin_legacy_owned_unread", f.adminKey, url.Values{"filter": {"owned_unread"}}, []string{f.workA}},
		{"admin_owned_unread", f.adminKey, url.Values{"ownership": {"owned"}, "reading_state": {"unread"}}, []string{f.workA}},
		{"admin_filter_all_with_axis", f.adminKey, url.Values{"filter": {"all"}, "ownership": {"owned"}, "reading_state": {"reading"}}, []string{audioOwned}},
		{"admin_up_next_order", f.adminKey, url.Values{"reading_state": {"up_next"}}, []string{wish, f.workA}},
		{"admin_owned_up_next", f.adminKey, url.Values{"ownership": {"owned"}, "reading_state": {"up_next"}}, []string{f.workA}},
		{"admin_not_owned_physical_empty", f.adminKey, url.Values{"ownership": {"not_owned"}, "format": {"physical"}}, []string{}},
		{"admin_not_owned_audiobook_empty", f.adminKey, url.Values{"ownership": {"not_owned"}, "format": {"audiobook"}}, []string{}},
		{"member_not_owned_hides_admin_wish", f.memberKey, url.Values{"ownership": {"not_owned"}}, []string{f.workB}},
		{"member_wishlist", f.memberKey, url.Values{"ownership": {"not_owned"}, "reading_state": {"tbr"}}, []string{f.workB}},
		{"member_owned_unread_excludes_other_owners", f.memberKey, url.Values{"ownership": {"owned"}, "reading_state": {"unread"}, "sort": {"title"}}, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, total := get(tc.key, tc.q)
			if tc.name == "member_owned_unread_excludes_other_owners" {
				slices.Sort(got)
				slices.Sort(tc.want)
			}
			if total != len(tc.want) || !slices.Equal(got, tc.want) {
				t.Fatalf("got %v total=%d; want %v total=%d", got, total, tc.want, len(tc.want))
			}
		})
	}

	// Member adds two owned works without changing the admin’s copies.
	for _, id := range []string{audioOwned, ownedRead} {
		if res, body := f.restAs(f.memberKey, "POST", "/api/v1/works/"+id+"/copies", map[string]any{"format": "ebook"}); res.StatusCode != http.StatusCreated {
			t.Fatalf("member acquisition %d %s", res.StatusCode, body)
		}
	}
	// Pagination total matches full filtered set.
	if page, total := get(f.memberKey, url.Values{"ownership": {"owned"}, "reading_state": {"unread"}, "sort": {"title"}, "limit": {"1"}, "offset": {"1"}}); total != 2 || len(page) != 1 {
		t.Fatalf("paginated member owned+unread: page=%v total=%d", page, total)
	}

	// Invalid values and mixing non-default legacy filter with non-default new axes fail with 400.
	for _, bad := range []url.Values{
		{"ownership": {"borrowed"}},
		{"ownership": {"   "}},
		{"reading_state": {"someday"}},
		{"reading_state": {"   "}},
		{"filter": {"invalid"}},
		{"filter": {"tbr"}, "ownership": {"not_owned"}},
		{"filter": {"owned_unread"}, "reading_state": {"unread"}},
		{"filter": {"owned"}, "reading_state": {"read"}},
	} {
		res, body := f.restAs(f.adminKey, "GET", "/api/v1/works?"+bad.Encode(), nil)
		if res.StatusCode != http.StatusBadRequest {
			t.Fatalf("GET ?%s = %d %s; want 400", bad.Encode(), res.StatusCode, body)
		}
	}

	// Stats snapshots match exact axis totals independent of year.
	for _, year := range []string{"2026", "2019"} {
		res, body := f.restAs(f.adminKey, "GET", "/api/v1/stats?year="+year, nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("stats %s = %d: %s", year, res.StatusCode, body)
		}
		var st library.StatsResponse
		if err := json.Unmarshal(body, &st); err != nil {
			t.Fatal(err)
		}
		_, ownedTot := get(f.adminKey, url.Values{"ownership": {"owned"}})
		_, tbrTot := get(f.adminKey, url.Values{"reading_state": {"tbr"}})
		_, wishTot := get(f.adminKey, url.Values{"ownership": {"not_owned"}, "reading_state": {"tbr"}})
		_, ownedUnreadTot := get(f.adminKey, url.Values{"ownership": {"owned"}, "reading_state": {"unread"}})
		if st.Summary.OwnedWorks != ownedTot || st.Summary.TBRCount != tbrTot || st.Summary.UnownedTBR != wishTot || st.Summary.OwnedUnread != ownedUnreadTot {
			t.Fatalf("year %s stats (%d,%d,%d,%d) != filter totals (%d,%d,%d,%d)",
				year,
				st.Summary.OwnedWorks, st.Summary.TBRCount, st.Summary.UnownedTBR, st.Summary.OwnedUnread,
				ownedTot, tbrTot, wishTot, ownedUnreadTot)
		}
	}
}

// TestAPICredentialLookupErrorsSurface proves only a missing, unknown, or expired
// credential is treated as logged out; a failing credential lookup is a 5xx on
// both /auth/status and protected routes.
func TestAPICredentialLookupErrorsSurface(t *testing.T) {
	t.Parallel()
	f := newRouterFixture(t, nil)
	call := func(ctx context.Context, method, path, body string, cookie *http.Cookie, authHdr string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if authHdr != "" {
			req.Header.Set("Authorization", authHdr)
		}
		rec := httptest.NewRecorder()
		f.router.ServeHTTP(rec, req)
		return rec
	}
	bg := context.Background()
	setupRec := call(bg, "POST", "/api/v1/auth/setup",
		`{"email":"alex@example.test","display_name":"Alex Reader","password":"password123"}`, nil, "")
	if setupRec.Code != http.StatusCreated {
		t.Fatalf("setup = %d: %s", setupRec.Code, setupRec.Body.String())
	}
	cookie := setupRec.Result().Cookies()[0]
	famDB := f.familyDB(cookie)
	famID, _ := auth.SessionFamilyID(cookie.Value)
	// Well-formed credentials route into the family, so only its store can reject them.
	unknownKey := apiKeyPrefix + famID + "_" + forgedSecret(24)
	unknownCookie := &http.Cookie{Name: auth.SessionCookieName, Value: "f." + famID + "." + forgedSecret(32)}
	login := func() *http.Cookie {
		t.Helper()
		rec := call(bg, "POST", "/api/v1/auth/login", `{"email":"alex@example.test","password":"password123"}`, nil, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("login = %d: %s", rec.Code, rec.Body.String())
		}
		return rec.Result().Cookies()[0]
	}
	authenticated := func(rec *httptest.ResponseRecorder) bool {
		t.Helper()
		var st struct {
			Authenticated bool `json:"authenticated"`
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /auth/status = %d: %s", rec.Code, rec.Body.String())
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
			t.Fatalf("decode status: %v", err)
		}
		return st.Authenticated
	}
	assertLoggedOut := func(name string, cookie *http.Cookie, authHdr string) {
		t.Helper()
		if authenticated(call(bg, "GET", "/api/v1/auth/status", "", cookie, authHdr)) {
			t.Fatalf("%s: /auth/status authenticated=true, want false", name)
		}
		if rec := call(bg, "GET", "/api/v1/auth/me", "", cookie, authHdr); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: GET /auth/me = %d, want 401: %s", name, rec.Code, rec.Body.String())
		}
	}

	if !authenticated(call(bg, "GET", "/api/v1/auth/status", "", cookie, "")) {
		t.Fatalf("valid session: /auth/status authenticated=false")
	}
	assertLoggedOut("missing", nil, "")
	assertLoggedOut("malformed_cookie", &http.Cookie{Name: auth.SessionCookieName, Value: "bogus"}, "")
	assertLoggedOut("malformed_bearer", nil, "Bearer onshelf_unknown")
	assertLoggedOut("unknown_cookie", unknownCookie, "")
	assertLoggedOut("unknown_bearer", nil, "Bearer "+unknownKey)
	if _, err := famDB.Exec(`UPDATE sessions SET expires_at = 0`); err != nil {
		t.Fatalf("expire sessions: %v", err)
	}
	assertLoggedOut("expired_cookie", cookie, "")

	// A cancelled request context fails the credential lookup, not a logout.
	cookie = login()
	cancelled, cancel := context.WithCancel(bg)
	cancel()
	for _, path := range []string{"/api/v1/auth/status", "/api/v1/auth/me"} {
		if rec := call(cancelled, "GET", path, "", cookie, ""); rec.Code != http.StatusInternalServerError {
			t.Fatalf("cancelled GET %s = %d, want 500: %s", path, rec.Code, rec.Body.String())
		}
	}

	// Seed a real API key and work so the MCP check uses a valid request.
	session := reqAuth{cookie: cookie}
	var work struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(f.want(http.StatusCreated, "POST", "/api/v1/works", session, map[string]any{"title": "Credential Side Effect", "authors": []string{"Test Author"}}), &work); err != nil {
		t.Fatalf("decode work: %v", err)
	}
	mcpKey := f.apiKey(session)
	alex := f.me(session)
	mcpCall := func(status string) *httptest.ResponseRecorder {
		t.Helper()
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"set_reading_status","arguments":{"work_id":%q,"status":%q}}}`, work.ID, status)
		req := httptest.NewRequest("POST", "/api/v1/mcp", strings.NewReader(body)).WithContext(bg)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer "+mcpKey)
		rec := httptest.NewRecorder()
		f.router.ServeHTTP(rec, req)
		return rec
	}
	readingStatus := func() string {
		t.Helper()
		var st string
		if err := famDB.QueryRow(`SELECT status FROM user_books WHERE user_id = ? AND work_id = ?`, alex.ID, work.ID).Scan(&st); err != nil {
			t.Fatalf("read user_books status: %v", err)
		}
		return st
	}
	if rec := mcpCall("reading"); rec.Code != http.StatusOK {
		t.Fatalf("MCP tools/call before break = %d: %s", rec.Code, rec.Body.String())
	}

	// Break the credential tables while the user table still answers UserCount.
	for _, q := range []string{`DROP TABLE sessions`, `DROP TABLE api_keys`} {
		if _, err := famDB.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for _, c := range []struct {
		name    string
		cookie  *http.Cookie
		authHdr string
	}{
		{"session_cookie", cookie, ""},
		{"api_key_bearer", nil, "Bearer " + unknownKey},
	} {
		for _, path := range []string{"/api/v1/auth/status", "/api/v1/auth/me", "/api/v1/users"} {
			rec := call(bg, "GET", path, "", c.cookie, c.authHdr)
			var body map[string]string
			if rec.Code != http.StatusInternalServerError || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body["error"] == "" {
				t.Fatalf("%s GET %s = %d %s, want 500 JSON error", c.name, path, rec.Code, rec.Body.String())
			}
		}
	}
	// A lookup failure must not be reported as a bad key, and must not run the tool.
	mcpRec := mcpCall("read")
	var mcpBody map[string]string
	if mcpRec.Code != http.StatusInternalServerError || json.Unmarshal(mcpRec.Body.Bytes(), &mcpBody) != nil || mcpBody["error"] == "" {
		t.Fatalf("MCP tools/call with broken store = %d %s, want 500 JSON error", mcpRec.Code, mcpRec.Body.String())
	}
	if h := mcpRec.Header().Get("WWW-Authenticate"); h != "" {
		t.Fatalf("MCP broken store set WWW-Authenticate=%q, want none", h)
	}
	if st := readingStatus(); st != "reading" {
		t.Fatalf("MCP tool ran with broken store: status = %s, want reading", st)
	}

	if rec := call(bg, "GET", "/api/v1/auth/me", "", nil, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no credentials with broken store: GET /auth/me = %d, want 401", rec.Code)
	}
}

func TestAPIUpdateWorkVisibilityAndISBNConflict(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)

	// Member PATCHing admin's wishlist-only workB returns 404 without modifying workB.
	res, body := f.send("PATCH", "/api/v1/works/"+f.workB, actor{key: f.memberKey}, map[string]any{
		"title": "Hijacked Kindred",
		"isbn":  "9780316769488",
	})
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("member PATCH hidden workB = %d: %s", res.StatusCode, body)
	}
	workBAfter := f.restWork(f.adminKey, f.workB)
	if workBAfter.Title != "Kindred" || len(workBAfter.MetadataOverrides) != 0 ||
		len(workBAfter.Editions) != 1 || workBAfter.Editions[0].ISBN13 != "9780807083697" {
		t.Fatalf("workB mutated after 404 PATCH: %+v editions=%+v", workBAfter, workBAfter.Editions)
	}

	// Admin PATCHing workA with workB's ISBN returns 409 naming the ISBN and leaves both unchanged.
	res, body = f.send("PATCH", "/api/v1/works/"+f.workA, actor{key: f.adminKey}, map[string]any{
		"title": "Renamed A",
		"isbn":  "9780807083697",
	})
	var errResp struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &errResp); err != nil {
		t.Fatalf("decode 409 error body: %v: %s", err, body)
	}
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("PATCH workA duplicate ISBN = %d, want 409: %s", res.StatusCode, body)
	}
	if !strings.Contains(errResp.Error, "9780807083697") || strings.Contains(errResp.Error, "UNIQUE constraint") {
		t.Fatalf("409 message = %q, want clear message naming 9780807083697", errResp.Error)
	}
	workAAfter := f.restWork(f.adminKey, f.workA)
	if workAAfter.Title != "The Left Hand of Darkness" || len(workAAfter.MetadataOverrides) != 0 ||
		len(workAAfter.Editions) != 1 || workAAfter.Editions[0].ISBN13 != "9780441478125" {
		t.Fatalf("workA mutated after 409 PATCH: %+v editions=%+v", workAAfter, workAAfter.Editions)
	}
	workBAfter = f.restWork(f.adminKey, f.workB)
	if workBAfter.Title != "Kindred" || len(workBAfter.MetadataOverrides) != 0 ||
		len(workBAfter.Editions) != 1 || workBAfter.Editions[0].ISBN13 != "9780807083697" {
		t.Fatalf("workB mutated after 409 PATCH: %+v editions=%+v", workBAfter, workBAfter.Editions)
	}

	// Inserting an edition on an editionless work with an existing ISBN also returns 409.
	bareID := f.createWork(map[string]any{"title": "Bare Book", "owned": true})
	res, body = f.send("PATCH", "/api/v1/works/"+bareID, actor{key: f.adminKey}, map[string]any{
		"title": "Bare Renamed",
		"isbn":  "9780807083697",
	})
	if res.StatusCode != http.StatusConflict || !strings.Contains(string(body), "9780807083697") {
		t.Fatalf("PATCH bare duplicate ISBN = %d, want 409 naming 9780807083697: %s", res.StatusCode, body)
	}
	bareAfter := f.restWork(f.adminKey, bareID)
	if bareAfter.Title != "Bare Book" || len(bareAfter.Editions) != 0 || len(bareAfter.MetadataOverrides) != 0 {
		t.Fatalf("bare mutated after 409 PATCH: %+v editions=%+v", bareAfter, bareAfter.Editions)
	}
}

func TestAPIStructuredFilters(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	printID, audio := f.seedStructuredWorks()
	get := func(q string) (int, searchOut) {
		t.Helper()
		res, body := f.restAs(f.adminKey, "GET", "/api/v1/works?"+q, nil)
		var out searchOut
		if res.StatusCode == http.StatusOK {
			if err := json.Unmarshal(body, &out); err != nil {
				t.Fatalf("decode %s: %v", q, err)
			}
		}
		return res.StatusCode, out
	}
	for q, want := range map[string]string{
		"genre=nope&genre=FANTASY":                              printID,
		"tag=space&tag=Comfort":                                 printID,
		"tag=comfort&length=short&sort=title":                   printID,
		"title=PRINT&author=leckie&min_pages=120":               printID,
		"min_rating=4.5&max_rating=5&rated=true":                printID,
		"length=long&format=audiobook&max_duration_minutes=900": audio,
		"rated=false&length=long":                               audio,
	} {
		status, out := get(q)
		if status != http.StatusOK || out.Total != 1 || len(out.Works) != 1 || out.Works[0].ID != want {
			t.Errorf("GET ?%s = %d %+v, want only %s", q, status, out, want)
		}
	}
	_, out := get("tag=space&tag=missing")
	if out.Total != 0 {
		t.Fatalf("AND tags matched %+v", out)
	}
	_, out = get("genre=fantasy")
	if w := out.Works; len(w) != 1 || w[0].PageCount == nil || *w[0].PageCount != 120 || w[0].DurationSeconds != nil {
		t.Fatalf("printID summary lengths = %+v", w)
	}
	for _, q := range []string{
		"length=epic", "min_pages=1.5", "min_pages=-1", "max_duration_minutes=abc", "min_pages=5&max_pages=1",
		"min_rating=abc", "min_rating=3.1", "max_rating=5.25", "rated=yes", "rated=false&min_rating=3",
	} {
		if status, _ := get(q); status != http.StatusBadRequest {
			t.Errorf("GET ?%s = %d, want 400", q, status)
		}
	}
}

func TestAPIWorksPaginationValidation(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	for _, title := range []string{"Page One", "Page Two", "Page Three"} {
		f.createWork(map[string]any{"title": title, "authors": []string{"Pager"}, "owned": true})
	}
	list := func(q string) (int, searchOut) {
		t.Helper()
		res, body := f.restAs(f.adminKey, "GET", "/api/v1/works?"+q, nil)
		var out searchOut
		if res.StatusCode == http.StatusOK {
			if err := json.Unmarshal(body, &out); err != nil {
				t.Fatalf("decode %s: %v", q, err)
			}
		}
		return res.StatusCode, out
	}
	for _, q := range []string{"offset=next", "limit=abc", "limit=1.5&offset=0", "offset=2x"} {
		if status, _ := list(q); status != http.StatusBadRequest {
			t.Errorf("GET ?%s = %d, want 400", q, status)
		}
	}
	_, all := list("sort=title")
	if all.Total != len(all.Works) || all.Total < 2 {
		t.Fatalf("full list total=%d works=%d, want at least two matching works", all.Total, len(all.Works))
	}
	for _, q := range []string{"", "limit=&offset="} {
		if status, out := list(q); status != http.StatusOK || out.Total != all.Total {
			t.Errorf("GET ?%s = %d total=%d, want 200 total %d", q, status, out.Total, all.Total)
		}
	}
	status, page := list("sort=title&limit=1&offset=1")
	if status != http.StatusOK || page.Total != all.Total || len(page.Works) != 1 || page.Works[0].ID != all.Works[1].ID {
		t.Fatalf("offset=1 page = %d %+v, want second work %s", status, page, all.Works[1].ID)
	}
}

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	read, write time.Time
}

func (d *deadlineRecorder) SetReadDeadline(t time.Time) error  { d.read = t; return nil }
func (d *deadlineRecorder) SetWriteDeadline(t time.Time) error { d.write = t; return nil }

func TestLongRoutesExtendDeadlines(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	srv := newTestServer(t, Config{
		Auth:     auth.NewStore(conn),
		Library:  library.NewStore(conn, filepath.Join(dir, "covers")),
		Resolver: metadata.NewResolver(metadata.Config{Disabled: true}),
	})
	cases := []struct {
		method, path string
		long         bool
	}{
		{"POST", "/api/v1/import/storygraph", true},
		{"POST", "/api/v1/import/isbns", true},
		{"GET", "/api/v1/export/json", true},
		{"POST", "/api/v1/audiobookshelf/sync", true},
		{"POST", "/api/v1/impression-extractions/backfill", true},
		{"POST", "/api/v1/works/tags/backfill", true},
		{"POST", "/api/v1/mcp", true},
		{"GET", "/api/v1/works", false},
		{"POST", "/api/v1/discover/refresh", false},
		{"POST", "/api/v1/works/1/enrich", false},
	}
	for _, c := range cases {
		rec := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		srv.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, nil))
		if got := !rec.read.IsZero() && !rec.write.IsZero(); got != c.long {
			t.Errorf("%s %s: extended=%v, want %v", c.method, c.path, got, c.long)
		}
		if c.long && time.Until(rec.write) < 120*time.Second {
			t.Errorf("%s %s: write deadline %v not beyond default", c.method, c.path, time.Until(rec.write))
		}
	}
}

// enricherWakes drives enricher.RunOnce for the test on every request-context
// wake, mirroring the tenant coordinator.
func enricherWakes(t *testing.T, h http.Handler, enricher *metadata.Enricher) http.Handler {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	wake := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-wake:
				enricher.RunOnce(ctx)
			}
		}
	}()
	t.Cleanup(func() { cancel(); <-done })
	bind := func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(WithWorkerWake(r.Context(), bind)))
	})
}
