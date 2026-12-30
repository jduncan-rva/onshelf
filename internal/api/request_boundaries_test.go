package api

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRESTCrossOriginProtection(t *testing.T) {
	t.Parallel()
	f := newRouterFixture(t, nil)
	// Bootstrap admin + API key + work using headerless CLI-style requests.
	admin := f.signIn("/api/v1/auth/setup", "jamie@example.test", "password123", "Jamie")
	sessionCookie := admin.cookie
	apiKey := f.apiKey(admin)
	workID := seedBoundaryWork(f, admin)

	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	fw, err := mw.CreateFormFile("file", "books.csv")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte("Title,Authors,Format,Read Status,Owned?\nTest,Author,paperback,to-read,Yes\n"))
	_ = mw.Close()
	mpContentType := mw.FormDataContentType()

	send := func(method, path, host, contentType, body string, cookie *http.Cookie, bearer string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "https://"+host+path, strings.NewReader(body))
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		f.router.ServeHTTP(rec, req)
		return rec
	}

	const appHost = "books.example.test"
	crossOriginHeaders := []map[string]string{
		{"Origin": "https://evil.example"},
		{"Origin": "https://sibling.example.test"},
		{"Origin": "https://books.example.test:8443"},
		{"Origin": "null"},
		{"Sec-Fetch-Site": "cross-site"},
		{"Sec-Fetch-Site": "same-site"},
	}
	blockedTargets := []struct {
		name, method, path, ct, body string
	}{
		{"text/plain login", "POST", "/api/v1/auth/login", "text/plain", `{"email":"jamie@example.test","password":"password123"}`},
		{"multipart import", "POST", "/api/v1/import/storygraph", mpContentType, mpBuf.String()},
		{"empty-body logout", "POST", "/api/v1/auth/logout", "", ""},
		{"empty-body enrich", "POST", "/api/v1/works/" + workID + "/enrich", "", ""},
		{"json create work", "POST", "/api/v1/works", "application/json", `{"title":"Blocked"}`},
		{"json password", "PUT", "/api/v1/auth/password", "application/json", `{"current_password":"password123","new_password":"password456"}`},
		{"delete api key", "DELETE", "/api/v1/api-keys/nonexistent", "", ""},
		{"mcp post", "POST", "/api/v1/mcp", "application/json", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`},
	}
	for _, target := range blockedTargets {
		for _, hdr := range crossOriginHeaders {
			rec := send(target.method, target.path, appHost, target.ct, target.body, sessionCookie, "", hdr)
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s with %v = %d, want 403: %s", target.name, hdr, rec.Code, rec.Body.String())
			}
		}
	}

	// Same-origin SPA requests succeed.
	sameOrigin := map[string]string{"Origin": "https://" + appHost, "Sec-Fetch-Site": "same-origin"}
	if rec := send("POST", "/api/v1/works", appHost, "application/json; charset=utf-8", `{"title":"Same Origin"}`, sessionCookie, "", sameOrigin); rec.Code != http.StatusCreated {
		t.Fatalf("same-origin create work = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := send("POST", "/api/v1/import/storygraph", appHost, mpContentType, mpBuf.String(), sessionCookie, "", sameOrigin); rec.Code != http.StatusOK {
		t.Fatalf("same-origin multipart import = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := send("POST", "/api/v1/import/isbns?format=paperback", appHost, "text/plain", "9780441478125\n", sessionCookie, "", sameOrigin); rec.Code != http.StatusOK {
		t.Fatalf("same-origin text/plain ISBN import = %d: %s", rec.Code, rec.Body.String())
	}

	// GET /api/v1/auth/sso/callback is never blocked by CSRF protection.
	cbRec := send("GET", "/api/v1/auth/sso/callback?code=abc&state=xyz", appHost, "", "", nil, "", map[string]string{
		"Origin": "https://idp.example.test", "Sec-Fetch-Site": "cross-site",
	})
	if cbRec.Code == http.StatusForbidden {
		t.Fatalf("SSO callback was blocked with 403: %s", cbRec.Body.String())
	}

	// Bearer/CLI requests without Origin/Sec-Fetch-Site succeed on library and MCP routes.
	if rec := send("POST", "/api/v1/works", appHost, "application/json", `{"title":"CLI Book"}`, nil, apiKey, nil); rec.Code != http.StatusCreated {
		t.Fatalf("CLI create work = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := send("POST", "/api/v1/mcp", appHost, "application/json", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, nil, apiKey, map[string]string{
		"Accept": "application/json, text/event-stream",
	}); rec.Code != http.StatusOK {
		t.Fatalf("CLI MCP tools/list = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestRESTRequiresJSONContentType(t *testing.T) {
	t.Parallel()
	f := newRouterFixture(t, nil)
	admin := f.signIn("/api/v1/auth/setup", "jamie@example.test", "password123", "Jamie")
	sessionCookie := admin.cookie
	workID := seedBoundaryWork(f, admin)

	do := func(method, path, ct, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		req.AddCookie(sessionCookie)
		rec := httptest.NewRecorder()
		f.router.ServeHTTP(rec, req)
		return rec
	}

	badCTs := []string{"", "text/plain", "application/x-www-form-urlencoded", "multipart/form-data; boundary=abc", "application/json; bad"}
	endpoints := []struct {
		method, path, body string
		wantStatus         int
	}{
		{"POST", "/api/v1/auth/login", `{"email":"jamie@example.test","password":"password123"}`, http.StatusUnsupportedMediaType},
		{"PUT", "/api/v1/auth/password", `{"current_password":"password123","new_password":"password456"}`, http.StatusUnsupportedMediaType},
		{"POST", "/api/v1/works", `{"title":"No JSON CT"}`, http.StatusUnsupportedMediaType},
		{"POST", "/api/v1/works/" + workID + "/leave-tbr", `{"copies":[]}`, http.StatusUnsupportedMediaType},
		{"PUT", "/api/v1/audiobookshelf", `{"server_url":"https://abs.example.test","token":"tok"}`, http.StatusUnsupportedMediaType},
		{"PUT", "/api/v1/household/llm", `{"enabled":false}`, http.StatusUnsupportedMediaType},
		{"POST", "/api/v1/up-next", `{"work_id":"` + workID + `"}`, http.StatusUnsupportedMediaType},
	}
	for _, ep := range endpoints {
		for _, ct := range badCTs {
			rec := do(ep.method, ep.path, ct, ep.body)
			if rec.Code != ep.wantStatus {
				t.Errorf("%s %s with Content-Type=%q got %d, want %d: %s", ep.method, ep.path, ct, rec.Code, ep.wantStatus, rec.Body.String())
			}
		}
	}

	// Charset parameters and mixed case are accepted.
	for _, ct := range []string{"application/json", "application/json; charset=utf-8", "APPLICATION/JSON; Charset=UTF-8"} {
		rec := do("POST", "/api/v1/works", ct, `{"title":"Valid `+ct+`"}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("POST /works with Content-Type=%q = %d: %s", ct, rec.Code, rec.Body.String())
		}
	}

	// Direct decoder checks cover both body limits.
	var dst map[string]any
	for _, badCT := range badCTs {
		req := httptest.NewRequest("POST", "/", strings.NewReader(`{"a":1}`))
		if badCT != "" {
			req.Header.Set("Content-Type", badCT)
		}
		if err := decodeJSON(req, &dst); err == nil {
			t.Errorf("decodeJSON accepted Content-Type=%q", badCT)
		}
		if err := decodeJSONLimit(req, &dst, 1<<20); err == nil {
			t.Errorf("decodeJSONLimit accepted Content-Type=%q", badCT)
		}
	}
	req := httptest.NewRequest("POST", "/", strings.NewReader(`{"a":1}`))
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	if err := decodeJSON(req, &dst); err != nil {
		t.Fatalf("decodeJSON rejected charset param: %v", err)
	}
	raw, _ := json.Marshal(map[string]int{"a": 1})
	req2 := httptest.NewRequest("POST", "/", bytes.NewReader(raw))
	req2.Header.Set("Content-Type", "application/json; charset=utf-8")
	if err := decodeJSONLimit(req2, &dst, 1<<20); err != nil {
		t.Fatalf("decodeJSONLimit rejected charset param: %v", err)
	}
}

