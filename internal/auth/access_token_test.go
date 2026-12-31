package auth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testResourceURI = "https://onshelf.example.test/api/v1"

var (
	testRSAKeysOnce sync.Once
	testRSAKeys     [3]*rsa.PrivateKey
)

func testRSAKey(t *testing.T, i int) *rsa.PrivateKey {
	t.Helper()
	testRSAKeysOnce.Do(func() {
		for n := range testRSAKeys {
			k, err := rsa.GenerateKey(rand.Reader, 2048)
			if err != nil {
				panic(err)
			}
			testRSAKeys[n] = k
		}
	})
	return testRSAKeys[i]
}

// mockIdP is a TLS OIDC provider publishing a rotatable JWKS and an RFC 7662
// introspection endpoint.
type mockIdP struct {
	srv      *httptest.Server
	jwksHits atomic.Int32

	mu         sync.Mutex
	published  map[string]*rsa.PublicKey
	introspect http.HandlerFunc
}

func newMockIdP(t *testing.T, published map[string]*rsa.PublicKey) *mockIdP {
	t.Helper()
	m := &mockIdP{published: published}
	m.srv = httptest.NewTLSServer(http.HandlerFunc(m.serve))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *mockIdP) issuer() string { return m.srv.URL }

func (m *mockIdP) publish(keys map[string]*rsa.PublicKey) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.published = keys
}

func (m *mockIdP) setIntrospect(h http.HandlerFunc) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.introspect = h
}

