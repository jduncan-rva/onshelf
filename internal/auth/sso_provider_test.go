package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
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
		"label newline":              func(c *SSOConfig) { c.Label = "Sadie\nAuth" },
		"label tab":                  func(c *SSOConfig) { c.Label = "\t" },
		"label del":                  func(c *SSOConfig) { c.Label = "Sadie\x7f" },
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
	valid := ssoClaims{Subject: "sub-1", Email: " Reader@Example.Test ", EmailVerified: true, Name: " Reader ", Role: "Admin"}
	got, err := valid.identity("idp")
	want := SSOIdentity{Provider: "idp", Subject: "sub-1", Email: "reader@example.test", DisplayName: "Reader", Role: "admin"}
	if err != nil || got != want {
		t.Fatalf("identity = %+v (err=%v), want %+v", got, err, want)
	}
	noRole := valid
	noRole.Role = ""
	if got, err := noRole.identity("idp"); err != nil || got.Role != "" {
		t.Fatalf("omitted role: %+v %v", got, err)
	}

	for name, mutate := range map[string]func(*ssoClaims){
		"blank sub":         func(c *ssoClaims) { c.Subject = " " },
		"oversized sub":     func(c *ssoClaims) { c.Subject = strings.Repeat("s", ssoMaxClaimLength+1) },
		"missing email":     func(c *ssoClaims) { c.Email = "" },
		"email without @":   func(c *ssoClaims) { c.Email = "reader" },
		"email with name":   func(c *ssoClaims) { c.Email = "Reader <reader@example.test>" },
		"unverified email":  func(c *ssoClaims) { c.EmailVerified = false },
		"blank name":        func(c *ssoClaims) { c.Name = "  " },
		"unrecognized role": func(c *ssoClaims) { c.Role = "owner" },
	} {
		c := valid
		mutate(&c)
		if _, err := c.identity("idp"); !errors.Is(err, ErrSSOInvalidIdentity) {
			t.Fatalf("%s: got %v, want ErrSSOInvalidIdentity", name, err)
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
	if _, err := dp.AuthCodeURL("state", "verifier", "nonce"); !errors.Is(err, ErrSSOUpstream) {
		t.Fatalf("auth url with failing discovery: %v", err)
	}
}
