package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
)

func TestSecurityAudit(t *testing.T) {
	t.Parallel()
	conn, err := db.Open(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	var logs bytes.Buffer
	s := newTestServer(Config{Auth: auth.NewStore(conn), AuditLogger: slog.New(slog.NewJSONHandler(&logs, nil))})
	request := func(method, path, body string, cookie *http.Cookie, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1/"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.RemoteAddr = "192.0.2.4:1234"
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: status %d want %d: %s", path, w.Code, want, w.Body.String())
		}
		return w
	}
	setup := request("POST", "auth/setup", `{"email":"admin@example.test","display_name":"Admin","password":"initial secret"}`, nil, 201)
	cookie := setup.Result().Cookies()[0]
	for range 5 {
		request("POST", "auth/login", `{"email":"nobody@example.test","password":"wrong secret"}`, nil, 401)
	}
	request("POST", "auth/login", `{"email":"nobody@example.test","password":"wrong secret"}`, nil, 429)
	request("POST", "auth/login", `{"email":"admin@example.test","password":"initial secret"}`, nil, 200)
	request("GET", "auth/sso/start", "", nil, 303)
	for range 5 {
		request("PUT", "auth/password", `{"current_password":"wrong secret","new_password":"new secret password"}`, cookie, 403)
	}
	request("PUT", "auth/password", `{"current_password":"wrong secret","new_password":"new secret password"}`, cookie, 429)
	// Reset the limiter so the successful change can be observed separately.
	s.authLimits = newAuthLimiter(nil)
	request("PUT", "auth/password", `{"current_password":"initial secret","new_password":"new secret password"}`, cookie, 200)
	created := request("POST", "users", `{"email":"member@example.test","display_name":"Member","password":"member secret","role":"member"}`, cookie, 201)
	var user auth.User
	if err := json.Unmarshal(created.Body.Bytes(), &user); err != nil {
		t.Fatal(err)
	}
	request("PUT", "users/"+user.ID+"/password", `{"password":"reset secret"}`, cookie, 200)
	key := request("POST", "api-keys", `{"name":"test"}`, cookie, 201)
	var result struct {
		APIKey auth.APIKey `json:"api_key"`
		Token  string      `json:"token"`
	}
	if err := json.Unmarshal(key.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	request("DELETE", "api-keys/"+result.APIKey.ID, "", cookie, 204)
	request("POST", "auth/logout", "", cookie, 200)
	for _, secret := range []string{"initial secret", "wrong secret", "new secret password", "member secret", "reset secret", cookie.Value, result.Token, "nobody@example.test"} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("audit output contains secret %q", secret)
		}
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		if record["msg"] != "audit" || record["client_ip"] != "192.0.2.4" {
			t.Fatalf("invalid record: %v", record)
		}
		event := fmt.Sprint(record["event"])
		outcome := fmt.Sprint(record["outcome"])
		seen[event+":"+outcome] = true
		if event == "auth.login" && outcome != "success" && record["account_fingerprint"] != accountFingerprint("nobody@example.test") {
			t.Errorf("fingerprint: %v", record)
		}
		if event == "auth.sso_login" && record["reason"] != "disabled" {
			t.Errorf("sso reason: %v", record)
		}
		if outcome == "success" && event != "auth.sso_login" && (record["actor_id"] == nil || record["actor_role"] == nil) {
			t.Errorf("missing actor: %v", record)
		}
	}
	for _, name := range []string{"auth.setup:success", "auth.login:failure", "auth.login:throttled", "auth.login:success", "auth.sso_login:failure", "auth.password_change:failure", "auth.password_change:throttled", "auth.password_change:success", "user.create:success", "user.password_reset:success", "api_key.create:success", "api_key.revoke:success", "auth.logout:success"} {
		if !seen[name] {
			t.Errorf("missing %s", name)
		}
	}
}

func TestAuditRejectedOIDCToken(t *testing.T) {
	t.Parallel()
	idp := newBearerIdP(t)
	provider, err := auth.NewSSOProvider(auth.SSOConfig{ClientID: mockClientID, ClientSecret: mockClientSecret, RedirectURL: mockRedirectURL, IssuerURL: idp.srv.URL, ResourceURI: bearerResourceURI, Transport: idp.srv.Client().Transport})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.Open(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	var logs bytes.Buffer
	s := newTestServer(Config{Auth: auth.NewStore(conn), SSO: provider, AuditLogger: slog.New(slog.NewJSONHandler(&logs, nil))})
	for _, path := range []string{"/api/v1/auth/me", "/api/v1/mcp"} {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Authorization", "Bearer secret-invalid-token")
		r.RemoteAddr = "192.0.2.5:1234"
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s status %d", path, w.Code)
		}
	}
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("records: %s", logs.String())
	}
	for _, line := range lines {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		if record["event"] != "auth.access_token" || record["outcome"] != "failure" || record["client_ip"] != "192.0.2.5" || strings.Contains(line, "secret-invalid-token") {
			t.Errorf("invalid record: %s", line)
		}
	}
}

func TestTenantPrivilegedPasswordReset(t *testing.T) {
	t.Parallel()
	f := newRouterFixture(t, nil)
	owner := f.signIn("/api/v1/auth/setup", "owner@example.test", "owner-password", "Owner")
	ownerUser := f.me(owner)
	var admin userJSON
	if err := json.Unmarshal(f.want(201, "POST", "/api/v1/users", owner, map[string]string{
		"email": "admin@example.test", "display_name": "Admin", "password": "admin-password", "role": "admin",
	}), &admin); err != nil {
		t.Fatal(err)
	}
	other := f.signIn("/api/v1/auth/login", "admin@example.test", "admin-password", "")
	path := "/api/v1/users/" + ownerUser.ID + "/password"
	f.want(403, "PUT", path, other, map[string]string{"password": "changed-password"})
	f.want(200, "GET", "/api/v1/auth/me", owner, nil)
	f.signIn("/api/v1/auth/login", "owner@example.test", "owner-password", "")
	found := false
	for _, line := range strings.Split(strings.TrimSpace(f.logs.String()), "\n") {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		if record["event"] == "user.password_reset" && record["outcome"] == "failure" && record["target_id"] == ownerUser.ID && record["actor_id"] == admin.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("missing target password reset failure audit")
	}
	f.want(200, "PUT", "/api/v1/users/"+admin.ID+"/password", owner, map[string]string{"password": "changed-password"})
	f.want(401, "GET", "/api/v1/auth/me", other, nil)
	other = f.signIn("/api/v1/auth/login", "admin@example.test", "changed-password", "")
	if err := f.control.SetInstanceAdmin(t.Context(), ownerUser.FamilyID, admin.ID, true); err != nil {
		t.Fatal(err)
	}
	f.want(200, "PUT", path, other, map[string]string{"password": "new-owner-password"})
	f.want(401, "GET", "/api/v1/auth/me", owner, nil)
}