func (m *mockIdP) serve(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	iss := m.srv.URL
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/.well-known/openid-configuration":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                 iss,
			"authorization_endpoint": iss + "/authorize",
			"token_endpoint":         iss + "/token",
			"userinfo_endpoint":      iss + "/userinfo",
			"jwks_uri":               iss + "/jwks",
			"introspection_endpoint": iss + "/introspect",
		})
	case "/jwks":
		m.jwksHits.Add(1)
		var keys []map[string]string
		for kid, pub := range m.published {
			keys = append(keys, map[string]string{
				"kty": "RSA", "alg": "RS256", "use": "sig", "kid": kid,
				"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
				"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
	case "/introspect":
		if m.introspect == nil {
			http.Error(w, "unexpected introspection", http.StatusTeapot)
			return
		}
		m.introspect(w, r)
	default:
		http.NotFound(w, r)
	}
}

func b64JSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// mint signs an access token; nil override values delete the default entry.
func (m *mockIdP) mint(t *testing.T, key *rsa.PrivateKey, header, claims map[string]any) string {
	t.Helper()
	now := time.Now().Unix()
	h := map[string]any{"alg": "RS256", "typ": "at+jwt", "kid": "k1"}
	c := map[string]any{
		"iss": m.issuer(), "sub": "member-sub", "aud": testResourceURI, "client_id": "agent",
		"exp": now + 300, "iat": now, "jti": "jti-1", "scope": "openid onshelf:read onshelf:write onshelf:read",
	}
	for dst, src := range map[*map[string]any]map[string]any{&h: header, &c: claims} {
		for k, v := range src {
			if v == nil {
				delete(*dst, k)
			} else {
				(*dst)[k] = v
			}
		}
	}
	signing := b64JSON(t, h) + "." + b64JSON(t, c)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return signing + "." + base64.RawURLEncoding.EncodeToString(sig)
}

type accessTokenFixture struct {
	idp      *mockIdP
	store    *Store
	provider *SSOProvider
	member   *User
}

func newAccessTokenFixture(t *testing.T, introspect bool) accessTokenFixture {
	t.Helper()
	idp := newMockIdP(t, map[string]*rsa.PublicKey{"k1": &testRSAKey(t, 0).PublicKey})
	store, _, _, member := newSSOHousehold(t)
	cfg := validDiscoveryConfig()
	cfg.IssuerURL = idp.issuer()
	cfg.ResourceURI = testResourceURI
	cfg.Introspect = introspect
	cfg.Transport = idp.srv.Client().Transport
	p, err := NewSSOProvider(cfg)
	if err != nil {
		t.Fatalf("new provider: %v", err)
	}
	link := SSOIdentity{Provider: idp.issuer(), Subject: "member-sub", Email: member.Email, DisplayName: "Member", Role: "member"}
	if _, err := store.LinkSSOIdentity(context.Background(), link, member.ID, SSOPolicy{AllowEmailLinking: true}); err != nil {
		t.Fatalf("link member: %v", err)
	}
	return accessTokenFixture{idp: idp, store: store, provider: p, member: member}
}

func (f accessTokenFixture) authenticate(ctx context.Context, raw, expectedUserID string) (AccessTokenGrant, error) {
	tok, err := f.provider.VerifyAccessToken(ctx, raw)
	if err != nil {
		return AccessTokenGrant{}, err
	}
	return f.store.ResolveAccessToken(ctx, tok, expectedUserID)
}

func (f accessTokenFixture) wantInvalid(t *testing.T, name, raw string) {
	t.Helper()
	_, err := f.authenticate(context.Background(), raw, f.member.ID)
	if !errors.Is(err, ErrInvalidAccessToken) {
		t.Fatalf("%s: got %v, want ErrInvalidAccessToken", name, err)
	}
	if raw != "" && strings.Contains(err.Error(), raw) {
		t.Fatalf("%s: error leaks the raw token", name)
	}
}

func TestAccessTokenVerification(t *testing.T) {
	t.Parallel()
	f := newAccessTokenFixture(t, false)
	key := testRSAKey(t, 0)
	ctx := context.Background()

	for name, aud := range map[string]any{"string aud": testResourceURI, "array aud": []string{"other", testResourceURI}} {
		g, err := f.authenticate(ctx, f.idp.mint(t, key, nil, map[string]any{"aud": aud}), f.member.ID)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if g.User.ID != f.member.ID || strings.Join(g.Scopes, " ") != "onshelf:read onshelf:write" {
			t.Fatalf("%s: grant = %+v %v", name, g.User, g.Scopes)
		}
	}
	for _, typ := range []string{"application/at+jwt", "AT+JWT"} {
		if _, err := f.authenticate(ctx, f.idp.mint(t, key, map[string]any{"typ": typ}, nil), f.member.ID); err != nil {
			t.Fatalf("typ %q: %v", typ, err)
		}
	}
	g, err := f.authenticate(ctx, f.idp.mint(t, key, nil, map[string]any{"scope": "onshelf:read"}), f.member.ID)
	if err != nil || !g.Allows(ScopeRead) || g.Allows(ScopeWrite) {
		t.Fatalf("read-only grant: %+v err=%v", g.Scopes, err)
	}
	g, err = f.authenticate(ctx, f.idp.mint(t, key, nil, map[string]any{"scope": nil}), f.member.ID)
	if err != nil || g.Allows(ScopeRead) || len(g.Scopes) != 0 {
		t.Fatalf("scopeless grant: %+v err=%v", g.Scopes, err)
	}
	if !(AccessTokenGrant{Scopes: []string{ScopeWrite}}).Allows(ScopeRead) {
		t.Fatal("write scope must imply read")
	}

	now := time.Now().Unix()
	valid := f.idp.mint(t, key, nil, nil)
	parts := strings.Split(valid, ".")
	tampered := parts[0] + "." + b64JSON(t, map[string]any{"iss": f.idp.issuer(), "sub": "admin-sub"}) + "." + parts[2]
	invalid := map[string]string{
		"empty":             "",
		"not a jws":         "opaque-token",
		"oversized":         strings.Repeat("a", accessTokenMaxSize+1),
		"tampered payload":  tampered,
		"unpublished key":   f.idp.mint(t, testRSAKey(t, 2), nil, nil),
		"wrong iss":         f.idp.mint(t, key, nil, map[string]any{"iss": "https://evil.example.test"}),
		"wrong aud":         f.idp.mint(t, key, nil, map[string]any{"aud": "client"}),
		"aud prefix":        f.idp.mint(t, key, nil, map[string]any{"aud": []string{testResourceURI + "/x"}}),
		"missing aud":       f.idp.mint(t, key, nil, map[string]any{"aud": nil}),
		"missing typ":       f.idp.mint(t, key, map[string]any{"typ": nil}, nil),
		"jwt typ":           f.idp.mint(t, key, map[string]any{"typ": "JWT"}, nil),
		"rs512 alg":         f.idp.mint(t, key, map[string]any{"alg": "RS512"}, nil),
		"none alg":          f.idp.mint(t, key, map[string]any{"alg": "none"}, nil),
		"hs256 alg":         f.idp.mint(t, key, map[string]any{"alg": "HS256"}, nil),
		"jku header":        f.idp.mint(t, key, map[string]any{"jku": "https://evil.example.test/jwks"}, nil),
		"x5u header":        f.idp.mint(t, key, map[string]any{"x5u": "https://evil.example.test/cert"}, nil),
		"jwk header":        f.idp.mint(t, key, map[string]any{"jwk": map[string]string{"kty": "RSA"}}, nil),
		"x5c header":        f.idp.mint(t, key, map[string]any{"x5c": []string{"cert"}}, nil),
		"crit header":       f.idp.mint(t, key, map[string]any{"crit": []string{"exp"}}, nil),
		"expired":           f.idp.mint(t, key, nil, map[string]any{"exp": now - 120}),
		"missing exp":       f.idp.mint(t, key, nil, map[string]any{"exp": nil}),
		"future iat":        f.idp.mint(t, key, nil, map[string]any{"iat": now + 600}),
		"missing iat":       f.idp.mint(t, key, nil, map[string]any{"iat": nil}),
		"future nbf":        f.idp.mint(t, key, nil, map[string]any{"nbf": now + 600}),
		"missing sub":       f.idp.mint(t, key, nil, map[string]any{"sub": nil}),
		"missing jti":       f.idp.mint(t, key, nil, map[string]any{"jti": nil}),
		"unlinked subject":  f.idp.mint(t, key, nil, map[string]any{"sub": "stranger"}),
		"string exp":        f.idp.mint(t, key, nil, map[string]any{"exp": "tomorrow"}),
		"numeric aud array": f.idp.mint(t, key, nil, map[string]any{"aud": []int{1}}),
	}
	for name, raw := range invalid {
		f.wantInvalid(t, name, raw)
	}
	// Small clock skew is tolerated.
	if _, err := f.authenticate(ctx, f.idp.mint(t, key, nil, map[string]any{"exp": now - 5, "iat": now + 5, "nbf": now + 5}), f.member.ID); err != nil {
		t.Fatalf("token within clock skew: %v", err)
	}
}

func TestAccessTokenKeyRotation(t *testing.T) {
	t.Parallel()
	f := newAccessTokenFixture(t, false)
	origin, cancel := context.WithCancel(t.Context())
	defer cancel()
	if _, err := f.provider.AuthCodeURLContext(origin, "state", "verifier", "nonce"); err != nil {
		t.Fatalf("discovery: %v", err)
	}
	cancel() // The first JWKS request happens after the discovery caller ends.
	ctx := context.Background()
	old, next := testRSAKey(t, 0), testRSAKey(t, 1)
	if _, err := f.authenticate(ctx, f.idp.mint(t, old, nil, nil), f.member.ID); err != nil {
		t.Fatalf("initial key: %v", err)
	}
	hits := f.idp.jwksHits.Load()

	f.idp.publish(map[string]*rsa.PublicKey{"k2": &next.PublicKey})
	if _, err := f.authenticate(ctx, f.idp.mint(t, next, map[string]any{"kid": "k2"}, nil), f.member.ID); err != nil {
		t.Fatalf("rotated key: %v", err)
	}
	if got := f.idp.jwksHits.Load(); got != hits+1 {
		t.Fatalf("jwks hits after unknown kid = %d, want %d", got, hits+1)
	}
	if _, err := f.authenticate(ctx, f.idp.mint(t, next, map[string]any{"kid": "k2"}, nil), f.member.ID); err != nil {
		t.Fatalf("cached rotated key: %v", err)
	}
	if got := f.idp.jwksHits.Load(); got != hits+1 {
		t.Fatalf("known kid refetched the jwks: hits = %d", got)
	}
	f.wantInvalid(t, "retired key", f.idp.mint(t, old, nil, nil))
}

func TestAccessTokenIntrospection(t *testing.T) {
	t.Parallel()
	f := newAccessTokenFixture(t, true)
	raw := f.idp.mint(t, testRSAKey(t, 0), nil, nil)
	ctx := context.Background()

	var calls atomic.Int32
	reply := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			user, pass, ok := r.BasicAuth()
			if r.Method != http.MethodPost || !ok || user != "client" || pass != "secret" ||
				r.PostFormValue("token") != raw || r.PostFormValue("token_type_hint") != "access_token" {
				http.Error(w, "bad introspection request", http.StatusBadRequest)
				return
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}

	f.idp.setIntrospect(reply(http.StatusOK, `{"active":true,"sub":"member-sub"}`+" \n"))
	if g, err := f.authenticate(ctx, raw, f.member.ID); err != nil || g.User.ID != f.member.ID {
		t.Fatalf("active token: %+v err=%v", g, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("introspection calls = %d, want 1", calls.Load())
	}

	f.idp.setIntrospect(reply(http.StatusOK, `{"active":false}`))
	_, err := f.authenticate(ctx, raw, f.member.ID)
	if !errors.Is(err, ErrInvalidAccessToken) || errors.Is(err, ErrSSOUpstream) {
		t.Fatalf("clean inactive response should reject without upstream failure: %v", err)
	}
	const active = `{"active":true}`
	const privateTrailer = "private-provider-payload"
	for name, h := range map[string]http.HandlerFunc{
		"server error":      reply(http.StatusInternalServerError, active),
		"malformed json":    reply(http.StatusOK, `not json`),
		"missing active":    reply(http.StatusOK, `{}`),
		"malformed trailer": reply(http.StatusOK, active+privateTrailer),
		"extra JSON":        reply(http.StatusOK, active+` {}`),
		"cap overflow":      reply(http.StatusOK, active+strings.Repeat(" ", ssoMaxResponseSize-len(active)+1)),
		"truncated transport": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", strconv.Itoa(len(active)+1))
			reply(http.StatusOK, active)(w, r)
		},
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
		},
	} {
		f.idp.setIntrospect(h)
		_, err := f.authenticate(ctx, raw, f.member.ID)
		if !errors.Is(err, ErrInvalidAccessToken) || !errors.Is(err, ErrSSOUpstream) {
			t.Fatalf("%s: expected invalid token and upstream failure, got %v", name, err)
		}
		if strings.Contains(err.Error(), raw) || strings.Contains(err.Error(), privateTrailer) {
			t.Fatalf("%s: error exposes private data", name)
		}
	}
	// Tokens failing local verification never reach introspection.
	before := calls.Load()
	f.wantInvalid(t, "wrong aud", f.idp.mint(t, testRSAKey(t, 0), nil, map[string]any{"aud": "client"}))
	if calls.Load() != before {
		t.Fatal("invalid token was sent to introspection")
	}
}

