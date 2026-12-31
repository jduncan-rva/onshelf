package auth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func validDiscoveryConfig() SSOConfig {
	return SSOConfig{
		ClientID:     "client",
		ClientSecret: "secret",
		RedirectURL:  "https://onshelf.example.test/api/v1/auth/sso/callback",
		IssuerURL:    "https://idp.example.test",
	}
}

func validExplicitConfig() SSOConfig {
	return SSOConfig{
		ClientID:     "client",
		ClientSecret: "secret",
		RedirectURL:  "http://localhost:8085/api/v1/auth/sso/callback",
		AuthURL:      "https://idp.example.test/oauth/authorize",
		TokenURL:     "https://idp.example.test/oauth/token",
		UserInfoURL:  "https://idp.example.test/oauth/userinfo",
		Namespace:    "idp",
		Scopes:       []string{"profile"},
	}
}

func TestSSOConfigValidation(t *testing.T) {
	t.Parallel()
	for name, cfg := range map[string]SSOConfig{"discovery": validDiscoveryConfig(), "explicit": validExplicitConfig()} {
		p, err := NewSSOProvider(cfg)
		if err != nil {
			t.Fatalf("valid %s config rejected: %v", name, err)
		}
		if p.Label() != defaultSSOLabel {
			t.Fatalf("%s default label = %q, want %q", name, p.Label(), defaultSSOLabel)
		}
		if p.AutoRedirect() {
			t.Fatalf("%s default AutoRedirect() = true, want false", name)
		}
	}

	autoCfg := validDiscoveryConfig()
	autoCfg.AutoRedirect = true
	autoProvider, err := NewSSOProvider(autoCfg)
	if err != nil {
		t.Fatalf("auto-redirect config rejected: %v", err)
	}
	if !autoProvider.AutoRedirect() {
		t.Fatal("AutoRedirect() = false, want true")
	}

	for name, tc := range map[string]struct {
		raw  string
		want string
	}{
		"blank":     {raw: "   ", want: defaultSSOLabel},
		"trimmed":   {raw: "  PocketID  ", want: "PocketID"},
		"max runes": {raw: " " + strings.Repeat("é", ssoMaxLabelLength) + " ", want: strings.Repeat("é", ssoMaxLabelLength)},
	} {
		cfg := validDiscoveryConfig()
		cfg.Label = tc.raw
		p, err := NewSSOProvider(cfg)
		if err != nil {
			t.Fatalf("label %s rejected: %v", name, err)
		}
		if p.Label() != tc.want {
			t.Fatalf("label %s = %q, want %q", name, p.Label(), tc.want)
		}
	}

	invalid := map[string]func(*SSOConfig){
		"missing client id":          func(c *SSOConfig) { c.ClientID = "" },
		"missing client secret":      func(c *SSOConfig) { c.ClientSecret = "" },
		"missing redirect":           func(c *SSOConfig) { c.RedirectURL = "" },
		"relative redirect":          func(c *SSOConfig) { c.RedirectURL = SSOCallbackPath },
		"redirect wrong path":        func(c *SSOConfig) { c.RedirectURL = "https://onshelf.example.test/callback" },
		"redirect with query":        func(c *SSOConfig) { c.RedirectURL += "?next=/" },
		"no mode":                    func(c *SSOConfig) { c.IssuerURL = "" },
		"http issuer":                func(c *SSOConfig) { c.IssuerURL = "http://idp.example.test" },
		"issuer plus explicit url":   func(c *SSOConfig) { c.TokenURL = "https://idp.example.test/token" },
		"issuer plus namespace":      func(c *SSOConfig) { c.Namespace = "idp" },
		"discovery without openid":   func(c *SSOConfig) { c.Scopes = []string{"profile", "email"} },
		"explicit partial":           func(c *SSOConfig) { *c = validExplicitConfig(); c.UserInfoURL = "" },
		"explicit without namespace": func(c *SSOConfig) { *c = validExplicitConfig(); c.Namespace = " " },
		"explicit http token url":    func(c *SSOConfig) { *c = validExplicitConfig(); c.TokenURL = "http://idp.example.test/token" },
		"explicit http userinfo url": func(c *SSOConfig) { *c = validExplicitConfig(); c.UserInfoURL = "http://idp.example.test/u" },
		"explicit http auth url":     func(c *SSOConfig) { *c = validExplicitConfig(); c.AuthURL = "http://idp.example.test/a" },
		"oversized label":            func(c *SSOConfig) { c.Label = strings.Repeat("a", ssoMaxLabelLength+1) },
		"label newline":              func(c *SSOConfig) { c.Label = "Authentik\nAuth" },
		"label tab":                  func(c *SSOConfig) { c.Label = "\t" },
		"label del":                  func(c *SSOConfig) { c.Label = "Authentik\x7f" },
	}
	for name, mutate := range invalid {
		cfg := validDiscoveryConfig()
		mutate(&cfg)
		if _, err := NewSSOProvider(cfg); err == nil || !strings.HasPrefix(err.Error(), "sso: ") {
			t.Fatalf("%s: got %v, want an sso config error", name, err)
		}
	}
}

