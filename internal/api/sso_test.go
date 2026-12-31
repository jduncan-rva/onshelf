package api

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc/oidctest"
	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/metadata"
	"github.com/jduncan-rva/onshelf/internal/tenant"
)

const (
	mockClientID     = "onshelf-client"
	mockClientSecret = "client-secret"
	mockRedirectURL  = "https://onshelf.test/api/v1/auth/sso/callback"
	mockNamespace    = "mock-idp"
	// mockSecretPayload appears in every mock provider error body; it must
	// never reach the browser.
	mockSecretPayload = "mock-provider-secret-payload"
	adminEmail        = "admin@example.test"
	adminPassword     = "password123"
)

type mockGrant struct{ challenge, nonce string }

// mockIDP is an HTTPS OAuth2/OIDC provider with discovery, JWKS, token and
// UserInfo endpoints. The token endpoint enforces client authentication,
// single-use codes and S256 PKCE.
type mockIDP struct {
	srv *httptest.Server
	key *ecdsa.PrivateKey

	mu             sync.Mutex
	grants         map[string]mockGrant
	accessTokens   map[string]bool
	issued         int
	tokenCalls     int
	claims         map[string]any       // UserInfo claims
	issueIDToken   bool                 // discovery mode
	signKey        *ecdsa.PrivateKey    // ID token signing key
	mutateIDToken  func(map[string]any) // tamper with ID token claims
	tokenStatus    int                  // non-zero: token endpoint fails
	userInfoStatus int                  // non-zero: UserInfo endpoint fails
	userInfoBody   string               // non-empty: raw UserInfo body
}

func newMockIDP(t *testing.T) *mockIDP {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	m := &mockIDP{
		key:          key,
		signKey:      key,
		grants:       map[string]mockGrant{},
		accessTokens: map[string]bool{},
		claims: map[string]any{
			"sub":            "sub-1",
			"email":          "Reader@Example.Test",
			"email_verified": true,
			"name":           "Reader One",
		},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", m.handleDiscovery)
	mux.HandleFunc("GET /keys", m.handleKeys)
	mux.HandleFunc("POST /token", m.handleToken)
	mux.HandleFunc("GET /userinfo", m.handleUserInfo)
	m.srv = httptest.NewTLSServer(mux)
	t.Cleanup(m.srv.Close)
	return m
}

// set changes mock behavior under the lock shared with the handlers.
func (m *mockIDP) set(fn func(m *mockIDP)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	fn(m)
}

func (m *mockIDP) tokenCallCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tokenCalls
}

// authorize plays the provider's consent step: it records the PKCE challenge
// and nonce from the authorization request and returns a single-use code.
func (m *mockIDP) authorize(challenge, nonce string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.issued++
	code := fmt.Sprintf("mock-code-%d", m.issued)
	m.grants[code] = mockGrant{challenge: challenge, nonce: nonce}
	return code
}

func (m *mockIDP) handleDiscovery(w http.ResponseWriter, _ *http.Request) {
	_ = json.NewEncoder(w).Encode(map[string]any{
		"issuer":                                m.srv.URL,
		"authorization_endpoint":                m.srv.URL + "/authorize",
		"token_endpoint":                        m.srv.URL + "/token",
		"userinfo_endpoint":                     m.srv.URL + "/userinfo",
		"jwks_uri":                              m.srv.URL + "/keys",
		"id_token_signing_alg_values_supported": []string{"ES256"},
	})
}

func (m *mockIDP) handleKeys(w http.ResponseWriter, _ *http.Request) {
	pub, err := m.key.PublicKey.Bytes() // 0x04 || X || Y
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	enc := base64.RawURLEncoding.EncodeToString
	_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
		"kty": "EC", "crv": "P-256", "alg": "ES256", "use": "sig", "kid": "mock-key",
		"x": enc(pub[1:33]), "y": enc(pub[33:65]),
	}}})
}

func mockError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "error_description": mockSecretPayload})
}