func TestAccessTokenStoreFailureIsNotInvalid(t *testing.T) {
	t.Parallel()
	f := newAccessTokenFixture(t, false)
	raw := f.idp.mint(t, testRSAKey(t, 0), nil, nil)
	if err := f.store.db.Close(); err != nil {
		t.Fatal(err)
	}
	_, err := f.authenticate(context.Background(), raw, f.member.ID)
	if err == nil || errors.Is(err, ErrInvalidAccessToken) {
		t.Fatalf("store failure: got %v, want a non-ErrInvalidAccessToken error", err)
	}
}

func TestAccessTokensDisabledOrUndiscoverable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	disabled, err := NewSSOProvider(validDiscoveryConfig())
	if err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]*SSOProvider{"nil provider": nil, "no resource uri": disabled} {
		if _, err := p.VerifyAccessToken(ctx, "a.b.c"); !errors.Is(err, ErrInvalidAccessToken) {
			t.Fatalf("%s: got %v, want ErrInvalidAccessToken", name, err)
		}
	}

	// Introspection enabled but the IdP advertises no endpoint: fail closed.
	idp := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		iss := "https://" + r.Host
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": iss, "authorization_endpoint": iss + "/a", "token_endpoint": iss + "/t",
			"userinfo_endpoint": iss + "/u", "jwks_uri": iss + "/jwks",
		})
	}))
	t.Cleanup(idp.Close)
	cfg := validDiscoveryConfig()
	cfg.IssuerURL, cfg.ResourceURI, cfg.Introspect, cfg.Transport = idp.URL, testResourceURI, true, idp.Client().Transport
	p, err := NewSSOProvider(cfg)
	if err != nil {
		t.Fatal(err)
	}
	m := &mockIdP{srv: idp}
	if _, err := p.VerifyAccessToken(ctx, m.mint(t, testRSAKey(t, 0), nil, nil)); !errors.Is(err, ErrInvalidAccessToken) || !errors.Is(err, ErrSSOUpstream) {
		t.Fatalf("missing introspection endpoint: got %v", err)
	}
}

