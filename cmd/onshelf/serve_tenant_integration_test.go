package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/metadata"
	"github.com/jduncan-rva/onshelf/internal/openwarnings"
	"github.com/jduncan-rva/onshelf/internal/secretkey"
)

const (
	tenantFirstAdminEmail  = "first-admin@example.test"
	tenantSecondAdminEmail = "second-admin@example.test"
	tenantTestPassword     = "password123"
)

type tenantCreds struct {
	cookie *http.Cookie
	bearer string
}

type tenantUser struct {
	ID     string
	Email  string
	User   auth.User
	Cookie *http.Cookie
	APIKey string
}

type tenantFamily struct {
	ID    string
	Admin tenantUser
}

type tenantFixture struct {
	t      *testing.T
	dir    string
	key    *secretkey.MasterKey
	cfg    serveConfig
	app    *tenantServe
	server *httptest.Server
	url    string
	first  tenantFamily
	second tenantFamily
}

// newTenantFixture starts the wired newTenantServe handler behind an
// httptest.Server with two active families backed by separate SQLite files.
// Cleanup stops the HTTP server, then closes app, before t.TempDir is removed.
func newTenantFixture(t *testing.T, configure ...func(*serveConfig)) *tenantFixture {
	t.Helper()
	cfg := serveConfig{
		poolCapacity: defaultTenantPoolCapacity,
		metadata:     metadata.Config{Disabled: true},
		openWarnings: openwarnings.Config{Disabled: true},
	}
	for _, fn := range configure {
		fn(&cfg)
	}
	dir := t.TempDir()
	key := serveTestKey(t)
	app := startTenantTest(t, dir, key, cfg)
	srv := httptest.NewServer(app)
	t.Cleanup(srv.Close) // registered after app.Close so in-flight requests drain first

	f := &tenantFixture{t: t, dir: dir, key: key, cfg: cfg, app: app, server: srv, url: srv.URL}
	f.first = f.bootstrapFirstFamily()
	f.second = f.publishSecondFamily(f.first.Admin.Cookie)
	return f
}

func (f *tenantFixture) bootstrapFirstFamily() tenantFamily {
	f.t.Helper()
	res, body := f.request(http.MethodPost, "/api/v1/auth/setup", map[string]string{
		"email":        tenantFirstAdminEmail,
		"display_name": "First Admin",
		"password":     tenantTestPassword,
	}, tenantCreds{})
	if res.StatusCode != http.StatusCreated {
		f.t.Fatalf("setup first family: got %d want %d: %s", res.StatusCode, http.StatusCreated, body)
	}
	var payload struct {
		User auth.User `json:"user"`
	}
	mustServe(f.t, json.Unmarshal(body, &payload))
	cookie := sessionCookie(f.t, res)
	familyID, ok := auth.SessionFamilyID(cookie.Value)
	if !ok {
		f.t.Fatalf("setup session cookie missing valid family prefix")
	}
	return tenantFamily{
		ID: familyID,
		Admin: tenantUser{
			ID:     payload.User.ID,
			Email:  payload.User.Email,
			User:   payload.User,
			Cookie: cookie,
			APIKey: f.createAPIKey(cookie, "first-admin"),
		},
	}
}

func (f *tenantFixture) publishSecondFamily(adminCookie *http.Cookie) tenantFamily {
	f.t.Helper()
	body := f.expect(http.StatusCreated, http.MethodPost, "/api/v1/families", map[string]string{
		"name":         "Second Library",
		"email":        tenantSecondAdminEmail,
		"display_name": "Second Admin",
		"password":     tenantTestPassword,
	}, tenantCreds{cookie: adminCookie})
	var fam struct {
		ID string `json:"id"`
	}
	mustServe(f.t, json.Unmarshal(body, &fam))
	res, loginBody := f.login(tenantSecondAdminEmail, tenantTestPassword)
	if res.StatusCode != http.StatusOK {
		f.t.Fatalf("login second family admin: got %d want %d: %s", res.StatusCode, http.StatusOK, loginBody)
	}
	var payload struct {
		User auth.User `json:"user"`
	}
	mustServe(f.t, json.Unmarshal(loginBody, &payload))
	cookie := sessionCookie(f.t, res)
	cookieFamilyID, ok := auth.SessionFamilyID(cookie.Value)
	if !ok || cookieFamilyID != fam.ID {
		f.t.Fatalf("second family login cookie family=%q ok=%v, want %q", cookieFamilyID, ok, fam.ID)
	}
	return tenantFamily{
		ID: fam.ID,
		Admin: tenantUser{
			ID:     payload.User.ID,
			Email:  payload.User.Email,
			User:   payload.User,
			Cookie: cookie,
			APIKey: f.createAPIKey(cookie, "second-admin"),
		},
	}
}