func TestSSOClaimsValidation(t *testing.T) {
	t.Parallel()
	valid := ssoClaims{Subject: "sub-1", Email: " Reader@Example.Test ", EmailVerified: true, Name: " Reader ", Groups: json.RawMessage(`["admin","family"]`)}
	got, err := valid.identity("idp", defaultAdminGroup, true)
	want := SSOIdentity{Provider: "idp", Subject: "sub-1", Email: "reader@example.test", DisplayName: "Reader", Role: "admin"}
	if err != nil || got != want {
		t.Fatalf("identity(trust=true) = %+v (err=%v), want %+v", got, err, want)
	}
	untrustedWant := want
	untrustedWant.Role = "member"
	if got, err := valid.identity("idp", defaultAdminGroup, false); err != nil || got != untrustedWant {
		t.Fatalf("identity(trust=false) = %+v (err=%v), want %+v", got, err, untrustedWant)
	}

	for _, tc := range []struct {
		groups, adminGroup, wantRole string
	}{
		{"", "admin", "member"},
		{"null", "admin", "member"},
		{`["family","readers"]`, "admin", "member"},
		{`["Admin"," admin "]`, "admin", "member"},
		{`["admin"]`, "owners", "member"},
		{`["owners","family"]`, "owners", "admin"},
	} {
		c := valid
		c.Groups = json.RawMessage(tc.groups)
		if got, err := c.identity("idp", tc.adminGroup, true); err != nil || got.Role != tc.wantRole {
			t.Fatalf("groups %q trust=true: %+v %v, want %q", tc.groups, got, err, tc.wantRole)
		}
		if got, err := c.identity("idp", tc.adminGroup, false); err != nil || got.Role != "member" {
			t.Fatalf("groups %q trust=false: %+v %v, want member", tc.groups, got, err)
		}
	}

	badGroups := map[string]string{
		"string groups":   `"admin"`,
		"numeric groups":  `42`,
		"object groups":   `{"admin":true}`,
		"mixed groups":    `["admin",42]`,
		"null element":    `["admin",null]`,
		"oversized group": `["admin","` + strings.Repeat("g", ssoMaxClaimLength+1) + `"]`,
		"too many groups": "[" + strings.Repeat(`"g",`, ssoMaxGroups) + `"admin"]`,
	}
	for name, raw := range badGroups {
		c := valid
		c.Groups = json.RawMessage(raw)
		if _, err := c.identity("idp", defaultAdminGroup, true); !errors.Is(err, ErrSSOInvalidIdentity) {
			t.Fatalf("%s (trust=true): got %v, want ErrSSOInvalidIdentity", name, err)
		}
		if got, err := c.identity("idp", defaultAdminGroup, false); err != nil || got.Role != "member" {
			t.Fatalf("%s (trust=false): got %+v (err=%v), want role=member", name, got, err)
		}
	}

	for name, mutate := range map[string]func(*ssoClaims){
		"blank sub":        func(c *ssoClaims) { c.Subject = " " },
		"oversized sub":    func(c *ssoClaims) { c.Subject = strings.Repeat("s", ssoMaxClaimLength+1) },
		"missing email":    func(c *ssoClaims) { c.Email = "" },
		"email without @":  func(c *ssoClaims) { c.Email = "reader" },
		"email with name":  func(c *ssoClaims) { c.Email = "Reader <reader@example.test>" },
		"unverified email": func(c *ssoClaims) { c.EmailVerified = false },
		"blank name":       func(c *ssoClaims) { c.Name = "  " },
		"oversized name":   func(c *ssoClaims) { c.Name = strings.Repeat("n", ssoMaxClaimLength+1) },
		"oversized email":  func(c *ssoClaims) { c.Email = strings.Repeat("e", ssoMaxClaimLength) + "@example.test" },
	} {
		for _, trust := range []bool{false, true} {
			c := valid
			mutate(&c)
			if _, err := c.identity("idp", defaultAdminGroup, trust); !errors.Is(err, ErrSSOInvalidIdentity) {
				t.Fatalf("%s (trust=%t): got %v, want ErrSSOInvalidIdentity", name, trust, err)
			}
		}
	}
}