func (m *mockIDP) handleToken(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tokenCalls++
	if m.tokenStatus != 0 {
		mockError(w, m.tokenStatus, "server_error")
		return
	}
	id, secret, ok := r.BasicAuth()
	if !ok || id != mockClientID || secret != mockClientSecret {
		mockError(w, http.StatusUnauthorized, "invalid_client")
		return
	}
	code := r.PostFormValue("code")
	grant, ok := m.grants[code]
	delete(m.grants, code)
	challenge := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
	if !ok || r.PostFormValue("grant_type") != "authorization_code" ||
		r.PostFormValue("redirect_uri") != mockRedirectURL ||
		base64.RawURLEncoding.EncodeToString(challenge[:]) != grant.challenge {
		mockError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	m.issued++
	accessToken := fmt.Sprintf("mock-access-token-%d", m.issued)
	m.accessTokens[accessToken] = true
	resp := map[string]any{"access_token": accessToken, "token_type": "Bearer", "expires_in": 300}
	if m.issueIDToken {
		resp["id_token"] = m.signIDToken(grant.nonce)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (m *mockIDP) signIDToken(nonce string) string {
	claims := map[string]any{
		"iss":   m.srv.URL,
		"aud":   mockClientID,
		"sub":   m.claims["sub"],
		"iat":   time.Now().Unix(),
		"exp":   time.Now().Add(5 * time.Minute).Unix(),
		"nonce": nonce,
	}
	if m.mutateIDToken != nil {
		m.mutateIDToken(claims)
	}
	raw, _ := json.Marshal(claims)
	return oidctest.SignIDToken(m.signKey, "mock-key", "ES256", string(raw))
}

func (m *mockIDP) handleUserInfo(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !m.accessTokens[token] {
		mockError(w, http.StatusUnauthorized, "invalid_token")
		return
	}
	if m.userInfoStatus != 0 {
		mockError(w, m.userInfoStatus, "server_error")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if m.userInfoBody != "" {
		_, _ = w.Write([]byte(m.userInfoBody))
		return
	}
	_ = json.NewEncoder(w).Encode(m.claims)
}

type ssoEnv struct {
	t       *testing.T
	dataDir string
	control *db.Control
	pool    *tenant.Pool
	idp     *mockIDP
	router  *TenantRouter
	logs    *lockedBuffer
}

// newSSOEnv builds isolated file-backed control and family storage, a mock
// HTTPS provider, and a TenantRouter using it through discovery or explicit
// endpoints.
func newSSOEnv(t *testing.T, discovery bool, policy auth.SSOPolicy) *ssoEnv {
	t.Helper()
	dir := t.TempDir()
	control, err := db.OpenControl(filepath.Join(dir, "control.db"))
	if err != nil {
		t.Fatalf("open control: %v", err)
	}
	t.Cleanup(func() { _ = control.Close() })
	pool, err := tenant.NewPool(dir, 1)
	if err != nil {
		t.Fatalf("new pool: %v", err)
	}
	t.Cleanup(func() {
		if err := pool.Close(); err != nil {
			t.Errorf("close pool: %v", err)
		}
	})
	e := &ssoEnv{t: t, dataDir: dir, control: control, pool: pool, idp: newMockIDP(t), logs: &lockedBuffer{}}
	e.idp.issueIDToken = discovery
	e.router = e.newRouter(discovery, policy)
	return e
}

func (e *ssoEnv) newRouter(discovery bool, policy auth.SSOPolicy) *TenantRouter {
	e.t.Helper()
	cfg := auth.SSOConfig{
		ClientID:     mockClientID,
		ClientSecret: mockClientSecret,
		RedirectURL:  mockRedirectURL,
		Policy:       policy,
		Transport:    e.idp.srv.Client().Transport,
	}
	if discovery {
		cfg.IssuerURL = e.idp.srv.URL
	} else {
		cfg.AuthURL = e.idp.srv.URL + "/authorize"
		cfg.TokenURL = e.idp.srv.URL + "/token"
		cfg.UserInfoURL = e.idp.srv.URL + "/userinfo"
		cfg.Namespace = mockNamespace
	}
	provider, err := auth.NewSSOProvider(cfg)
	if err != nil {
		e.t.Fatalf("new sso provider: %v", err)
	}
	return e.routerWith(provider)
}

func (e *ssoEnv) routerWith(provider *auth.SSOProvider) *TenantRouter {
	e.t.Helper()
	r, err := NewTenantRouter(TenantRouterConfig{
		Control: e.control,
		Pool:    e.pool,
		Family: func(_ context.Context, _ string, lease *tenant.Lease) (Config, error) {
			return Config{Library: library.NewStore(lease.DB, lease.CoversDir)}, nil
		},
		AuditLogger:  slog.New(slog.NewJSONHandler(e.logs, nil)),
		Resolver:     metadata.NewResolver(metadata.Config{Disabled: true}),
		CookieSecure: true,
		SSO:          provider,
	})
	if err != nil {
		e.t.Fatalf("new tenant router: %v", err)
	}
	return r
}

func (e *ssoEnv) setupAdmin() userPayload {
	e.t.Helper()
	rec := e.do("POST", "/api/v1/auth/setup",
		fmt.Sprintf(`{"email":%q,"display_name":"Admin","password":%q}`, adminEmail, adminPassword), nil)
	if rec.Code != http.StatusCreated {
		e.t.Fatalf("setup = %d: %s", rec.Code, rec.Body.String())
	}
	return e.signedInLocal(rec)
}

func (e *ssoEnv) addMember(familyID, email, displayName, password string) userPayload {
	e.t.Helper()
	ctx := e.t.Context()
	lease, err := e.pool.Acquire(familyID)
	if err != nil {
		e.t.Fatalf("acquire family %s: %v", familyID, err)
	}
	defer func() { _ = lease.Release() }()
	store, err := auth.NewFamilyStore(lease.DB, familyID)
	if err != nil {
		e.t.Fatalf("family store: %v", err)
	}
	u, err := store.CreateUser(ctx, email, displayName, password, "member")
	if err != nil {
		e.t.Fatalf("create member: %v", err)
	}
	if err := e.control.RegisterEmail(ctx, u.Email, familyID, u.ID); err != nil {
		e.t.Fatalf("register member email: %v", err)
	}
	return userPayload{User: u, FamilyID: familyID}
}

func (e *ssoEnv) execFamily(familyID, query string) {
	e.t.Helper()
	lease, err := e.pool.Acquire(familyID)
	if err != nil {
		e.t.Fatalf("acquire family %s: %v", familyID, err)
	}
	defer func() { _ = lease.Release() }()
	if _, err := lease.DB.Exec(query); err != nil {
		e.t.Fatalf("exec %q: %v", query, err)
	}
}

func (e *ssoEnv) passwordHash(familyID, userID string) string {
	e.t.Helper()
	lease, err := e.pool.Acquire(familyID)
	if err != nil {
		e.t.Fatalf("acquire family %s: %v", familyID, err)
	}
	defer func() { _ = lease.Release() }()
	var hash string
	if err := lease.DB.QueryRow(`SELECT password_hash FROM users WHERE id = ?`, userID).Scan(&hash); err != nil {
		e.t.Fatalf("read hash: %v", err)
	}
	return hash
}

func (e *ssoEnv) createAPIKey(familyID, userID, name string) string {
	e.t.Helper()
	lease, err := e.pool.Acquire(familyID)
	if err != nil {
		e.t.Fatalf("acquire family %s: %v", familyID, err)
	}
	defer func() { _ = lease.Release() }()
	store, err := auth.NewFamilyStore(lease.DB, familyID)
	if err != nil {
		e.t.Fatalf("family store: %v", err)
	}
	_, key, err := store.CreateAPIKey(e.t.Context(), userID, name)
	if err != nil {
		e.t.Fatalf("create api key: %v", err)
	}
	return key
}

func (e *ssoEnv) do(method, target, body string, mutate func(*http.Request)) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, bytes.NewBufferString(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if mutate != nil {
		mutate(req)
	}
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec
}

func (e *ssoEnv) count(familyID, table string) int {
	e.t.Helper()
	lease, err := e.pool.Acquire(familyID)
	if err != nil {
		e.t.Fatalf("acquire family %s: %v", familyID, err)
	}
	defer func() { _ = lease.Release() }()
	var n int
	if err := lease.DB.QueryRow(`SELECT COUNT(1) FROM ` + table).Scan(&n); err != nil {
		e.t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func (e *ssoEnv) sessionCount() int {
	e.t.Helper()
	fams, err := e.control.ListFamilies(e.t.Context())
	if err != nil {
		e.t.Fatalf("list families: %v", err)
	}
	total := 0
	for _, f := range fams {
		total += e.count(f.ID, "sessions")
	}
	return total
}

func (e *ssoEnv) familyCount() int {
	e.t.Helper()
	entries, err := os.ReadDir(filepath.Join(e.dataDir, "families"))
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		e.t.Fatalf("read families dir: %v", err)
	}
	return len(entries)
}

func (e *ssoEnv) status() map[string]any {
	e.t.Helper()
	var out map[string]any
	if err := json.Unmarshal(e.do("GET", "/api/v1/auth/status", "", nil).Body.Bytes(), &out); err != nil {
		e.t.Fatalf("decode status: %v", err)
	}
	return out
}

func findCookie(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// ssoStart is one started sign-in as the browser sees it: the provider
// redirect parameters and the binding cookie.
type ssoStart struct {
	authURL *url.URL
	state   string
	cookie  *http.Cookie
	code    string
}

// start begins a sign-in, checks the authorization request and has the mock
// provider grant a code for it.
func (e *ssoEnv) start() ssoStart {
	e.t.Helper()
	rec := e.do("GET", "/api/v1/auth/sso/start", "", nil)
	if rec.Code != http.StatusFound || rec.Header().Get("Cache-Control") != "no-store" {
		e.t.Fatalf("sso start = %d cache-control=%q: %s", rec.Code, rec.Header().Get("Cache-Control"), rec.Body.String())
	}
	u, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		e.t.Fatalf("parse start redirect: %v", err)
	}
	q := u.Query()
	if got := u.Scheme + "://" + u.Host + u.Path; got != e.idp.srv.URL+"/authorize" {
		e.t.Fatalf("start redirects to %q", got)
	}
	if q.Get("client_id") != mockClientID || q.Get("redirect_uri") != mockRedirectURL || q.Get("response_type") != "code" {
		e.t.Fatalf("unexpected authorization request: %v", q)
	}
	if q.Get("code_challenge_method") != "S256" || len(q.Get("code_challenge")) != 43 || len(q.Get("state")) < 32 {
		e.t.Fatalf("authorization request lacks S256 PKCE or state: %v", q)
	}
	cookie := e.attemptCookie(rec)
	if strings.Contains(u.RawQuery, cookie.Value) {
		e.t.Fatal("browser binding cookie leaked into the authorization URL")
	}
	return ssoStart{
		authURL: u,
		state:   q.Get("state"),
		cookie:  cookie,
		code:    e.idp.authorize(q.Get("code_challenge"), q.Get("nonce")),
	}
}

// attemptCookie returns the short-lived browser-binding cookie set by start.
func (e *ssoEnv) attemptCookie(rec *httptest.ResponseRecorder) *http.Cookie {
	e.t.Helper()
	cookie := findCookie(rec, ssoAttemptCookieName)
	if cookie == nil || cookie.Value == "" || !cookie.HttpOnly || !cookie.Secure ||
		cookie.SameSite != http.SameSiteLaxMode || cookie.MaxAge <= 0 {
		e.t.Fatalf("unexpected sso attempt cookie: %+v", cookie)
	}
	return cookie
}

func (e *ssoEnv) callback(q url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
	return e.do("GET", "/api/v1/auth/sso/callback?"+q.Encode(), "", func(r *http.Request) {
		if cookie != nil {
			r.AddCookie(cookie)
		}
	})
}

func (e *ssoEnv) finish(s ssoStart) *httptest.ResponseRecorder {
	return e.callback(url.Values{"state": {s.state}, "code": {s.code}}, s.cookie)
}

// signIn runs a complete sign-in and returns the callback response.
func (e *ssoEnv) signIn() *httptest.ResponseRecorder {
	e.t.Helper()
	return e.finish(e.start())
}

// signedInUser asserts a successful callback and returns the user that the
// new session cookie resolves to on /auth/me.
func (e *ssoEnv) signedInUser(rec *httptest.ResponseRecorder) userPayload {
	e.t.Helper()
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" || rec.Header().Get("Cache-Control") != "no-store" {
		e.t.Fatalf("callback = %d to %q cache-control=%q: %s", rec.Code, rec.Header().Get("Location"), rec.Header().Get("Cache-Control"), rec.Body.String())
	}
	session := findCookie(rec, auth.SessionCookieName)
	if session == nil || session.Value == "" || !session.HttpOnly || !session.Secure || !strings.HasPrefix(session.Value, "f.") {
		e.t.Fatalf("unexpected session cookie: %+v", session)
	}
	if c := findCookie(rec, ssoAttemptCookieName); c == nil || c.MaxAge >= 0 {
		e.t.Fatalf("sso attempt cookie not cleared: %+v", c)
	}
	me := e.do("GET", "/api/v1/auth/me", "", func(r *http.Request) { r.AddCookie(session) })
	if me.Code != http.StatusOK {
		e.t.Fatalf("auth/me = %d: %s", me.Code, me.Body.String())
	}
	var u userPayload
	if err := json.Unmarshal(me.Body.Bytes(), &u); err != nil {
		e.t.Fatalf("decode me: %v", err)
	}
	return u
}

// expectRejected asserts a failed SSO start or callback: 303 See Other to
// /?sso_error=<code>, Cache-Control: no-store, no session cookie or row, and no
// provider payload, code or token in Location or body.
func (e *ssoEnv) expectRejected(rec *httptest.ResponseRecorder, wantCode string, wantSessions int) {
	e.t.Helper()
	if rec.Code != http.StatusSeeOther {
		e.t.Fatalf("sso failure = %d, want %d: %s", rec.Code, http.StatusSeeOther, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		e.t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	loc := rec.Header().Get("Location")
	u, err := url.Parse(loc)
	if err != nil || u.Path != "/" || u.Query().Get("sso_error") != wantCode || len(u.Query()) != 1 {
		e.t.Fatalf("Location = %q, want /?sso_error=%s", loc, wantCode)
	}
	if c := findCookie(rec, auth.SessionCookieName); c != nil {
		e.t.Fatalf("failed sso set a session cookie: %+v", c)
	}
	if got := e.sessionCount(); got != wantSessions {
		e.t.Fatalf("sessions = %d, want %d", got, wantSessions)
	}
	body := rec.Body.String()
	for _, secret := range []string{mockSecretPayload, "mock-code", "mock-access-token"} {
		if strings.Contains(loc, secret) || strings.Contains(body, secret) {
			e.t.Fatalf("failed sso leaked %q in location=%q body=%q", secret, loc, body)
		}
	}
}

func TestSSODiscoveryLinksAndKeepsIdentityAcrossEmailChange(t *testing.T) {
	t.Parallel()
	e := newSSOEnv(t, true, auth.SSOPolicy{AllowEmailLinking: true, AllowProvisioning: true})

	admin := e.setupAdmin()
	reader := e.addMember(admin.FamilyID, "reader@example.test", "Reader One", "reader-pass-123")

	s := e.start()
	if s.authURL.Query().Get("nonce") == "" || !strings.Contains(s.authURL.Query().Get("scope"), "openid") {
		t.Fatalf("discovery authorization request lacks nonce or openid scope: %v", s.authURL.Query())
	}
	u := e.signedInUser(e.finish(s))
	if u.ID != reader.ID || u.FamilyID != admin.FamilyID || u.Email != "reader@example.test" || u.DisplayName != "Reader One" || u.Role != "member" {
		t.Fatalf("unexpected linked user: %+v", u)
	}

	// The consumed state cannot be replayed, even with the right cookie.
	e.expectRejected(e.finish(s), "expired", 2)

	// An empty password still cannot authenticate via local password login.
	login := e.do("POST", "/api/v1/auth/login", `{"email":"reader@example.test","password":""}`, nil)
	if login.Code != http.StatusUnauthorized {
		t.Fatalf("empty password login = %d", login.Code)
	}

	// The same subject keeps its account when the provider email changes,
	// even to an address owned by another local account.
	e.idp.set(func(m *mockIDP) { m.claims["email"] = adminEmail })
	again := e.signedInUser(e.signIn())
	if again.ID != u.ID || again.Email != "reader@example.test" || again.Role != "member" {
		t.Fatalf("repeat login resolved to %+v, want %+v", again, u)
	}

	// Unknown emails are denied rather than provisioned even when provisioning is configured.
	e.idp.set(func(m *mockIDP) { m.claims["sub"], m.claims["email"] = "stranger", "stranger@example.test" })
	e.expectRejected(e.signIn(), "not_permitted", 3)

	if e.count(admin.FamilyID, "users") != 2 || e.count(admin.FamilyID, "sso_identities") != 1 || e.familyCount() != 1 {
		t.Fatalf("users=%d identities=%d families=%d", e.count(admin.FamilyID, "users"), e.count(admin.FamilyID, "sso_identities"), e.familyCount())
	}
}

// Before the initial local admin exists, SSO is not offered and cannot sign in.
func TestSSOPreSetupCannotSignIn(t *testing.T) {
	t.Parallel()
	e := newSSOEnv(t, true, auth.SSOPolicy{AllowEmailLinking: true, AllowProvisioning: true})
	if st := e.status(); st["sso_enabled"] != false || st["sso_label"] != "" || st["sso_auto_redirect"] != false {
		t.Fatalf("status before setup: %v", st)
	}
	e.expectRejected(e.do("GET", "/api/v1/auth/sso/start", "", nil), "setup_required", 0)
	e.expectRejected(e.callback(url.Values{"state": {"x"}, "code": {"y"}}, nil), "setup_required", 0)
	if e.familyCount() != 0 {
		t.Fatal("pre-setup sso created a family")
	}

	e.setupAdmin()
	if st := e.status(); st["sso_enabled"] != true || st["sso_label"] != "SSO" || st["sso_auto_redirect"] != false {
		t.Fatalf("status after setup: %v", st)
	}
}

func TestSSOExplicitEndpointsLinkExistingAccount(t *testing.T) {
	t.Parallel()
	e := newSSOEnv(t, false, auth.SSOPolicy{AllowEmailLinking: true})

	// Local setup, password login and API keys keep working with SSO enabled.
	setup := e.do("POST", "/api/v1/auth/setup",
		`{"email":"admin@example.test","display_name":"Admin","password":"password123"}`, nil)
	if setup.Code != http.StatusCreated {
		t.Fatalf("setup = %d: %s", setup.Code, setup.Body.String())
	}
	admin := e.signedInLocal(setup)
	hashBefore := e.passwordHash(admin.FamilyID, admin.ID)

	e.idp.set(func(m *mockIDP) {
		m.claims = map[string]any{"sub": "legacy-42", "email": "ADMIN@example.test", "email_verified": true, "name": "Provider Name", "groups": []string{"family"}}
	})
	s := e.start()
	if s.authURL.Query().Has("nonce") {
		t.Fatal("explicit endpoints should not send an OIDC nonce")
	}
	linked := e.signedInUser(e.finish(s))
	if linked.ID != admin.ID || linked.FamilyID != admin.FamilyID || linked.Role != "admin" || linked.DisplayName != "Admin" {
		t.Fatalf("linked user = %+v, want unchanged admin %+v", linked, admin)
	}
	if e.idp.tokenCallCount() != 1 {
		t.Fatalf("token endpoint calls = %d, want 1", e.idp.tokenCallCount())
	}
	if hashAfter := e.passwordHash(admin.FamilyID, admin.ID); hashAfter != hashBefore {
		t.Fatal("linking changed the local password hash")
	}

	login := e.do("POST", "/api/v1/auth/login", `{"email":"admin@example.test","password":"password123"}`, nil)
	if login.Code != http.StatusOK {
		t.Fatalf("password login after linking = %d", login.Code)
	}
	apiKey := e.createAPIKey(admin.FamilyID, admin.ID, "CLI")
	me := e.do("GET", "/api/v1/auth/me", "", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+apiKey) })
	if me.Code != http.StatusOK {
		e.t.Fatalf("api key auth/me = %d", me.Code)
	}
	sessions := e.sessionCount()

	// A different subject claiming the already-linked email is a conflict.
	e.idp.set(func(m *mockIDP) { m.claims["sub"] = "someone-else" })
	e.expectRejected(e.signIn(), "not_permitted", sessions)

	// Unknown email: provisioning is never performed on the routed browser path.
	e.idp.set(func(m *mockIDP) { m.claims["email"] = "stranger@example.test" })
	e.expectRejected(e.signIn(), "not_permitted", sessions)
	if e.count(admin.FamilyID, "users") != 1 || e.count(admin.FamilyID, "sso_identities") != 1 {
		t.Fatalf("users=%d identities=%d", e.count(admin.FamilyID, "users"), e.count(admin.FamilyID, "sso_identities"))
	}
}

// signedInLocal returns the user for the session cookie of a local setup/login response.
func (e *ssoEnv) signedInLocal(rec *httptest.ResponseRecorder) userPayload {
	e.t.Helper()
	session := findCookie(rec, auth.SessionCookieName)
	if session == nil {
		e.t.Fatal("no local session cookie")
	}
	me := e.do("GET", "/api/v1/auth/me", "", func(r *http.Request) { r.AddCookie(session) })
	if me.Code != http.StatusOK {
		e.t.Fatalf("authenticate local session: auth/me = %d: %s", me.Code, me.Body.String())
	}
	var u userPayload
	if err := json.Unmarshal(me.Body.Bytes(), &u); err != nil {
		e.t.Fatalf("decode local user: %v", err)
	}
	return u
}

func TestSSOStateAndBrowserBinding(t *testing.T) {
	t.Parallel()
	e := newSSOEnv(t, false, auth.SSOPolicy{AllowEmailLinking: true, AllowProvisioning: true})
	admin := e.setupAdmin()
	e.addMember(admin.FamilyID, "reader@example.test", "Reader One", "reader-pass-123")
	now := time.Now()
	e.router.base.ssoAttempts.now = func() time.Time { return now }
	withCode := func(s ssoStart, state string) url.Values {
		return url.Values{"state": {state}, "code": {s.code}}
	}

	s := e.start()
	e.expectRejected(e.callback(url.Values{"code": {s.code}}, s.cookie), "expired", 1)
	e.expectRejected(e.callback(withCode(s, "not-a-real-state"), s.cookie), "expired", 1)

	// No attempt cookie, or a tampered one: rejected.
	e.expectRejected(e.callback(withCode(s, s.state), nil), "expired", 1)
	tampered := *s.cookie
	raw, _ := base64.RawURLEncoding.DecodeString(tampered.Value)
	raw[len(raw)-1] ^= 1
	tampered.Value = base64.RawURLEncoding.EncodeToString(raw)
	e.expectRejected(e.callback(withCode(s, s.state), &tampered), "expired", 1)
	// A cookie sealed by another server (or before a restart) is rejected.
	foreign := newSSOAttempts()
	foreignValue := foreign.seal(ssoAttempt{State: s.state, PKCEVerifier: "v", Nonce: "n"})
	e.expectRejected(e.callback(withCode(s, s.state), &http.Cookie{Name: ssoAttemptCookieName, Value: foreignValue}), "expired", 1)

	// A state started by one browser cannot be finished by another.
	victim, attacker := e.start(), e.start()
	e.expectRejected(e.callback(withCode(attacker, attacker.state), victim.cookie), "expired", 1)

	if e.idp.tokenCallCount() != 0 {
		t.Fatalf("rejected attempts reached the token endpoint %d times", e.idp.tokenCallCount())
	}
	if e.count(admin.FamilyID, "users") != 2 {
		t.Fatalf("users = %d, want 2", e.count(admin.FamilyID, "users"))
	}

	// A rejected attempt with a valid cookie can still be finished; once
	// redeemed, replaying the cookie is rejected before the token endpoint.
	e.signedInUser(e.finish(s))
	e.expectRejected(e.finish(s), "expired", 2)

	// Expired attempts are rejected.
	expired := e.start()
	now = now.Add(ssoAttemptTTL + time.Second)
	e.expectRejected(e.finish(expired), "expired", 2)
	if e.idp.tokenCallCount() != 1 {
		t.Fatalf("token endpoint calls = %d, want only the one successful exchange", e.idp.tokenCallCount())
	}
}

func TestSSOStartFloodKeepsFreshSignInWorking(t *testing.T) {
	t.Parallel()
	e := newSSOEnv(t, false, auth.SSOPolicy{AllowEmailLinking: true, AllowProvisioning: true})
	admin := e.setupAdmin()
	e.addMember(admin.FamilyID, "reader@example.test", "Reader One", "reader-pass-123")
	for i := range 1100 {
		rec := e.do("GET", "/api/v1/auth/sso/start", "", nil)
		if rec.Code != http.StatusFound {
			t.Fatalf("flood start %d = %d: %s", i, rec.Code, rec.Header().Get("Location"))
		}
		if i == 0 {
			if c := e.attemptCookie(rec); len(c.String()) > 1024 {
				t.Fatalf("attempt cookie is %d bytes", len(c.String()))
			}
		}
	}
	if len(e.router.base.ssoAttempts.spent) != 0 {
		t.Fatalf("unexchanged starts filled the spent set: %d", len(e.router.base.ssoAttempts.spent))
	}
	e.signedInUser(e.signIn())
}

func TestSSOSpentAttemptsAreBounded(t *testing.T) {
	t.Parallel()
	a := newSSOAttempts()
	now := time.Now()
	a.now = func() time.Time { return now }
	exp := now.Add(ssoAttemptTTL).Unix()
	for i := range ssoMaxSpent + 10 {
		if !a.spend(ssoAttempt{State: fmt.Sprintf("state-%d", i), Expires: exp}) {
			t.Fatalf("fresh attempt %d reported spent", i)
		}
	}
	if len(a.spent) != ssoMaxSpent {
		t.Fatalf("spent set grew to %d", len(a.spent))
	}
	last := ssoAttempt{State: fmt.Sprintf("state-%d", ssoMaxSpent+9), Expires: exp}
	if a.spend(last) {
		t.Fatal("concurrent replay of a spent attempt accepted")
	}
	now = now.Add(ssoAttemptTTL + time.Second)
	if !a.spend(ssoAttempt{State: "after-expiry", Expires: now.Add(ssoAttemptTTL).Unix()}) || len(a.spent) != 1 {
		t.Fatalf("expired spent attempts were not pruned: %d", len(a.spent))
	}
}

func TestSSOCallbackRevokesPriorSession(t *testing.T) {
	t.Parallel()
	e := newSSOEnv(t, false, auth.SSOPolicy{AllowEmailLinking: true, AllowProvisioning: true})
	admin := e.setupAdmin()
	e.addMember(admin.FamilyID, "reader@example.test", "Reader One", "reader-pass-123")
	first := findCookie(e.signIn(), auth.SessionCookieName)
	s := e.start()
	rec := e.do("GET", "/api/v1/auth/sso/callback?"+url.Values{"state": {s.state}, "code": {s.code}}.Encode(), "", func(r *http.Request) {
		r.AddCookie(s.cookie)
		r.AddCookie(first)
	})
	e.signedInUser(rec)
	if me := e.do("GET", "/api/v1/auth/me", "", func(r *http.Request) { r.AddCookie(first) }); me.Code != http.StatusUnauthorized {
		t.Fatalf("prior session after sso re-login: auth/me = %d", me.Code)
	}
	if got := e.sessionCount(); got != 2 {
		t.Fatalf("sessions = %d, want 2 (admin setup + current sso)", got)
	}
}

func TestSSOCallbackFailuresCreateNoSession(t *testing.T) {
	t.Parallel()
	otherKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	idToken := func(fn func(map[string]any)) func(*mockIDP) {
		return func(m *mockIDP) { m.mutateIDToken = fn }
	}
	claim := func(key string, value any) func(*mockIDP) {
		return func(m *mockIDP) {
			if value == nil {
				delete(m.claims, key)
				return
			}
			m.claims[key] = value
		}
	}
	tooManyGroups := make([]string, 256)
	for i := range tooManyGroups {
		tooManyGroups[i] = "g"
	}
	tooManyGroups[255] = "admin"
	oversizedUserInfo, err := json.Marshal(map[string]any{
		"sub":            "sub-1",
		"email":          "reader@example.test",
		"email_verified": true,
		"name":           "Reader One",
		"padding":        strings.Repeat("a", 1<<20),
	})
	if err != nil {
		t.Fatalf("marshal oversized userinfo: %v", err)
	}
	validUserInfo := `{"sub":"sub-1","email":"reader@example.test","email_verified":true,"name":"Reader One"}`
	cases := []struct {
		name       string
		discovery  bool
		trustAdmin bool
		mock       func(*mockIDP)
		query      func(ssoStart) url.Values // nil: normal state + code
		want       string
		wantToken  bool // token endpoint must have been reached
	}{
		{name: "consent denied", discovery: true, want: "cancelled",
			query: func(s ssoStart) url.Values {
				return url.Values{"state": {s.state}, "error": {"access_denied"}, "error_description": {mockSecretPayload}}
			}},
		{name: "missing code", want: "expired",
			query: func(s ssoStart) url.Values { return url.Values{"state": {s.state}} }},
		{name: "unknown code", want: "provider", wantToken: true,
			query: func(s ssoStart) url.Values { return url.Values{"state": {s.state}, "code": {"forged"}} }},
		{name: "token endpoint error", discovery: true, want: "provider", wantToken: true,
			mock: func(m *mockIDP) { m.tokenStatus = http.StatusInternalServerError }},
		{name: "userinfo error", discovery: true, want: "provider", wantToken: true,
			mock: func(m *mockIDP) { m.userInfoStatus = http.StatusInternalServerError }},
		{name: "userinfo not json", want: "provider", wantToken: true,
			mock: func(m *mockIDP) { m.userInfoBody = "<html>" + mockSecretPayload }},
		{name: "userinfo oversized", want: "provider", wantToken: true,
			mock: func(m *mockIDP) { m.userInfoBody = string(oversizedUserInfo) }},
		{name: "userinfo trailing garbage", want: "provider", wantToken: true,
			mock: func(m *mockIDP) { m.userInfoBody = validUserInfo + "{garbage" }},
		{name: "userinfo second object", want: "provider", wantToken: true,
			mock: func(m *mockIDP) { m.userInfoBody = validUserInfo + validUserInfo }},
		{name: "userinfo over-cap whitespace", want: "provider", wantToken: true,
			mock: func(m *mockIDP) { m.userInfoBody = validUserInfo + strings.Repeat(" ", 1<<20) }},
		{name: "missing id token", discovery: true, want: "rejected", wantToken: true,
			mock: func(m *mockIDP) { m.issueIDToken = false }},
		{name: "id token bad signature", discovery: true, want: "rejected", wantToken: true,
			mock: func(m *mockIDP) { m.signKey = otherKey }},
		{name: "id token wrong audience", discovery: true, want: "rejected", wantToken: true,
			mock: idToken(func(c map[string]any) { c["aud"] = "another-client" })},
		{name: "id token wrong issuer", discovery: true, want: "rejected", wantToken: true,
			mock: idToken(func(c map[string]any) { c["iss"] = "https://evil.example.test" })},
		{name: "id token expired", discovery: true, want: "rejected", wantToken: true,
			mock: idToken(func(c map[string]any) { c["exp"] = time.Now().Add(-time.Hour).Unix() })},
		{name: "id token wrong nonce", discovery: true, want: "rejected", wantToken: true,
			mock: idToken(func(c map[string]any) { c["nonce"] = "replayed-nonce" })},
		{name: "id token missing nonce", discovery: true, want: "rejected", wantToken: true,
			mock: idToken(func(c map[string]any) { delete(c, "nonce") })},
		{name: "userinfo subject mismatch", discovery: true, want: "rejected", wantToken: true,
			mock: idToken(func(c map[string]any) { c["sub"] = "a-different-subject" })},
		{name: "missing sub", want: "rejected", wantToken: true, mock: claim("sub", nil)},
		{name: "blank sub", want: "rejected", wantToken: true, mock: claim("sub", "  ")},
		{name: "missing email", want: "rejected", wantToken: true, mock: claim("email", nil)},
		{name: "invalid email", want: "rejected", wantToken: true, mock: claim("email", "not-an-email")},
		{name: "email not verified", want: "rejected", wantToken: true, mock: claim("email_verified", false)},
		{name: "email_verified absent", want: "rejected", wantToken: true, mock: claim("email_verified", nil)},
		{name: "missing name", want: "rejected", wantToken: true, mock: claim("name", nil)},
		{name: "blank name", want: "rejected", wantToken: true, mock: claim("name", " ")},
		{name: "trusted oversized group", trustAdmin: true, want: "rejected", wantToken: true, mock: claim("groups", []string{strings.Repeat("g", 256)})},
		{name: "trusted too many groups", trustAdmin: true, want: "rejected", wantToken: true, mock: claim("groups", tooManyGroups)},
		{name: "trusted string groups", trustAdmin: true, want: "rejected", wantToken: true, mock: claim("groups", mockSecretPayload)},
		{name: "trusted numeric groups", trustAdmin: true, want: "rejected", wantToken: true, mock: claim("groups", 42)},
		{name: "trusted object groups", trustAdmin: true, want: "rejected", wantToken: true, mock: claim("groups", map[string]any{"admin": true})},
		{name: "trusted mixed groups", trustAdmin: true, want: "rejected", wantToken: true, mock: claim("groups", []any{"admin", 42})},
		{name: "trusted null group element", trustAdmin: true, want: "rejected", wantToken: true, mock: claim("groups", []any{"admin", nil})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Permissive policy: every rejection below is due to the callback itself.
			e := newSSOEnv(t, tc.discovery, auth.SSOPolicy{AllowEmailLinking: true, AllowProvisioning: true, TrustAdminRole: tc.trustAdmin})
			admin := e.setupAdmin()
			if tc.mock != nil {
				e.idp.set(tc.mock)
			}
			s := e.start()
			q := url.Values{"state": {s.state}, "code": {s.code}}
			if tc.query != nil {
				q = tc.query(s)
			}
			e.expectRejected(e.callback(q, s.cookie), tc.want, 1)
			if reached := e.idp.tokenCallCount() > 0; reached != tc.wantToken {
				t.Fatalf("token endpoint reached = %v, want %v", reached, tc.wantToken)
			}
			if e.count(admin.FamilyID, "users") != 1 || e.count(admin.FamilyID, "sso_identities") != 0 {
				t.Fatalf("users=%d identities=%d", e.count(admin.FamilyID, "users"), e.count(admin.FamilyID, "sso_identities"))
			}
		})
	}
}

func TestSSOUntrustedMalformedGroupsAllowSignIn(t *testing.T) {
	t.Parallel()
	tooManyGroups := make([]string, 256)
	for i := range tooManyGroups {
		tooManyGroups[i] = "g"
	}
	tooManyGroups[255] = "admin"
	cases := []struct {
		name      string
		discovery bool
		groups    any
	}{
		{name: "oversized group", discovery: true, groups: []string{"admin", strings.Repeat("g", 256)}},
		{name: "too many groups", discovery: false, groups: tooManyGroups},
		{name: "string groups", discovery: true, groups: "admin"},
		{name: "numeric groups", discovery: false, groups: 42},
		{name: "object groups", discovery: true, groups: map[string]any{"admin": true}},
		{name: "mixed groups", discovery: false, groups: []any{"admin", 42}},
		{name: "null group element", discovery: true, groups: []any{"admin", nil}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newSSOEnv(t, tc.discovery, auth.SSOPolicy{AllowEmailLinking: true, AllowProvisioning: true})
			admin := e.setupAdmin()
			e.addMember(admin.FamilyID, "reader@example.test", "Reader One", "reader-pass-123")
			e.idp.set(func(m *mockIDP) { m.claims["groups"] = tc.groups })
			u := e.signedInUser(e.signIn())
			if u.Email != "reader@example.test" || u.Role != "member" {
				t.Fatalf("untrusted %s produced %+v, want member reader@example.test", tc.name, u)
			}
			if e.count(admin.FamilyID, "users") != 2 || e.count(admin.FamilyID, "sso_identities") != 1 {
				t.Fatalf("users=%d identities=%d, want 2 and 1", e.count(admin.FamilyID, "users"), e.count(admin.FamilyID, "sso_identities"))
			}
		})
	}
}

func TestSSOPolicyDefaultsAndNoProvisioning(t *testing.T) {
	t.Parallel()
	e := newSSOEnv(t, true, auth.SSOPolicy{})
	admin := e.setupAdmin()
	reader := e.addMember(admin.FamilyID, "reader@example.test", "Reader One", "reader-pass-123")

	// Unset policy: neither provisioning nor email linking happens.
	e.expectRejected(e.signIn(), "not_permitted", 1)
	e.idp.set(func(m *mockIDP) { m.claims["email"] = adminEmail })
	e.expectRejected(e.signIn(), "not_permitted", 1)
	if e.count(admin.FamilyID, "users") != 2 || e.count(admin.FamilyID, "sso_identities") != 0 {
		t.Fatalf("users=%d identities=%d", e.count(admin.FamilyID, "users"), e.count(admin.FamilyID, "sso_identities"))
	}

	// Provisioning alone neither links an existing account nor provisions an unknown email.
	strict := e.router
	e.router = e.newRouter(true, auth.SSOPolicy{AllowProvisioning: true})
	e.idp.set(func(m *mockIDP) { m.claims["email"] = "reader@example.test" })
	e.expectRejected(e.signIn(), "not_permitted", 1)
	e.idp.set(func(m *mockIDP) { m.claims["sub"], m.claims["email"] = "stranger", "stranger@example.test" })
	e.expectRejected(e.signIn(), "not_permitted", 1)
	if e.count(admin.FamilyID, "users") != 2 || e.count(admin.FamilyID, "sso_identities") != 0 || e.familyCount() != 1 {
		t.Fatalf("users=%d identities=%d families=%d", e.count(admin.FamilyID, "users"), e.count(admin.FamilyID, "sso_identities"), e.familyCount())
	}

	// Trusted admin group membership neither provisions unknown accounts nor elevates a linked member.
	e.router = e.newRouter(true, auth.SSOPolicy{AllowEmailLinking: true, AllowProvisioning: true, TrustAdminRole: true})
	e.idp.set(func(m *mockIDP) {
		m.claims = map[string]any{"sub": "boss", "email": "boss@example.test", "email_verified": true, "name": "Boss", "groups": []string{"admin", "family"}}
	})
	e.expectRejected(e.signIn(), "not_permitted", 1)
	e.idp.set(func(m *mockIDP) {
		m.claims = map[string]any{"sub": "reader-sub", "email": "reader@example.test", "email_verified": true, "name": "Reader One", "groups": []string{"admin", "family"}}
	})
	linked := e.signedInUser(e.signIn())
	if linked.ID != reader.ID || linked.Role != "member" {
		t.Fatalf("trusted provider admin group changed linked user: %+v", linked)
	}

	// Identities that are already mapped keep signing in under the default policy.
	e.router = strict
	e.idp.set(func(m *mockIDP) {
		m.claims = map[string]any{"sub": "reader-sub", "email": "renamed@example.test", "email_verified": true, "name": "Reader One"}
	})
	if u := e.signedInUser(e.signIn()); u.ID != reader.ID || u.Role != "member" {
		t.Fatalf("mapped identity resolved to %+v, want %+v", u, reader)
	}
}

func TestSSODisabledRejectsAndKeepsLocalAuth(t *testing.T) {
	t.Parallel()
	e := newSSOEnv(t, false, auth.SSOPolicy{})
	e.router = e.routerWith(nil)

	check := func() {
		t.Helper()
		if st := e.status(); st["sso_enabled"] != false || st["sso_label"] != "" || st["sso_auto_redirect"] != false {
			t.Fatalf("status with sso disabled: %v", st)
		}
		e.expectRejected(e.do("GET", "/api/v1/auth/sso/start", "", nil), "disabled", e.sessionCount())
		e.expectRejected(e.callback(url.Values{"state": {"x"}, "code": {"y"}}, nil), "disabled", e.sessionCount())
	}
	check()

	setup := e.do("POST", "/api/v1/auth/setup",
		`{"email":"admin@example.test","display_name":"Admin","password":"password123"}`, nil)
	if setup.Code != http.StatusCreated {
		t.Fatalf("setup = %d: %s", setup.Code, setup.Body.String())
	}
	admin := e.signedInLocal(setup)
	login := e.do("POST", "/api/v1/auth/login", `{"email":"admin@example.test","password":"password123"}`, nil)
	if login.Code != http.StatusOK || findCookie(login, auth.SessionCookieName) == nil {
		t.Fatalf("login = %d: %s", login.Code, login.Body.String())
	}
	apiKey := e.createAPIKey(admin.FamilyID, admin.ID, "CLI")
	me := e.do("GET", "/api/v1/auth/me", "", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+apiKey) })
	if me.Code != http.StatusOK {
		t.Fatalf("api key auth/me = %d", me.Code)
	}
	check()
}