func (f *tenantFixture) familyDBPath(familyID string) string {
	return filepath.Join(f.dir, "families", familyID, "onshelf.db")
}

// seedWork inserts a work directly under a short pool lease without waking
// background workers on the capacity-one pool.
func (f *tenantFixture) seedWork(fam tenantFamily, title string) string {
	f.t.Helper()
	lease, err := f.app.pool.Acquire(fam.ID)
	mustServe(f.t, err)
	defer func() { mustServe(f.t, lease.Release()) }()
	work, err := library.NewStore(lease.DB, lease.CoversDir).CreateWork(f.t.Context(), fam.Admin.ID, library.CreateWorkInput{Title: title})
	mustServe(f.t, err)
	return work.ID
}

func (f *tenantFixture) newRequest(method, path string, body io.Reader, contentType string, creds tenantCreds) *http.Request {
	f.t.Helper()
	req, err := http.NewRequestWithContext(f.t.Context(), method, f.url+path, body)
	mustServe(f.t, err)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if creds.cookie != nil {
		req.AddCookie(creds.cookie)
	}
	if creds.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+creds.bearer)
	}
	return req
}

func (f *tenantFixture) do(req *http.Request) (*http.Response, []byte) {
	f.t.Helper()
	res, err := f.server.Client().Do(req)
	mustServe(f.t, err)
	defer func() { mustServe(f.t, res.Body.Close()) }()
	body, err := io.ReadAll(res.Body)
	mustServe(f.t, err)
	return res, body
}

func (f *tenantFixture) request(method, path string, body any, creds tenantCreds) (*http.Response, []byte) {
	f.t.Helper()
	var r io.Reader
	contentType := ""
	if body != nil {
		raw, err := json.Marshal(body)
		mustServe(f.t, err)
		r = bytes.NewReader(raw)
		contentType = "application/json"
	}
	return f.do(f.newRequest(method, path, r, contentType, creds))
}

func (f *tenantFixture) expect(status int, method, path string, body any, creds tenantCreds) []byte {
	f.t.Helper()
	res, raw := f.request(method, path, body, creds)
	if res.StatusCode != status {
		f.t.Fatalf("%s %s: got %d want %d: %s", method, path, res.StatusCode, status, raw)
	}
	return raw
}

func (f *tenantFixture) createAPIKey(cookie *http.Cookie, name string) string {
	f.t.Helper()
	body := f.expect(http.StatusCreated, http.MethodPost, "/api/v1/api-keys", map[string]string{"name": name}, tenantCreds{cookie: cookie})
	var out struct {
		Token string `json:"token"`
	}
	mustServe(f.t, json.Unmarshal(body, &out))
	if out.Token == "" {
		f.t.Fatalf("create api key returned empty token: %s", body)
	}
	return out.Token
}

func (f *tenantFixture) login(email, password string) (*http.Response, []byte) {
	f.t.Helper()
	return f.request(http.MethodPost, "/api/v1/auth/login", map[string]string{
		"email":    email,
		"password": password,
	}, tenantCreds{})
}

func (f *tenantFixture) mcpCall(creds tenantCreds, method string, params any) (*http.Response, []byte) {
	f.t.Helper()
	raw, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  method,
		"params":  params,
	})
	mustServe(f.t, err)
	req := f.newRequest(http.MethodPost, "/api/v1/mcp", bytes.NewReader(raw), "application/json", creds)
	req.Header.Set("Accept", "application/json, text/event-stream")
	return f.do(req)
}

func sessionCookie(t *testing.T, res *http.Response) *http.Cookie {
	t.Helper()
	for _, c := range res.Cookies() {
		if c.Name == auth.SessionCookieName {
			return c
		}
	}
	t.Fatalf("response did not set %s cookie", auth.SessionCookieName)
	return nil
}

func hasSessionCookie(res *http.Response) bool {
	for _, c := range res.Cookies() {
		if c.Name == auth.SessionCookieName && c.Value != "" {
			return true
		}
	}
	return false
}