func TestSSOProviderScopes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		trust  bool
		scopes []string
		want   string
	}{
		{false, nil, "openid profile email"},
		{true, nil, "openid profile email groups"},
		{true, []string{"profile", "email"}, "profile email"},
	} {
		cfg := validExplicitConfig()
		cfg.Scopes = tc.scopes
		cfg.Policy.TrustAdminRole = tc.trust
		p, err := NewSSOProvider(cfg)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := p.AuthCodeURLContext(context.Background(), "state", "verifier", "nonce")
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := u.Query().Get("scope"); got != tc.want {
			t.Fatalf("trust=%t scopes=%v: got %q, want %q", tc.trust, tc.scopes, got, tc.want)
		}
	}
}

// The provider HTTP client must never talk plain HTTP and never follow a
// redirect, which could forward the client secret or access token elsewhere.
func TestSSOProviderClientRefusesHTTPAndRedirects(t *testing.T) {
	t.Parallel()
	var redirected atomic.Bool
	target := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected.Store(true) }))
	t.Cleanup(target.Close)
	idp := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(idp.Close)

	cfg := validExplicitConfig()
	cfg.TokenURL = idp.URL + "/token"
	cfg.UserInfoURL = idp.URL + "/userinfo"
	cfg.Transport = idp.Client().Transport
	p, err := NewSSOProvider(cfg)
	if err != nil {
		t.Fatalf("new provider: %v", err)
	}
	ctx := context.Background()
	if _, err := p.Exchange(ctx, "code", "verifier", ""); !errors.Is(err, ErrSSOUpstream) {
		t.Fatalf("exchange via redirecting token endpoint: %v", err)
	}
	if _, err := p.fetchUserInfo(ctx, cfg.UserInfoURL, "access-token"); !errors.Is(err, ErrSSOUpstream) {
		t.Fatalf("userinfo via redirecting endpoint: %v", err)
	}
	if redirected.Load() {
		t.Fatal("provider client followed a redirect")
	}

	plain := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected.Store(true) }))
	t.Cleanup(plain.Close)
	if _, err := p.fetchUserInfo(ctx, plain.URL, "access-token"); !errors.Is(err, ErrSSOUpstream) || redirected.Load() {
		t.Fatalf("plain http userinfo request was not refused: %v", err)
	}

	// Discovery failures surface as upstream errors and are retried later.
	dcfg := validDiscoveryConfig()
	dcfg.IssuerURL = idp.URL
	dcfg.Transport = idp.Client().Transport
	dp, err := NewSSOProvider(dcfg)
	if err != nil {
		t.Fatalf("new discovery provider: %v", err)
	}
	if _, err := dp.AuthCodeURLContext(context.Background(), "state", "verifier", "nonce"); !errors.Is(err, ErrSSOUpstream) {
		t.Fatalf("auth url with failing discovery: %v", err)
	}
}

// Discovery is retried on the same provider after upstream and endpoint
// validation failures, and only the successful endpoints are cached.
// discoveryWaitContext signals when a caller reaches its cancellable wait.
type discoveryWaitContext struct {
	context.Context
	waiting chan struct{}
}

func (ctx discoveryWaitContext) Done() <-chan struct{} {
	close(ctx.waiting)
	return ctx.Context.Done()
}