func TestSSOStartFailuresAndLabel(t *testing.T) {
	t.Parallel()
	e := newSSOEnv(t, true, auth.SSOPolicy{})
	provider, err := auth.NewSSOProvider(auth.SSOConfig{
		ClientID:     mockClientID,
		ClientSecret: mockClientSecret,
		RedirectURL:  mockRedirectURL,
		IssuerURL:    e.idp.srv.URL,
		Label:        "  Authentik  ",
		Transport:    e.idp.srv.Client().Transport,
	})
	if err != nil {
		t.Fatalf("new sso provider: %v", err)
	}
	e.router = e.routerWith(provider)

	if st := e.status(); st["sso_enabled"] != false || st["sso_label"] != "" || st["sso_auto_redirect"] != false {
		t.Fatalf("status before setup: %v", st)
	}
	e.setupAdmin()
	if st := e.status(); st["sso_enabled"] != true || st["sso_label"] != "Authentik" || st["sso_auto_redirect"] != false {
		t.Fatalf("status after setup: %v", st)
	}

	// Discovery failure during start redirects with provider.
	closedIDP := newMockIDP(t)
	closedIDP.srv.Close()
	failingProvider, err := auth.NewSSOProvider(auth.SSOConfig{
		ClientID:     mockClientID,
		ClientSecret: mockClientSecret,
		RedirectURL:  mockRedirectURL,
		IssuerURL:    closedIDP.srv.URL,
		Transport:    closedIDP.srv.Client().Transport,
	})
	if err != nil {
		t.Fatalf("new failing provider: %v", err)
	}
	e.router = e.routerWith(failingProvider)
	e.expectRejected(e.do("GET", "/api/v1/auth/sso/start", "", nil), "provider", 1)
}