func substituteTokenFamily(t *testing.T, raw, prefix, sep, familyID string) string {
	t.Helper()
	rest, ok := strings.CutPrefix(raw, prefix)
	if !ok {
		t.Fatalf("token missing prefix %q", prefix)
	}
	_, secret, ok := strings.Cut(rest, sep)
	if !ok {
		t.Fatalf("token missing separator %q", sep)
	}
	return prefix + familyID + sep + secret
}

func assertUnauthorizedNoData(t *testing.T, label string, res *http.Response, body []byte, forbidden ...string) {
	t.Helper()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("%s: got %d want %d: %s", label, res.StatusCode, http.StatusUnauthorized, body)
	}
	if hasSessionCookie(res) {
		t.Fatalf("%s: unexpectedly issued session cookie", label)
	}
	text := string(body)
	for _, secret := range forbidden {
		if secret != "" && strings.Contains(text, secret) {
			t.Fatalf("%s: response leaked %q: %s", label, secret, body)
		}
	}
}

func assertFamilyPositiveControls(t *testing.T, f *tenantFixture, fam tenantFamily, ownTitle, otherTitle string) {
	t.Helper()
	checkREST := func(label string, creds tenantCreds) {
		t.Helper()
		me := f.expect(http.StatusOK, http.MethodGet, "/api/v1/auth/me", nil, creds)
		if !strings.Contains(string(me), fam.Admin.ID) || !strings.Contains(string(me), fam.Admin.Email) {
			t.Fatalf("%s /auth/me did not return family admin: %s", label, me)
		}
		works := f.expect(http.StatusOK, http.MethodGet, "/api/v1/works", nil, creds)
		if !strings.Contains(string(works), ownTitle) || strings.Contains(string(works), otherTitle) {
			t.Fatalf("%s /works unexpected scope: %s", label, works)
		}
	}
	checkREST("cookie", tenantCreds{cookie: fam.Admin.Cookie})
	checkREST("bearer", tenantCreds{bearer: fam.Admin.APIKey})

	res, mcpBody := f.mcpCall(tenantCreds{bearer: fam.Admin.APIKey}, "tools/call", map[string]any{
		"name":      "search_library",
		"arguments": map[string]any{},
	})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("mcp search_library: got %d want %d: %s", res.StatusCode, http.StatusOK, mcpBody)
	}
	if !strings.Contains(string(mcpBody), ownTitle) || strings.Contains(string(mcpBody), otherTitle) {
		t.Fatalf("mcp search_library unexpected scope: %s", mcpBody)
	}
}

func (f *tenantFixture) assertInvalidCredentials(t *testing.T, unknownID string, forbidden []string) {
	t.Helper()
	cases := []struct {
		name  string
		creds tenantCreds
		mcp   bool
	}{
		{"first cookie with second prefix", tenantCreds{cookie: &http.Cookie{
			Name: auth.SessionCookieName, Value: substituteTokenFamily(t, f.first.Admin.Cookie.Value, "f.", ".", f.second.ID),
		}}, false},
		{"second cookie with first prefix", tenantCreds{cookie: &http.Cookie{
			Name: auth.SessionCookieName, Value: substituteTokenFamily(t, f.second.Admin.Cookie.Value, "f.", ".", f.first.ID),
		}}, false},
		{"first cookie with unknown prefix", tenantCreds{cookie: &http.Cookie{
			Name: auth.SessionCookieName, Value: substituteTokenFamily(t, f.first.Admin.Cookie.Value, "f.", ".", unknownID),
		}}, false},
		{"first key with second prefix", tenantCreds{bearer: substituteTokenFamily(t, f.first.Admin.APIKey, "onshelf_", "_", f.second.ID)}, false},
		{"second key with first prefix", tenantCreds{bearer: substituteTokenFamily(t, f.second.Admin.APIKey, "onshelf_", "_", f.first.ID)}, false},
		{"first key with unknown prefix", tenantCreds{bearer: substituteTokenFamily(t, f.first.Admin.APIKey, "onshelf_", "_", unknownID)}, false},
		{"mcp first key with second prefix", tenantCreds{bearer: substituteTokenFamily(t, f.first.Admin.APIKey, "onshelf_", "_", f.second.ID)}, true},
		{"mcp second key with first prefix", tenantCreds{bearer: substituteTokenFamily(t, f.second.Admin.APIKey, "onshelf_", "_", f.first.ID)}, true},
		{"mcp first key with unknown prefix", tenantCreds{bearer: substituteTokenFamily(t, f.first.Admin.APIKey, "onshelf_", "_", unknownID)}, true},
		{"mcp rejects first session cookie", tenantCreds{cookie: f.first.Admin.Cookie}, true},
		{"mcp rejects second session cookie", tenantCreds{cookie: f.second.Admin.Cookie}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var res *http.Response
			var body []byte
			if tc.mcp {
				res, body = f.mcpCall(tc.creds, "tools/call", map[string]any{
					"name":      "search_library",
					"arguments": map[string]any{},
				})
			} else {
				res, body = f.request(http.MethodGet, "/api/v1/works", nil, tc.creds)
			}
			assertUnauthorizedNoData(t, tc.name, res, body, forbidden...)
		})
	}
}

