package api

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/metadata"
)

const bearerResourceURI = "https://onshelf.test/api/v1"

// bearerIdP is an HTTPS OIDC provider publishing an RS256 JWKS for RFC 9068
// access tokens.
type bearerIdP struct {
	srv *httptest.Server
	key *rsa.PrivateKey
}

func newBearerIdP(t *testing.T) *bearerIdP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	m := &bearerIdP{key: key}
	m.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		iss := m.srv.URL
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer": iss, "authorization_endpoint": iss + "/authorize", "token_endpoint": iss + "/token",
				"userinfo_endpoint": iss + "/userinfo", "jwks_uri": iss + "/jwks",
			})
		case "/jwks":
			enc := base64.RawURLEncoding.EncodeToString
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
				"kty": "RSA", "alg": "RS256", "use": "sig", "kid": "k1",
				"n": enc(key.N.Bytes()), "e": enc(big.NewInt(int64(key.E)).Bytes()),
			}}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(m.srv.Close)
	return m
}

// mint signs an access token for sub with scope; extra overrides claims.
func (m *bearerIdP) mint(t *testing.T, sub, scope string, extra map[string]any) string {
	t.Helper()
	now := time.Now().Unix()
	claims := map[string]any{
		"iss": m.srv.URL, "sub": sub, "aud": bearerResourceURI, "client_id": "agent",
		"exp": now + 300, "iat": now, "jti": "jti-" + sub, "scope": scope,
	}
	for k, v := range extra {
		claims[k] = v
	}
	enc := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	signing := enc(map[string]any{"alg": "RS256", "typ": "at+jwt", "kid": "k1"}) + "." + enc(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, m.key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	return signing + "." + base64.RawURLEncoding.EncodeToString(sig)
}

type bearerFixture struct {
	*mcpFixture
	idp *bearerIdP
}

// newBearerFixture runs a server accepting OIDC access tokens with an admin
// (Alex) and a member (Sam) whose SSO identity "sam-sub" is linked.
func newBearerFixture(t *testing.T) *bearerFixture {
	t.Helper()
	idp := newBearerIdP(t)
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	provider, err := auth.NewSSOProvider(auth.SSOConfig{
		ClientID: mockClientID, ClientSecret: mockClientSecret, RedirectURL: mockRedirectURL,
		IssuerURL: idp.srv.URL, ResourceURI: bearerResourceURI, Transport: idp.srv.Client().Transport,
	})
	if err != nil {
		t.Fatalf("new sso provider: %v", err)
	}
	store := auth.NewStore(conn)
	hs := httptest.NewServer(newTestServer(Config{
		Auth:     store,
		Library:  library.NewStore(conn, filepath.Join(dir, "covers")),
		Resolver: metadata.NewResolver(metadata.Config{Disabled: true}),
		SSO:      provider,
	}))
	t.Cleanup(hs.Close)
	f := &bearerFixture{mcpFixture: &mcpFixture{t: t, url: hs.URL, conn: conn}, idp: idp}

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
	link := auth.SSOIdentity{Provider: idp.srv.URL, Subject: "sam-sub", Email: "sam@example.test", DisplayName: "Sam", Role: "member"}
	if _, err := store.ResolveSSOIdentity(t.Context(), link, auth.SSOPolicy{AllowEmailLinking: true}); err != nil {
		t.Fatalf("link sam: %v", err)
	}
	adminLink := auth.SSOIdentity{Provider: idp.srv.URL, Subject: "alex-sub", Email: "alex@example.test", DisplayName: "Alex Reader", Role: "admin"}
	if _, err := store.ResolveSSOIdentity(t.Context(), adminLink, auth.SSOPolicy{AllowEmailLinking: true}); err != nil {
		t.Fatalf("link alex: %v", err)
	}
	f.workA = f.createWork(map[string]any{
		"title": "The Left Hand of Darkness", "authors": []string{"Ursula K. Le Guin"},
		"isbn": "9780441478125", "format": "paperback", "owned": true, "status": "tbr",
	})
	f.workB = f.createWork(map[string]any{"title": "Kindred", "authors": []string{"Octavia E. Butler"}, "isbn": "9780807083697"})
	return f
}

func (f *bearerFixture) bearer(method, path, token string, body any) (*http.Response, []byte) {
	f.t.Helper()
	var payload []byte
	if body != nil {
		payload, _ = json.Marshal(body)
	}
	req, _ := http.NewRequest(method, f.url+path, strings.NewReader(string(payload)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	return f.do(req)
}

func (f *bearerFixture) mcpCall(token, tool string, args map[string]any) (*http.Response, []byte) {
	f.t.Helper()
	return f.post(map[string]string{"Authorization": "Bearer " + token}, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args},
	})
}

func wantChallenge(t *testing.T, name string, res *http.Response, body []byte, status int, challenge, token string) {
	t.Helper()
	if res.StatusCode != status {
		t.Fatalf("%s: status = %d, want %d: %s", name, res.StatusCode, status, body)
	}
	if got := res.Header.Get("WWW-Authenticate"); !strings.HasPrefix(got, "Bearer ") || !strings.Contains(got, challenge) {
		t.Fatalf("%s: WWW-Authenticate = %q, want %q", name, got, challenge)
	}
	if strings.Contains(string(body), token) {
		t.Fatalf("%s: response leaks the token", name)
	}
}

func TestOIDCBearerReadScope(t *testing.T) {
	t.Parallel()
	f := newBearerFixture(t)
	read := f.idp.mint(t, "sam-sub", "openid onshelf:read", nil)

	res, body := f.bearer("GET", "/api/v1/auth/me", read, nil)
	var me auth.User
	_ = json.Unmarshal(body, &me)
	if res.StatusCode != http.StatusOK || me.Email != "sam@example.test" {
		t.Fatalf("me = %d: %s", res.StatusCode, body)
	}
	for _, path := range []string{"/api/v1/works", "/api/v1/stats"} {
		if res, body := f.bearer("GET", path, read, nil); res.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", path, res.StatusCode, body)
		}
	}
	for _, tool := range []string{"search_library", "get_up_next"} {
		if res, body := f.mcpCall(read, tool, map[string]any{}); res.StatusCode != http.StatusOK || strings.Contains(string(body), `"isError":true`) {
			t.Fatalf("%s = %d: %s", tool, res.StatusCode, body)
		}
	}

	const needWrite = `error="insufficient_scope", scope="onshelf:write"`
	res, body = f.bearer("PUT", "/api/v1/works/"+f.workB+"/user-state", read, map[string]any{"status": "tbr"})
	wantChallenge(t, "user-state", res, body, http.StatusForbidden, needWrite, read)
	res, body = f.bearer("POST", "/api/v1/works/"+f.workA+"/read-runs", read, map[string]any{"status": "finished"})
	wantChallenge(t, "read-runs", res, body, http.StatusForbidden, needWrite, read)
	for _, tool := range []string{"set_reading_status", "log_read_run", "add_to_up_next"} {
		res, body := f.mcpCall(read, tool, map[string]any{"work_id": f.workB, "status": "tbr"})
		wantChallenge(t, tool, res, body, http.StatusForbidden, needWrite, read)
	}
	if res, body := f.bearer("GET", "/api/v1/works/"+f.workB, f.memberKey, nil); res.StatusCode != http.StatusNotFound {
		t.Fatalf("read token made workB visible to sam: %d %s", res.StatusCode, body)
	}

	none := f.idp.mint(t, "sam-sub", "openid profile", nil)
	res, body = f.bearer("GET", "/api/v1/works", none, nil)
	wantChallenge(t, "no scope", res, body, http.StatusForbidden, `scope="onshelf:read"`, none)
	res, body = f.mcpCall(none, "search_library", map[string]any{})
	wantChallenge(t, "no scope mcp", res, body, http.StatusForbidden, `scope="onshelf:read"`, none)
}