func TestSSOProviderDiscoveryRecoveryCachesOnlySuccess(t *testing.T) {
	t.Parallel()
	const (
		modeUpstreamFailure = iota
		modeInsecureEndpoints
		modeValid
	)
	var mode, discoveryHits atomic.Int32
	release := make(chan struct{})
	releaseFailure := sync.OnceFunc(func() { close(release) })
	idp := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/openid-configuration" {
			http.NotFound(w, r)
			return
		}
		discoveryHits.Add(1)
		issuer := "https://" + r.Host
		switch mode.Load() {
		case modeUpstreamFailure:
			<-release
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		case modeInsecureEndpoints:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                 issuer,
				"authorization_endpoint": "http://" + r.Host + "/authorize",
				"token_endpoint":         "http://" + r.Host + "/token",
				"userinfo_endpoint":      "http://" + r.Host + "/userinfo",
				"jwks_uri":               issuer + "/jwks",
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                 issuer,
				"authorization_endpoint": issuer + "/authorize",
				"token_endpoint":         issuer + "/token",
				"userinfo_endpoint":      issuer + "/userinfo",
				"jwks_uri":               issuer + "/jwks",
			})
		}
	}))
	t.Cleanup(idp.Close)
	t.Cleanup(releaseFailure)

	cfg := validDiscoveryConfig()
	cfg.IssuerURL = idp.URL
	cfg.Transport = idp.Client().Transport
	p, err := NewSSOProvider(cfg)
	if err != nil {
		t.Fatalf("new provider: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	start := func(parent context.Context, call func(context.Context) error) <-chan error {
		t.Helper()
		waiter := discoveryWaitContext{parent, make(chan struct{})}
		result := make(chan error, 1)
		go func() { result <- call(waiter) }()
		select {
		case <-waiter.waiting:
		case <-ctx.Done():
			t.Fatal("caller did not reach discovery wait")
		}
		return result
	}
	authorize := func(ctx context.Context) error {
		_, err := p.AuthCodeURLContext(ctx, "state-0", "verifier-0", "nonce-0")
		return err
	}
	origin, cancelOrigin := context.WithCancel(ctx)
	defer cancelOrigin()
	canceled := start(origin, authorize)
	startResult := start(ctx, authorize)
	exchangeResult := start(ctx, func(ctx context.Context) error {
		_, err := p.Exchange(ctx, "code", "verifier", "nonce")
		return err
	})
	cancelOrigin()
	select {
	case err := <-canceled:
		if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrSSOUpstream) {
			t.Fatalf("canceled discovery waiter: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("canceled waiter did not return while discovery was blocked")
	}
	releaseFailure()
	for _, result := range []<-chan error{startResult, exchangeResult} {
		select {
		case err := <-result:
			if !errors.Is(err, ErrSSOUpstream) || errors.Is(err, context.Canceled) {
				t.Fatalf("shared discovery failure: %v", err)
			}
		case <-ctx.Done():
			t.Fatal("discovery failure did not reach waiter")
		}
	}
	if got := discoveryHits.Load(); got != 1 {
		t.Fatalf("discovery hits for shared failure = %d, want 1", got)
	}
	mode.Store(modeInsecureEndpoints)
	if _, err := p.AuthCodeURLContext(context.Background(), "state-0", "verifier-0", "nonce-0"); !errors.Is(err, ErrSSOUpstream) {
		t.Fatalf("insecure discovered endpoints: got %v, want ErrSSOUpstream", err)
	}
	if got := discoveryHits.Load(); got != 2 {
		t.Fatalf("discovery hits after failures = %d, want 2", got)
	}

	mode.Store(modeValid)
	raw, err := p.AuthCodeURLContext(context.Background(), "state-1", "verifier-1", "nonce-1")
	if err != nil {
		t.Fatalf("valid discovery after failures: %v", err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse authorization URL: %v", err)
	}
	if want := idp.URL + "/authorize"; u.Scheme+"://"+u.Host+u.Path != want {
		t.Fatalf("authorization endpoint = %s, want %s", u.Scheme+"://"+u.Host+u.Path, want)
	}
	q := u.Query()
	if q.Get("state") != "state-1" || q.Get("nonce") != "nonce-1" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
		t.Fatalf("authorization query = %v, want state, nonce and S256 PKCE", q)
	}
	if got := discoveryHits.Load(); got != 3 {
		t.Fatalf("discovery hits after recovery = %d, want 3", got)
	}

	// Successful endpoints are cached: a failing IdP is no longer contacted.
	mode.Store(modeUpstreamFailure)
	if _, err := p.AuthCodeURLContext(context.Background(), "state-2", "verifier-2", "nonce-2"); err != nil {
		t.Fatalf("cached endpoints after upstream failure: %v", err)
	}
	if got := discoveryHits.Load(); got != 3 {
		t.Fatalf("discovery hits after cached success = %d, want 3", got)
	}
}

func TestSSOProviderDiscoveryValidatesJWKSURI(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		jwksURI func(host string) (string, bool)
	}{
		{
			name:    "missing",
			jwksURI: func(string) (string, bool) { return "", false },
		},
		{
			name:    "http",
			jwksURI: func(host string) (string, bool) { return "http://" + host + "/jwks", true },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var valid atomic.Bool
			var discoveryHits atomic.Int32
			idp := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/.well-known/openid-configuration" {
					http.NotFound(w, r)
					return
				}
				discoveryHits.Add(1)
				issuer := "https://" + r.Host
				doc := map[string]any{
					"issuer":                 issuer,
					"authorization_endpoint": issuer + "/authorize",
					"token_endpoint":         issuer + "/token",
					"userinfo_endpoint":      issuer + "/userinfo",
				}
				if valid.Load() {
					doc["jwks_uri"] = issuer + "/jwks"
				} else if raw, ok := tc.jwksURI(r.Host); ok {
					doc["jwks_uri"] = raw
				}
				_ = json.NewEncoder(w).Encode(doc)
			}))
			t.Cleanup(idp.Close)

			cfg := validDiscoveryConfig()
			cfg.IssuerURL = idp.URL
			cfg.Transport = idp.Client().Transport
			p, err := NewSSOProvider(cfg)
			if err != nil {
				t.Fatalf("new provider: %v", err)
			}
			if p.AccessTokensEnabled() {
				t.Fatal("expected access tokens to be disabled")
			}

			if _, err := p.AuthCodeURLContext(context.Background(), "state-1", "verifier-1", "nonce-1"); !errors.Is(err, ErrSSOUpstream) {
				t.Fatalf("AuthCodeURL() with %s jwks_uri: got %v, want ErrSSOUpstream", tc.name, err)
			}
			if _, err := p.Exchange(context.Background(), "code", "verifier-1", "nonce-1"); !errors.Is(err, ErrSSOUpstream) {
				t.Fatalf("Exchange() with %s jwks_uri: got %v, want ErrSSOUpstream", tc.name, err)
			}
			if got := discoveryHits.Load(); got != 2 {
				t.Fatalf("discovery hits after failures = %d, want 2", got)
			}

			valid.Store(true)
			raw, err := p.AuthCodeURLContext(context.Background(), "state-2", "verifier-2", "nonce-2")
			if err != nil {
				t.Fatalf("AuthCodeURL() after valid jwks_uri: %v", err)
			}
			if !strings.HasPrefix(raw, idp.URL+"/authorize?") {
				t.Fatalf("AuthCodeURL() = %q, want prefix %q", raw, idp.URL+"/authorize?")
			}
			if got := discoveryHits.Load(); got != 3 {
				t.Fatalf("discovery hits after recovery = %d, want 3", got)
			}

			if _, err := p.AuthCodeURLContext(context.Background(), "state-3", "verifier-3", "nonce-3"); err != nil {
				t.Fatalf("AuthCodeURL() with cached endpoints: %v", err)
			}
			if got := discoveryHits.Load(); got != 3 {
				t.Fatalf("discovery hits after cached success = %d, want 3", got)
			}
		})
	}
}

