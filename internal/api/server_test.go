package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/metadata"
)

func TestAPIRoundTrip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	srv := NewServer(Config{
		Auth:     auth.NewStore(conn),
		Library:  library.NewStore(conn, filepath.Join(dir, "covers")),
		Resolver: metadata.NewResolver(metadata.Config{Disabled: true}),
	})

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
		srv.ServeHTTP(rec, req)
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
		"email":        "jamie@example.test",
		"display_name": "Jamie",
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
	srv.ServeHTTP(keyRec, keyReq)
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
	f.tagWork(f.adminKey, f.workA, "jamiepick")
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
		{f.adminKey, "jamie", f.workA},
		{f.adminKey, "guin+jamiepick", f.workA},
		{f.adminKey, "samshelf", ""},
		{f.memberKey, "samsh", f.workA},
		{f.memberKey, "jamiepick", ""},
		{f.memberKey, "kindred", ""},
	} {
		if got := list(tc.key, tc.q); got != tc.want {
			t.Fatalf("list %q = %q, want %q", tc.q, got, tc.want)
		}
	}
	if c := check(f.memberKey, "jamiepick"); c.Work != nil || c.Verdict != "not_in_library" {
		t.Fatalf("member check saw admin tag: %+v", c)
	}
	if c := check(f.adminKey, "jamiepick"); c.Work == nil || c.Work.ID != f.workA {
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
	if res, body := f.restAs(f.memberKey, "GET", "/api/v1/works/"+f.workA, nil); res.StatusCode != http.StatusOK || strings.Contains(string(body), "household_activity") {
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
	if len(genresOut.Genres) != 2 || strings.Contains(string(body), "Historical Fiction") {
		t.Fatalf("member saw unexpected genres: %s", body)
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
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	srv := NewServer(Config{
		Auth:     auth.NewStore(conn),
		Library:  library.NewStore(conn, filepath.Join(dir, "covers")),
		Resolver: metadata.NewResolver(metadata.Config{Disabled: true}),
	})
	creds := map[string]string{"email": "jamie@example.test", "password": "password123"}
	do := func(path string, body any, cookie *http.Cookie) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		_ = json.NewEncoder(&buf).Encode(body)
		req := httptest.NewRequest("POST", path, &buf)
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	setupRec := do("/api/v1/auth/setup", map[string]string{
		"email": creds["email"], "display_name": "Jamie", "password": creds["password"],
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

	// Fresh session, then force DeleteSession to fail by closing the DB.
	loginRec := do("/api/v1/auth/login", creds, nil)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login = %d: %s", loginRec.Code, loginRec.Body.String())
	}
	cookie := loginRec.Result().Cookies()[0]
	if err := conn.Close(); err != nil {
		t.Fatalf("close db: %v", err)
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
	res, body := f.rest("POST", "/api/v1/auth/login", nil, map[string]string{"email": "sam@example.test", "password": "password123"})
	if res.StatusCode != http.StatusOK {
		f.t.Fatalf("member login = %d: %s", res.StatusCode, body)
	}
	return res.Cookies()[0]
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

	// API key owned by admin.
	res, body = f.send("POST", "/api/v1/api-keys", admin, map[string]string{"name": "laptop"})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("admin create key = %d: %s", res.StatusCode, body)
	}
	var created struct {
		APIKey struct {
			ID string `json:"id"`
		} `json:"api_key"`
		Token string `json:"token"`
	}
	_ = json.Unmarshal(body, &created)

	res, body = f.send("DELETE", "/api/v1/api-keys/"+created.APIKey.ID, member, nil)
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("member DELETE admin key = %d: %s", res.StatusCode, body)
	}

	res, body = f.send("GET", "/api/v1/api-keys", admin, nil)
	if res.StatusCode != http.StatusOK || !strings.Contains(string(body), created.APIKey.ID) {
		t.Fatalf("admin key missing from list = %d: %s", res.StatusCode, body)
	}
	res, body = f.send("GET", "/api/v1/auth/me", actor{key: created.Token}, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("admin key no longer authenticates = %d: %s", res.StatusCode, body)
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
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	hs := httptest.NewServer(NewServer(Config{
		Auth:     auth.NewStore(conn),
		Library:  library.NewStore(conn, filepath.Join(dir, "covers")),
		Resolver: metadata.NewResolver(metadata.Config{Disabled: true}),
	}))
	t.Cleanup(hs.Close)

	const workers = 8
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
			outcomes[idx] = postSetup(hs.URL, addr, start)
		}(i, email)
	}
	close(start)
	wg.Wait()

	assertSingleSetup(t, outcomes, workers)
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

func (f *mcpFixture) getWithAuth(path string, cookie *http.Cookie, authHdr string) (*http.Response, []byte) {
	f.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, f.url+path, nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if authHdr != "" {
		req.Header.Set("Authorization", authHdr)
	}
	return f.do(req)
}

func (f *mcpFixture) createRevokedAdminKey() string {
	f.t.Helper()
	res, body := f.rest("POST", "/api/v1/api-keys", f.adminCookie, map[string]string{"name": "revoked"})
	if res.StatusCode != http.StatusCreated {
		f.t.Fatalf("create revoked key = %d: %s", res.StatusCode, body)
	}
	var created struct {
		APIKey struct {
			ID string `json:"id"`
		} `json:"api_key"`
		Token string `json:"token"`
	}
	_ = json.Unmarshal(body, &created)
	if res, body = f.rest("DELETE", "/api/v1/api-keys/"+created.APIKey.ID, f.adminCookie, nil); res.StatusCode != http.StatusNoContent {
		f.t.Fatalf("revoke key = %d: %s", res.StatusCode, body)
	}
	return created.Token
}

func TestAPIAuthPrecedence(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t)
	memberCookie := f.memberCookie()
	revokedToken := f.createRevokedAdminKey()

	overrideCases := []struct {
		name        string
		cookie      *http.Cookie
		authHdr     string
		wantEmail   string
		usersStatus int
	}{
		{"admin_cookie_member_bearer", f.adminCookie, "Bearer " + f.memberKey, "sam@example.test", http.StatusForbidden},
		{"admin_cookie_member_lower_bearer", f.adminCookie, "bearer " + f.memberKey, "sam@example.test", http.StatusForbidden},
		{"member_cookie_admin_bearer", memberCookie, "Bearer " + f.adminKey, "jamie@example.test", http.StatusOK},
		{"member_cookie_admin_lower_bearer", memberCookie, "bearer " + f.adminKey, "jamie@example.test", http.StatusOK},
		{"admin_cookie_whitespace_fallback", f.adminCookie, "   \t  ", "jamie@example.test", http.StatusOK},
	}
	for _, tc := range overrideCases {
		t.Run(tc.name, func(t *testing.T) {
			assertAuthOverride(f, tc.cookie, tc.authHdr, tc.wantEmail, tc.usersStatus)
		})
	}
	assertAuthStatus(f, f.adminCookie, "   \t  ", true, "jamie@example.test")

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
			assertAuthFailClosed(f, f.adminCookie, tc.authHdr)
		})
	}
}

func assertAuthOverride(f *mcpFixture, cookie *http.Cookie, authHdr, wantEmail string, usersStatus int) {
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

func assertAuthFailClosed(f *mcpFixture, cookie *http.Cookie, authHdr string) {
	f.t.Helper()
	for _, path := range []string{"/api/v1/auth/me", "/api/v1/users"} {
		r, b := f.getWithAuth(path, cookie, authHdr)
		if r.StatusCode != http.StatusUnauthorized {
			f.t.Fatalf("GET %s = %d %s, want 401", path, r.StatusCode, b)
		}
	}
	assertAuthStatus(f, cookie, authHdr, false, "")
}

func assertAuthStatus(f *mcpFixture, cookie *http.Cookie, authHdr string, wantAuth bool, wantEmail string) {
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