// seedBoundaryWork creates an owned TBR paperback through the routed REST API.
func seedBoundaryWork(f *routerFixture, a reqAuth) string {
	f.t.Helper()
	var work struct {
		ID string `json:"id"`
	}
	body := f.want(http.StatusCreated, "POST", "/api/v1/works", a, map[string]any{
		"title": "Dune", "authors": []string{"Frank Herbert"}, "owned": true, "format": "paperback", "status": "tbr",
	})
	if err := json.Unmarshal(body, &work); err != nil || work.ID == "" {
		f.t.Fatalf("decode work %s: %v", body, err)
	}
	return work.ID
}

func TestRESTSingleJSONDocument(t *testing.T) {
	t.Parallel()
	f := newRouterFixture(t, nil)
	admin := f.signIn("/api/v1/auth/setup", "admin@example.test", "password123", "Admin")
	body := `{"email":"member@example.test","display_name":"Member","password":"password123"}`
	for _, suffix := range []string{` {}`, ` garbage`, strings.Repeat(" ", 2<<20)} {
		req := httptest.NewRequest("POST", "/api/v1/users", strings.NewReader(body+suffix))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(admin.cookie)
		rec := httptest.NewRecorder()
		f.router.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid body returned %d: %s", rec.Code, rec.Body.String())
		}
	}
	// The same email can only be created if all rejected requests left no user.
	req := httptest.NewRequest("POST", "/api/v1/users", strings.NewReader(body+" \n\t"))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(admin.cookie)
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("whitespace-trailed body returned %d: %s", rec.Code, rec.Body.String())
	}
}

func TestDecodeJSONLimit(t *testing.T) {
	t.Parallel()
	for _, limit := range []int64{1 << 20, 2 << 20} {
		for _, extra := range []int{0, 1} {
			body := `{}` + strings.Repeat(" ", int(limit)-2+extra)
			req := httptest.NewRequest("POST", "/", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			var dst struct{}
			err := decodeJSONLimit(req, &dst, limit)
			if (err != nil) != (extra == 1) {
				t.Errorf("limit %d, extra %d: %v", limit, extra, err)
			}
		}
	}
}