type countingReadCloser struct {
	io.ReadCloser
	read atomic.Int64
}

func (c *countingReadCloser) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	c.read.Add(int64(n))
	return n, err
}

type countingRoundTripper struct {
	base http.RoundTripper
	path string

	mu    sync.Mutex
	reads []*countingReadCloser
}

func (c *countingRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := c.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if req.URL.Path == c.path {
		body := &countingReadCloser{ReadCloser: resp.Body}
		c.mu.Lock()
		c.reads = append(c.reads, body)
		c.mu.Unlock()
		resp.Body = body
	}
	return resp, nil
}

func (c *countingRoundTripper) byteCounts() []int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]int64, len(c.reads))
	for i, r := range c.reads {
		out[i] = r.read.Load()
	}
	return out
}

func TestSSOProviderEnforcesResponseSizeLimit(t *testing.T) {
	t.Parallel()
	t.Run("userinfo trailing data", func(t *testing.T) {
		t.Parallel()
		const claims = `{"sub":"sub-1","email":"reader@example.test","email_verified":true,"name":"Reader One"}`
		cases := []struct {
			name     string
			trailing string
			wantOK   bool
		}{
			{name: "trailing whitespace within cap", trailing: " \n\t\n", wantOK: true},
			{name: "malformed trailing content", trailing: "{garbage"},
			{name: "second json value", trailing: `{"sub":"other"}`},
			{name: "over-cap whitespace", trailing: strings.Repeat(" ", ssoMaxResponseSize)},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				idp := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.URL.Path {
					case "/token":
						_, _ = w.Write([]byte(`{"access_token":"t","token_type":"Bearer","expires_in":300}`))
					case "/userinfo":
						_, _ = w.Write([]byte(claims + tc.trailing))
					default:
						http.NotFound(w, r)
					}
				}))
				t.Cleanup(idp.Close)
				cfg := validExplicitConfig()
				cfg.AuthURL = idp.URL + "/authorize"
				cfg.TokenURL = idp.URL + "/token"
				cfg.UserInfoURL = idp.URL + "/userinfo"
				cfg.Transport = idp.Client().Transport
				p, err := NewSSOProvider(cfg)
				if err != nil {
					t.Fatalf("new provider: %v", err)
				}
				got, err := p.Exchange(context.Background(), "code", "verifier", "nonce")
				if tc.wantOK {
					if err != nil || got.Email != "reader@example.test" {
						t.Fatalf("Exchange() = %+v, %v, want identity", got, err)
					}
					return
				}
				if !errors.Is(err, ErrSSOUpstream) || got != (SSOIdentity{}) {
					t.Fatalf("Exchange() = %+v, %v, want zero identity and ErrSSOUpstream", got, err)
				}
			})
		}
	})
	padding := strings.Repeat("a", ssoMaxResponseSize)
	cases := []struct {
		name      string
		discovery bool
		path      string
	}{
		{name: "discovery", discovery: true, path: "/.well-known/openid-configuration"},
		{name: "token", discovery: false, path: "/token"},
		{name: "userinfo", discovery: false, path: "/userinfo"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var userInfoHits atomic.Int32
			idp := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				issuer := "https://" + r.Host
				switch r.URL.Path {
				case "/.well-known/openid-configuration":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"issuer":                 issuer,
						"authorization_endpoint": issuer + "/authorize",
						"token_endpoint":         issuer + "/token",
						"userinfo_endpoint":      issuer + "/userinfo",
						"jwks_uri":               issuer + "/jwks",
						"padding":                padding,
					})
				case "/token":
					resp := map[string]any{
						"access_token": "mock-access-token",
						"token_type":   "Bearer",
						"expires_in":   300,
					}
					if tc.path == "/token" {
						resp["padding"] = padding
					}
					_ = json.NewEncoder(w).Encode(resp)
				case "/userinfo":
					userInfoHits.Add(1)
					resp := map[string]any{
						"sub":            "sub-1",
						"email":          "reader@example.test",
						"email_verified": true,
						"name":           "Reader One",
					}
					if tc.path == "/userinfo" {
						resp["padding"] = padding
					}
					_ = json.NewEncoder(w).Encode(resp)
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(idp.Close)

			transport := &countingRoundTripper{
				base: idp.Client().Transport,
				path: tc.path,
			}

			var cfg SSOConfig
			if tc.discovery {
				cfg = validDiscoveryConfig()
				cfg.IssuerURL = idp.URL
			} else {
				cfg = validExplicitConfig()
				cfg.AuthURL = idp.URL + "/authorize"
				cfg.TokenURL = idp.URL + "/token"
				cfg.UserInfoURL = idp.URL + "/userinfo"
			}
			cfg.Transport = transport

			p, err := NewSSOProvider(cfg)
			if err != nil {
				t.Fatalf("new provider: %v", err)
			}

			got, err := p.Exchange(context.Background(), "code", "verifier", "nonce")
			if !errors.Is(err, ErrSSOUpstream) {
				t.Fatalf("Exchange() err = %v, want ErrSSOUpstream", err)
			}
			if got != (SSOIdentity{}) {
				t.Fatalf("Exchange() identity = %+v, want zero SSOIdentity", got)
			}
			counts := transport.byteCounts()
			if len(counts) == 0 {
				t.Fatalf("expected at least one response from %s", tc.path)
			}
			for i, read := range counts {
				if read == 0 || read > ssoMaxResponseSize+1 {
					t.Fatalf("response %d bytes read from %s = %d, want 1..%d", i, tc.path, read, ssoMaxResponseSize+1)
				}
			}
			if tc.path != "/userinfo" && userInfoHits.Load() != 0 {
				t.Fatalf("userinfo endpoint hit %d times, want 0", userInfoHits.Load())
			}
		})
	}
}