func TestOIDCBearerWriteScopeActsAsLinkedUser(t *testing.T) {
	t.Parallel()
	f := newBearerFixture(t)
	write := f.idp.mint(t, "sam-sub", "onshelf:write", nil)

	f.reveal(f.workB)
	if res, body := f.bearer("PUT", "/api/v1/works/"+f.workB+"/user-state", write, map[string]any{"status": "tbr"}); res.StatusCode != http.StatusOK {
		t.Fatalf("user-state = %d: %s", res.StatusCode, body)
	}
	if res, body := f.mcpCall(write, "set_reading_status", map[string]any{"work_id": f.workB, "status": "reading"}); res.StatusCode != http.StatusOK || strings.Contains(string(body), `"isError":true`) {
		t.Fatalf("set_reading_status = %d: %s", res.StatusCode, body)
	}
	if st := f.restWork(f.memberKey, f.workB).UserBook.Status; st != "reading" {
		t.Fatalf("sam workB state = %q", st)
	}
	if st := f.restWork(f.adminKey, f.workA).UserBook.Status; st != "tbr" {
		t.Fatalf("admin workA state changed: %q", st)
	}

	// Scopes never elevate a member, and tokens cannot mint lasting credentials.
	if res, body := f.bearer("GET", "/api/v1/users", write, nil); res.StatusCode != http.StatusForbidden {
		t.Fatalf("member users = %d: %s", res.StatusCode, body)
	}
	if res, body := f.bearer("POST", "/api/v1/api-keys", write, map[string]string{"name": "escape"}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("create api key = %d: %s", res.StatusCode, body)
	}
	if res, body := f.bearer("PUT", "/api/v1/auth/password", write, map[string]string{"current_password": "password123", "new_password": "password456"}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("change password = %d: %s", res.StatusCode, body)
	}
	// API keys keep working alongside access tokens, on REST and MCP.
	if res, body := f.bearer("GET", "/api/v1/auth/me", f.memberKey, nil); res.StatusCode != http.StatusOK {
		t.Fatalf("api key me = %d: %s", res.StatusCode, body)
	}
	if tr := f.call(f.memberKey, "set_reading_status", map[string]any{"work_id": f.workB, "status": "read"}); tr.IsError {
		t.Fatalf("api key set_reading_status: %+v", tr.Content)
	}
}