func assertUserCount(t *testing.T, f *tenantFixture, fam tenantFamily, want int) {
	t.Helper()
	body := f.expect(http.StatusOK, http.MethodGet, "/api/v1/users", nil, tenantCreds{cookie: fam.Admin.Cookie})
	var payload struct {
		Users []auth.User `json:"users"`
	}
	mustServe(t, json.Unmarshal(body, &payload))
	if len(payload.Users) != want {
		t.Fatalf("family %s user count = %d, want %d (%s)", fam.ID, len(payload.Users), want, body)
	}
}

func TestServeTenantIntegrationIdentity(t *testing.T) {
	t.Parallel()
	f := newTenantFixture(t)
	if f.first.ID == f.second.ID {
		t.Fatalf("expected distinct family IDs, both %s", f.first.ID)
	}
	for _, fam := range []tenantFamily{f.first, f.second} {
		if _, err := os.Stat(f.familyDBPath(fam.ID)); err != nil {
			t.Fatalf("expected family DB for %s: %v", fam.ID, err)
		}
	}

	const firstTitle = "First Family Sentinel"
	const secondTitle = "Second Family Sentinel"
	f.seedWork(f.first, firstTitle)
	f.seedWork(f.second, secondTitle)

	t.Run("positive controls", func(t *testing.T) {
		assertFamilyPositiveControls(t, f, f.first, firstTitle, secondTitle)
		assertFamilyPositiveControls(t, f, f.second, secondTitle, firstTitle)
	})

	unknownID := db.NewID()
	forbidden := []string{
		firstTitle, secondTitle,
		f.first.ID, f.second.ID, unknownID,
		f.first.Admin.ID, f.second.Admin.ID,
		f.first.Admin.Email, f.second.Admin.Email,
	}

	t.Run("invalid credentials", func(t *testing.T) {
		f.assertInvalidCredentials(t, unknownID, forbidden)
		if _, err := os.Stat(filepath.Join(f.dir, "families", unknownID)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unknown family prefix created storage: %v", err)
		}
	})

	t.Run("duplicate email conflict", func(t *testing.T) {
		res, body := f.request(http.MethodPost, "/api/v1/users", map[string]string{
			"email":        tenantFirstAdminEmail,
			"display_name": "Duplicate",
			"password":     tenantTestPassword,
		}, tenantCreds{cookie: f.second.Admin.Cookie})
		if res.StatusCode != http.StatusConflict {
			t.Fatalf("duplicate email: got %d want %d: %s", res.StatusCode, http.StatusConflict, body)
		}
		assertUserCount(t, f, f.first, 1)
		assertUserCount(t, f, f.second, 1)
		route, err := f.app.control.LookupEmail(t.Context(), tenantFirstAdminEmail)
		mustServe(t, err)
		if route.FamilyID != f.first.ID || route.UserID != f.first.Admin.ID {
			t.Fatalf("email route changed after conflict: %+v", route)
		}
	})

	t.Run("invalid logins indistinguishable", func(t *testing.T) {
		unknownRes, unknownBody := f.login("nobody@example.test", "wrong-password")
		assertUnauthorizedNoData(t, "unknown email", unknownRes, unknownBody, forbidden...)

		for _, email := range []string{tenantFirstAdminEmail, tenantSecondAdminEmail} {
			res, body := f.login(email, "wrong-password")
			assertUnauthorizedNoData(t, "wrong password "+email, res, body, forbidden...)
			if res.StatusCode != unknownRes.StatusCode || !bytes.Equal(body, unknownBody) {
				t.Fatalf("login failure differed for %s: got (%d, %q), want (%d, %q)", email, res.StatusCode, body, unknownRes.StatusCode, unknownBody)
			}
		}
	})
}