func TestSSORollsBackLinkOnIdentityInsertFailure(t *testing.T) {
	t.Parallel()
	e := newSSOEnv(t, true, auth.SSOPolicy{AllowEmailLinking: true})
	admin := e.setupAdmin()
	reader := e.addMember(admin.FamilyID, "reader@example.test", "Reader One", "reader-pass-123")

	const trigger = `CREATE TRIGGER fail_sso_identity_insert
		BEFORE INSERT ON sso_identities
		BEGIN
			SELECT RAISE(ABORT, 'sso identity insert failed');
		END`
	e.execFamily(admin.FamilyID, trigger)

	e.expectRejected(e.signIn(), "failed", 1)
	if users, identities := e.count(admin.FamilyID, "users"), e.count(admin.FamilyID, "sso_identities"); users != 2 || identities != 0 {
		t.Fatalf("after failed insert: users=%d identities=%d, want 2 and 0", users, identities)
	}

	e.execFamily(admin.FamilyID, `DROP TRIGGER fail_sso_identity_insert`)

	u := e.signedInUser(e.signIn())
	if u.ID != reader.ID || u.Email != "reader@example.test" || u.DisplayName != "Reader One" || u.Role != "member" {
		t.Fatalf("unexpected linked user after retry: %+v", u)
	}
	if users, identities, sessions := e.count(admin.FamilyID, "users"), e.count(admin.FamilyID, "sso_identities"), e.sessionCount(); users != 2 || identities != 1 || sessions != 2 {
		t.Fatalf("after retry: users=%d identities=%d sessions=%d, want 2, 1, 2", users, identities, sessions)
	}
}