func TestOIDCBearerAdminCannotMintAccountsOrPasswords(t *testing.T) {
	t.Parallel()
	f := newBearerFixture(t)
	write := f.idp.mint(t, "alex-sub", "onshelf:write", nil)

	res, body := f.bearer("GET", "/api/v1/users", write, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("admin list users = %d: %s", res.StatusCode, body)
	}
	var list struct {
		Users []auth.User `json:"users"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode users: %v", err)
	}
	var samID string
	for _, u := range list.Users {
		if u.Email == "sam@example.test" {
			samID = u.ID
		}
	}
	if samID == "" {
		t.Fatalf("sam missing from users: %s", body)
	}

	newUser := map[string]string{"email": "eve@example.test", "display_name": "Eve", "password": "password123"}
	if res, body := f.bearer("POST", "/api/v1/users", write, newUser); res.StatusCode != http.StatusForbidden {
		t.Fatalf("token create user = %d: %s", res.StatusCode, body)
	}
	reset := map[string]string{"password": "hijacked123"}
	if res, body := f.bearer("PUT", "/api/v1/users/"+samID+"/password", write, reset); res.StatusCode != http.StatusForbidden {
		t.Fatalf("token reset password = %d: %s", res.StatusCode, body)
	}
	if res, body := f.rest("POST", "/api/v1/auth/login", nil, map[string]string{"email": "eve@example.test", "password": "password123"}); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("eve login = %d: %s", res.StatusCode, body)
	}
	if res, body := f.rest("POST", "/api/v1/auth/login", nil, map[string]string{"email": "sam@example.test", "password": "password123"}); res.StatusCode != http.StatusOK {
		t.Fatalf("sam old password login = %d: %s", res.StatusCode, body)
	}

	// Session and API-key admins keep both routes.
	if res, body := f.bearer("POST", "/api/v1/users", f.adminKey, newUser); res.StatusCode != http.StatusCreated {
		t.Fatalf("api key create user = %d: %s", res.StatusCode, body)
	}
	if res, body := f.rest("PUT", "/api/v1/users/"+samID+"/password", f.adminCookie, map[string]string{"password": "password456"}); res.StatusCode != http.StatusOK {
		t.Fatalf("session reset password = %d: %s", res.StatusCode, body)
	}
}

func TestOIDCBearerDeniedOnCredentialAndProviderRoutes(t *testing.T) {
	t.Parallel()
	f := newBearerFixture(t)
	adminRead := f.idp.mint(t, "alex-sub", "onshelf:read", nil)
	adminWrite := f.idp.mint(t, "alex-sub", "onshelf:write", nil)
	memberWrite := f.idp.mint(t, "sam-sub", "onshelf:write", nil)

	// Create a real API key so DELETE targets an existing key ID.
	res, body := f.rest("POST", "/api/v1/api-keys", f.adminCookie, map[string]string{"name": "keep-me"})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create api key = %d: %s", res.StatusCode, body)
	}
	var created struct {
		APIKey struct {
			ID string `json:"id"`
		} `json:"api_key"`
	}
	if err := json.Unmarshal(body, &created); err != nil || created.APIKey.ID == "" {
		t.Fatalf("decode api key: %v %s", err, body)
	}

	// API key callers still cannot call PUT /auth/password.
	if res, body := f.bearer("PUT", "/api/v1/auth/password", f.adminKey, map[string]string{
		"current_password": "password123", "new_password": "password456",
	}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("api key change password = %d: %s", res.StatusCode, body)
	}

	// OIDC tokens are denied (403) on every credential/provider mutation route,
	// even for admins holding onshelf:write.
	denied := []struct {
		name, method, path, token string
		body                      any
	}{
		{"read list api-keys", "GET", "/api/v1/api-keys", adminRead, nil},
		{"write list api-keys", "GET", "/api/v1/api-keys", adminWrite, nil},
		{"member list api-keys", "GET", "/api/v1/api-keys", memberWrite, nil},
		{"create api-key", "POST", "/api/v1/api-keys", adminWrite, map[string]string{"name": "nope"}},
		{"delete api-key", "DELETE", "/api/v1/api-keys/" + created.APIKey.ID, adminWrite, nil},
		{"put password", "PUT", "/api/v1/auth/password", adminWrite, map[string]string{"current_password": "password123", "new_password": "password456"}},
		{"put audiobookshelf", "PUT", "/api/v1/audiobookshelf", memberWrite, map[string]string{"server_url": "https://abs.example.test", "token": "tok"}},
		{"delete audiobookshelf", "DELETE", "/api/v1/audiobookshelf", memberWrite, nil},
		{"put llm", "PUT", "/api/v1/household/llm", adminWrite, map[string]any{"enabled": false}},
		{"put embeddings", "PUT", "/api/v1/household/embeddings", adminWrite, map[string]any{"enabled": false}},
		{"put reranker", "PUT", "/api/v1/household/reranker", adminWrite, map[string]any{"enabled": false}},
	}
	for _, tc := range denied {
		res, body := f.bearer(tc.method, tc.path, tc.token, tc.body)
		if res.StatusCode != http.StatusForbidden {
			t.Errorf("%s (%s %s) = %d, want 403: %s", tc.name, tc.method, tc.path, res.StatusCode, body)
		}
		if strings.Contains(string(body), "insufficient_scope") {
			t.Errorf("%s (%s %s) denied for scope instead of credential boundary: %s", tc.name, tc.method, tc.path, body)
		}
	}

	// Verify the existing API key survived the denied DELETE.
	if res, body := f.bearer("GET", "/api/v1/api-keys", f.adminKey, nil); res.StatusCode != http.StatusOK || !strings.Contains(string(body), created.APIKey.ID) {
		t.Fatalf("api key list after denied delete = %d: %s", res.StatusCode, body)
	}
}

func TestOIDCBearerRejectsInvalidAndUnlinkedTokens(t *testing.T) {
	t.Parallel()
	f := newBearerFixture(t)
	tokens := map[string]string{
		"wrong audience": f.idp.mint(t, "sam-sub", "onshelf:write", map[string]any{"aud": "https://other.test/api"}),
		"unlinked":       f.idp.mint(t, "stranger-sub", "onshelf:write", nil),
		"expired":        f.idp.mint(t, "sam-sub", "onshelf:write", map[string]any{"exp": time.Now().Add(-time.Hour).Unix()}),
		"garbage":        "not-a-jwt",
	}
	for name, token := range tokens {
		res, body := f.bearer("GET", "/api/v1/auth/me", token, nil)
		wantChallenge(t, name+" rest", res, body, http.StatusUnauthorized, `error="invalid_token"`, token)
		res, body = f.mcpCall(token, "search_library", map[string]any{})
		wantChallenge(t, name+" mcp", res, body, http.StatusUnauthorized, `error="invalid_token"`, token)
	}
}

func TestOIDCBearerMCPBatchScopeEscalation(t *testing.T) {
	t.Parallel()
	f := newBearerFixture(t)
	f.reveal(f.workB)
	read := f.idp.mint(t, "sam-sub", "openid onshelf:read", nil)

	batch := []map[string]any{
		{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "search_library", "arguments": map[string]any{}}},
		{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": map[string]any{"name": "set_reading_status", "arguments": map[string]any{"work_id": f.workB, "status": "dnf"}}},
	}
	res, body := f.post(map[string]string{"Authorization": "Bearer " + read}, batch)
	wantChallenge(t, "batch escalation", res, body, http.StatusForbidden, `error="insufficient_scope", scope="onshelf:write"`, read)
	if st := f.restWork(f.memberKey, f.workB).UserBook.Status; st == "dnf" {
		t.Fatalf("batch escalation mutated sam workB status to %q", st)
	}
	if st := f.restWork(f.adminKey, f.workA).UserBook.Status; st != "tbr" {
		t.Fatalf("batch escalation mutated admin workA status to %q", st)
	}
}

func TestOIDCBearerMCPBodyCap(t *testing.T) {
	t.Parallel()
	f := newBearerFixture(t)
	for _, tc := range []struct{ name, scope string }{
		{"read scope", "onshelf:read"},
		{"write scope", "onshelf:write"},
	} {
		token := f.idp.mint(t, "alex-sub", tc.scope, nil)
		res, body := f.do(oversizedMCPRequest(t, f.url, token, f.workA))
		if res.StatusCode != http.StatusRequestEntityTooLarge && res.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s oversized POST = %d, want 413 or 400: %s", tc.name, res.StatusCode, body)
		}
		if strings.Contains(string(body), token) {
			t.Fatalf("%s oversized POST leaked token", tc.name)
		}
		if st := f.restWork(f.adminKey, f.workA).UserBook.Status; st != "tbr" {
			t.Fatalf("%s oversized POST mutated status to %q", tc.name, st)
		}
	}
}

func TestOIDCBearerMCPNonPOSTScope(t *testing.T) {
	t.Parallel()
	f := newBearerFixture(t)
	none := f.idp.mint(t, "sam-sub", "openid profile", nil)
	read := f.idp.mint(t, "sam-sub", "openid onshelf:read", nil)

	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		res, body := f.bearer(method, "/api/v1/mcp", none, nil)
		wantChallenge(t, method+" no scope", res, body, http.StatusForbidden, `error="insufficient_scope", scope="onshelf:read"`, none)

		res, body = f.bearer(method, "/api/v1/mcp", read, nil)
		if res.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("%s read scope = %d, want 405: %s", method, res.StatusCode, body)
		}
	}
}

func TestOIDCBearerMCPWriteScopeExhaustive(t *testing.T) {
	t.Parallel()
	f := newBearerFixture(t)
	if tr := f.call(f.adminKey, "add_to_up_next", map[string]any{"work_id": f.workA}); tr.IsError {
		t.Fatalf("seed up_next workA: %+v", tr.Content)
	}
	if tr := f.call(f.adminKey, "add_to_up_next", map[string]any{"work_id": f.workB}); tr.IsError {
		t.Fatalf("seed up_next workB: %+v", tr.Content)
	}
	var cw library.ContentWarning
	f.ok(f.adminKey, "add_content_warning", map[string]any{"work_id": f.workA, "label": "Fire"}, &cw)
	var dismissed library.DismissedContentWarning
	f.ok(f.adminKey, "dismiss_content_warning", map[string]any{"work_id": f.workA, "warning_id": "violence.gore", "label": "Gore"}, &dismissed)
	copyA := f.restWork(f.adminKey, f.workA).Copies[0]

	snapshot := func(path string) string {
		t.Helper()
		res, body := f.bearer(http.MethodGet, path, f.adminKey, nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", path, res.StatusCode, body)
		}
		return string(body)
	}
	beforeA := snapshot("/api/v1/works/" + f.workA)
	beforeB := snapshot("/api/v1/works/" + f.workB)
	beforeUpNext := snapshot("/api/v1/up-next")

	read := f.idp.mint(t, "alex-sub", "openid onshelf:read", nil)
	listRes, listBody := f.post(map[string]string{"Authorization": "Bearer " + read}, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": map[string]any{},
	})
	if listRes.StatusCode != http.StatusOK {
		t.Fatalf("tools/list = %d: %s", listRes.StatusCode, listBody)
	}
	var listed struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(listBody, &listed); err != nil || len(listed.Result.Tools) == 0 {
		t.Fatalf("decode tools/list: %v: %s", err, listBody)
	}
	registered := make(map[string]bool, len(listed.Result.Tools))
	for _, tool := range listed.Result.Tools {
		registered[tool.Name] = true
		scope, ok := mcpToolScopes[tool.Name]
		if !ok || (scope != auth.ScopeRead && scope != auth.ScopeWrite) {
			t.Fatalf("tool %q has invalid or missing scope classification %q", tool.Name, scope)
		}
	}

	writeCalls := map[string]map[string]any{
		"set_reading_status":      {"work_id": f.workA, "status": "read"},
		"mark_copy_owned":         {"work_id": f.workB, "format": "hardcover", "quantity": 1},
		"leave_tbr":               {"work_id": f.workA, "copies": []library.ConfirmedCopy{{ID: copyA.ID, Format: copyA.Format, Quantity: copyA.Quantity}}},
		"log_read_run":            {"work_id": f.workA, "status": "finished"},
		"add_to_up_next":          {"work_id": f.workB, "position": 1},
		"remove_from_up_next":     {"work_id": f.workA},
		"reorder_up_next":         {"work_ids": []string{f.workB, f.workA}},
		"add_content_warning":     {"work_id": f.workA, "label": "Storms"},
		"update_content_warning":  {"id": cw.ID, "label": "Wildfire", "severity": "moderate"},
		"remove_content_warning":  {"id": cw.ID},
		"dismiss_content_warning": {"work_id": f.workA, "warning_id": "violence.arson-fire", "label": "Arson / fire"},
		"restore_content_warning": {"work_id": f.workA, "warning_id": dismissed.WarningID},
	}
	for tool, scope := range mcpToolScopes {
		if !registered[tool] {
			t.Fatalf("mcpToolScopes lists unregistered tool %q", tool)
		}
		if scope == auth.ScopeWrite {
			if _, ok := writeCalls[tool]; !ok {
				t.Fatalf("write tool %q missing from read-only denial test cases", tool)
			}
		}
	}

	const needWrite = `error="insufficient_scope", scope="onshelf:write"`
	for tool, args := range writeCalls {
		res, body := f.mcpCall(read, tool, args)
		wantChallenge(t, tool, res, body, http.StatusForbidden, needWrite, read)
	}
	res, body := f.mcpCall(read, "unclassified_future_tool", map[string]any{})
	wantChallenge(t, "unclassified_future_tool", res, body, http.StatusForbidden, needWrite, read)

	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPost, "/api/v1/works/" + f.workA + "/content-warnings/dismissals", map[string]any{"warning_id": "violence.arson-fire", "label": "Arson / fire"}},
		{http.MethodDelete, "/api/v1/works/" + f.workA + "/content-warnings/dismissals/" + dismissed.WarningID, nil},
	} {
		res, body := f.bearer(tc.method, tc.path, read, tc.body)
		wantChallenge(t, tc.method+" "+tc.path, res, body, http.StatusForbidden, needWrite, read)
	}

	if got := snapshot("/api/v1/works/" + f.workA); got != beforeA {
		t.Fatalf("workA mutated after denied write calls:\n got: %s\nwant: %s", got, beforeA)
	}
	if got := snapshot("/api/v1/works/" + f.workB); got != beforeB {
		t.Fatalf("workB mutated after denied write calls:\n got: %s\nwant: %s", got, beforeB)
	}
	if got := snapshot("/api/v1/up-next"); got != beforeUpNext {
		t.Fatalf("up-next mutated after denied write calls:\n got: %s\nwant: %s", got, beforeUpNext)
	}
}

func TestOIDCBearerTenantRouting(t *testing.T) {
	t.Parallel()
	idp := newBearerIdP(t)
	provider, err := auth.NewSSOProvider(auth.SSOConfig{
		ClientID: mockClientID, ClientSecret: mockClientSecret, RedirectURL: mockRedirectURL,
		IssuerURL: idp.srv.URL, ResourceURI: bearerResourceURI, Transport: idp.srv.Client().Transport,
	})
	if err != nil {
		t.Fatalf("new sso provider: %v", err)
	}
	f := newRouterFixture(t, provider)
	alice := f.signIn("/api/v1/auth/setup", "alice@example.test", "alice-pass-123", "Alice")
	famB := f.addFamily("Bob Family", "bob@example.test", "bob-pass-456")
	bob := f.signIn("/api/v1/auth/login", "bob@example.test", "bob-pass-456", "")
	f.linkSSO(famB, f.me(bob), idp.srv.URL, "bob-sub")
	f.want(http.StatusCreated, "POST", "/api/v1/works", alice, map[string]any{"title": "Alice Only Book", "authors": []string{"A. Author"}})

	read := reqAuth{bearer: idp.mint(t, "bob-sub", "onshelf:read", nil)}
	write := reqAuth{bearer: idp.mint(t, "bob-sub", "onshelf:read onshelf:write", nil)}
	if u := f.me(read); u.FamilyID != famB || u.Email != "bob@example.test" || u.IsInstanceAdmin {
		t.Fatalf("oidc caller = %+v", u)
	}
	if res, body := f.do("POST", "/api/v1/works", read, map[string]any{"title": "Nope", "authors": []string{"X"}}); res.StatusCode != http.StatusForbidden ||
		!strings.Contains(res.Header.Get("WWW-Authenticate"), "insufficient_scope") {
		t.Fatalf("read token write = %d %q: %s", res.StatusCode, res.Header.Get("WWW-Authenticate"), body)
	}
	f.want(http.StatusCreated, "POST", "/api/v1/works", write, map[string]any{"title": "Bob Token Book", "authors": []string{"B. Author"}})
	if out := string(f.want(http.StatusOK, "GET", "/api/v1/works", read, nil)); !strings.Contains(out, "Bob Token Book") || strings.Contains(out, "Alice Only Book") {
		t.Fatalf("oidc works = %s", out)
	}
	f.want(http.StatusForbidden, "GET", "/api/v1/api-keys", write, nil)
	f.want(http.StatusForbidden, "POST", "/api/v1/users", write, map[string]string{"email": "x@example.test", "display_name": "X", "password": "password123"})
	f.want(http.StatusForbidden, "GET", "/api/v1/household/version", write, nil)

	mcpWrite := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "set_reading_status", "arguments": map[string]any{"work_id": "x", "status": "tbr"}}}
	if res, body := f.do("POST", "/api/v1/mcp", read, mcpWrite); res.StatusCode != http.StatusForbidden {
		t.Fatalf("mcp read token write tool = %d: %s", res.StatusCode, body)
	}

	unmapped := idp.mint(t, "stranger-sub", "onshelf:read", nil)
	res, body := f.do("GET", "/api/v1/works", reqAuth{bearer: unmapped}, nil)
	wantChallenge(t, "unmapped subject", res, body, http.StatusUnauthorized, `error="invalid_token"`, unmapped)
	res, body = f.do("POST", "/api/v1/mcp", reqAuth{bearer: unmapped}, mcpWrite)
	wantChallenge(t, "unmapped subject mcp", res, body, http.StatusUnauthorized, `error="invalid_token"`, unmapped)

	// Invalid native prefixes are plain 401s that never reach OIDC.
	for _, tok := range []string{apiKeyPrefix + "garbage", "f.garbage"} {
		res, body := f.do("GET", "/api/v1/works", reqAuth{bearer: tok}, nil)
		if res.StatusCode != http.StatusUnauthorized || strings.Contains(res.Header.Get("WWW-Authenticate"), "invalid_token") {
			t.Fatalf("native %q = %d %q: %s", tok, res.StatusCode, res.Header.Get("WWW-Authenticate"), body)
		}
	}
	if got := strings.Count(f.logs.String(), `"event":"auth.access_token"`); got != 2 {
		t.Fatalf("access token failure audits = %d, want 2 (unmapped REST and MCP)", got)
	}
}