func TestAccessTokenConfigValidation(t *testing.T) {
	t.Parallel()
	ok := validDiscoveryConfig()
	ok.ResourceURI, ok.Introspect = testResourceURI, true
	if p, err := NewSSOProvider(ok); err != nil || !p.AccessTokensEnabled() {
		t.Fatalf("valid access token config: %v", err)
	}
	for name, mutate := range map[string]func(*SSOConfig){
		"explicit mode":             func(c *SSOConfig) { *c = validExplicitConfig(); c.ResourceURI = testResourceURI },
		"introspection no resource": func(c *SSOConfig) { c.ResourceURI = "" },
		"http resource":             func(c *SSOConfig) { c.ResourceURI = "http://onshelf.example.test/api/v1" },
		"relative resource":         func(c *SSOConfig) { c.ResourceURI = "/api/v1" },
		"resource with query":       func(c *SSOConfig) { c.ResourceURI += "?x=1" },
		"resource with fragment":    func(c *SSOConfig) { c.ResourceURI += "#x" },
		"resource with userinfo":    func(c *SSOConfig) { c.ResourceURI = "https://u:p@onshelf.example.test/" },
	} {
		cfg := ok
		mutate(&cfg)
		if _, err := NewSSOProvider(cfg); err == nil || !strings.HasPrefix(err.Error(), "sso: ") {
			t.Fatalf("%s: got %v, want an sso config error", name, err)
		}
	}
}