func TestSSOAutoRedirectStatusGatingAndFallbackAuth(t *testing.T) {
	t.Parallel()
	e := newSSOEnv(t, true, auth.SSOPolicy{})
	newProvider := func(autoRedirect bool) *auth.SSOProvider {
		t.Helper()
		p, err := auth.NewSSOProvider(auth.SSOConfig{
			ClientID:     mockClientID,
			ClientSecret: mockClientSecret,
			RedirectURL:  mockRedirectURL,
			IssuerURL:    e.idp.srv.URL,
			AutoRedirect: autoRedirect,
			Transport:    e.idp.srv.Client().Transport,
		})
		if err != nil {
			t.Fatalf("new sso provider: %v", err)
		}
		return p
	}

	// Pre-setup: sso_auto_redirect must stay false even when opted in.
	e.router = e.routerWith(newProvider(true))
	if st := e.status(); st["needs_setup"] != true || st["sso_enabled"] != false || st["sso_auto_redirect"] != false || st["sso_label"] != "" {
		t.Fatalf("pre-setup status with auto-redirect: %v", st)
	}

	// After local admin setup: sso_auto_redirect turns true when opted in.
	setup := e.do("POST", "/api/v1/auth/setup",
		`{"email":"admin@example.test","display_name":"Admin","password":"password123"}`, nil)
	if setup.Code != http.StatusCreated {
		t.Fatalf("setup = %d: %s", setup.Code, setup.Body.String())
	}
	admin := e.signedInLocal(setup)
	if st := e.status(); st["needs_setup"] != false || st["sso_enabled"] != true || st["sso_auto_redirect"] != true || st["sso_label"] != "SSO" {
		t.Fatalf("post-setup status with auto-redirect: %v", st)
	}

	// Local password login and Bearer API keys remain usable.
	login := e.do("POST", "/api/v1/auth/login", `{"email":"admin@example.test","password":"password123"}`, nil)
	if login.Code != http.StatusOK || findCookie(login, auth.SessionCookieName) == nil {
		t.Fatalf("password login with auto-redirect = %d: %s", login.Code, login.Body.String())
	}
	apiKey := e.createAPIKey(admin.FamilyID, admin.ID, "CLI")
	me := e.do("GET", "/api/v1/auth/me", "", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+apiKey) })
	if me.Code != http.StatusOK {
		t.Fatalf("api key auth/me with auto-redirect = %d: %s", me.Code, me.Body.String())
	}

	// Opt-in disabled (default): sso_enabled is true, sso_auto_redirect is false.
	e.router = e.routerWith(newProvider(false))
	if st := e.status(); st["sso_enabled"] != true || st["sso_auto_redirect"] != false {
		t.Fatalf("post-setup status with default auto-redirect: %v", st)
	}

	// SSO disabled: both are false.
	e.router = e.routerWith(nil)
	if st := e.status(); st["sso_enabled"] != false || st["sso_auto_redirect"] != false {
		t.Fatalf("post-setup status with sso disabled: %v", st)
	}
}

func TestSSOCallbackTenantRouting(t *testing.T) {
	t.Parallel()
	idp := newMockIDP(t)
	provider, err := auth.NewSSOProvider(auth.SSOConfig{
		ClientID: mockClientID, ClientSecret: mockClientSecret, RedirectURL: mockRedirectURL,
		AuthURL: idp.srv.URL + "/authorize", TokenURL: idp.srv.URL + "/token", UserInfoURL: idp.srv.URL + "/userinfo",
		Namespace: mockNamespace, Policy: auth.SSOPolicy{AllowEmailLinking: true, AllowProvisioning: true},
		Transport: idp.srv.Client().Transport,
	})
	if err != nil {
		t.Fatalf("new sso provider: %v", err)
	}
	f := newRouterFixture(t, provider)
	serve := func(target string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", target, nil)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		f.router.ServeHTTP(rec, req)
		return rec
	}
	wantRedirect := func(rec *httptest.ResponseRecorder, loc string) {
		t.Helper()
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != loc || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("callback = %d to %q (cache %q), want %s", rec.Code, rec.Header().Get("Location"), rec.Header().Get("Cache-Control"), loc)
		}
	}
	signIn := func(cookies ...*http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		rec := serve("/api/v1/auth/sso/start")
		if rec.Code != http.StatusFound {
			t.Fatalf("sso start = %d: %s", rec.Code, rec.Body.String())
		}
		u, _ := url.Parse(rec.Header().Get("Location"))
		q := u.Query()
		code := idp.authorize(q.Get("code_challenge"), q.Get("nonce"))
		cb := "/api/v1/auth/sso/callback?" + url.Values{"state": {q.Get("state")}, "code": {code}}.Encode()
		return serve(cb, append(cookies, findCookie(rec, ssoAttemptCookieName))...)
	}

	wantRedirect(serve("/api/v1/auth/sso/start"), "/?sso_error=setup_required")
	alice := f.signIn("/api/v1/auth/setup", "alice@example.test", "alice-pass-123", "Alice")
	famB := f.addFamily("Reader Family", "reader@example.test", "reader-pass-456")

	// First sign-in links by verified email into family B and revokes the
	// presented family A session.
	rec := signIn(alice.cookie)
	wantRedirect(rec, "/")
	session := findCookie(rec, auth.SessionCookieName)
	if session == nil || !strings.HasPrefix(session.Value, "f."+famB+".") {
		t.Fatalf("sso session cookie = %+v", session)
	}
	if u := f.me(reqAuth{cookie: session}); u.FamilyID != famB || u.Email != "reader@example.test" || u.Role != "admin" {
		t.Fatalf("sso user = %+v", u)
	}
	f.want(http.StatusUnauthorized, "GET", "/api/v1/auth/me", alice, nil)
	if !strings.Contains(f.logs.String(), `"event":"auth.sso_login","outcome":"success","client_ip":"192.0.2.1","family_id":"`+famB+`"`) {
		t.Fatalf("sso audit lacks family:\n%s", f.logs.String())
	}

	// The subject route wins over a changed email.
	idp.set(func(m *mockIDP) { m.claims["email"] = "renamed@example.test" })
	wantRedirect(signIn(), "/")

	// Unknown identities are refused even with provisioning enabled.
	idp.set(func(m *mockIDP) { m.claims["sub"], m.claims["email"] = "stranger", "stranger@example.test" })
	rec = signIn()
	wantRedirect(rec, "/?sso_error=not_permitted")
	if c := findCookie(rec, auth.SessionCookieName); c != nil {
		t.Fatalf("refused sso set a session: %+v", c)
	}
	if dirs := f.familyDirs(); len(dirs) != 2 {
		t.Fatalf("family dirs = %v", dirs)
	}
}