func TestAccessTokenSplitVerifyAndResolve(t *testing.T) {
	t.Parallel()
	f := newAccessTokenFixture(t, false)
	key := testRSAKey(t, 0)
	ctx := context.Background()

	// VerifyAccessToken validates provider claims without touching any store,
	// including subjects that are not linked in this local store.
	unlinkedRaw := f.idp.mint(t, key, nil, map[string]any{"sub": "other-family-sub", "scope": "onshelf:read"})
	unlinkedTok, err := f.provider.VerifyAccessToken(ctx, unlinkedRaw)
	if err != nil {
		t.Fatalf("verify unlinked token: %v", err)
	}
	if unlinkedTok.Issuer != f.idp.issuer() || unlinkedTok.Subject != "other-family-sub" || strings.Join(unlinkedTok.Scopes, " ") != "onshelf:read" {
		t.Fatalf("verified unlinked = %+v", unlinkedTok)
	}
	if _, err := f.store.ResolveAccessToken(ctx, unlinkedTok, f.member.ID); !errors.Is(err, ErrInvalidAccessToken) {
		t.Fatalf("resolve unlinked token: got %v, want ErrInvalidAccessToken", err)
	}

	// Verified token resolves with exact user confirmation and preserves scopes.
	raw := f.idp.mint(t, key, nil, map[string]any{"scope": "openid onshelf:write"})
	tok, err := f.provider.VerifyAccessToken(ctx, raw)
	if err != nil {
		t.Fatalf("verify member token: %v", err)
	}
	grant, err := f.store.ResolveAccessToken(ctx, tok, f.member.ID)
	if err != nil {
		t.Fatalf("resolve matching user: %v", err)
	}
	if *grant.User != *f.member || !grant.Allows(ScopeWrite) || !grant.Allows(ScopeRead) || strings.Join(grant.Scopes, " ") != "onshelf:write" {
		t.Fatalf("grant = %+v %v", grant.User, grant.Scopes)
	}
	tok.Scopes[0] = "mutated"
	if !grant.Allows(ScopeWrite) {
		t.Fatal("mutating verified token scopes aliased grant scopes")
	}

	// Mismatched expectedUserID or blank issuer/subject fail closed.
	for name, tc := range map[string]struct {
		tok  VerifiedAccessToken
		want string
	}{
		"wrong expected user":   {tok: VerifiedAccessToken{Issuer: f.idp.issuer(), Subject: "member-sub", Scopes: []string{ScopeRead}}, want: "other-user"},
		"missing expected user": {tok: VerifiedAccessToken{Issuer: f.idp.issuer(), Subject: "member-sub", Scopes: []string{ScopeRead}}, want: ""},
		"missing issuer":        {tok: VerifiedAccessToken{Subject: "member-sub"}, want: f.member.ID},
		"missing subject":       {tok: VerifiedAccessToken{Issuer: f.idp.issuer()}, want: f.member.ID},
	} {
		if _, err := f.store.ResolveAccessToken(ctx, tc.tok, tc.want); !errors.Is(err, ErrInvalidAccessToken) {
			t.Fatalf("%s: got %v, want ErrInvalidAccessToken", name, err)
		}
	}

	// Nil provider fails closed; store failure stays distinct from ErrInvalidAccessToken.
	var nilProvider *SSOProvider
	if _, err := nilProvider.VerifyAccessToken(ctx, raw); !errors.Is(err, ErrInvalidAccessToken) {
		t.Fatalf("nil provider verify: got %v, want ErrInvalidAccessToken", err)
	}
	if err := f.store.db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.ResolveAccessToken(ctx, VerifiedAccessToken{Issuer: f.idp.issuer(), Subject: "member-sub"}, f.member.ID); err == nil || errors.Is(err, ErrInvalidAccessToken) {
		t.Fatalf("closed store resolve: got %v, want non-ErrInvalidAccessToken", err)
	}
}
