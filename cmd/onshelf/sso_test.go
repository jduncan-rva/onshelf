package main

import (
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
)

func envFrom(env map[string]string) func(string) string {
	return func(key string) string { return env[key] }
}

var ssoDiscoveryEnv = map[string]string{
	"ONSHELF_SSO_CLIENT_ID":     "client",
	"ONSHELF_SSO_CLIENT_SECRET": "secret",
	"ONSHELF_SSO_REDIRECT_URL":  "https://onshelf.example.test/api/v1/auth/sso/callback",
	"ONSHELF_SSO_ISSUER_URL":    "https://idp.example.test",
}

var ssoExplicitEnv = map[string]string{
	"ONSHELF_SSO_CLIENT_ID":           "client",
	"ONSHELF_SSO_CLIENT_SECRET":       "secret",
	"ONSHELF_SSO_REDIRECT_URL":        "https://onshelf.example.test/api/v1/auth/sso/callback",
	"ONSHELF_SSO_AUTH_URL":            "https://idp.example.test/oauth/authorize",
	"ONSHELF_SSO_TOKEN_URL":           "https://idp.example.test/oauth/token",
	"ONSHELF_SSO_USERINFO_URL":        "https://idp.example.test/oauth/userinfo",
	"ONSHELF_SSO_NAMESPACE":           "idp",
	"ONSHELF_SSO_SCOPES":              "profile email",
	"ONSHELF_SSO_LABEL":               "  Authentik  ",
	"ONSHELF_SSO_ALLOW_EMAIL_LINKING": "1",
}

// withEnv returns a copy of base with key set to value.
func withEnv(base map[string]string, key, value string) map[string]string {
	out := map[string]string{}
	for k, v := range base {
		out[k] = v
	}
	out[key] = value
	return out
}

func TestSSOProviderFromEnv(t *testing.T) {
	t.Parallel()
	// Unset (or unrelated) configuration disables SSO without error.
	if p, err := ssoProviderFromEnv(envFrom(map[string]string{"ONSHELF_ADDR": ":8085"})); p != nil || err != nil {
		t.Fatalf("unset config: provider=%v err=%v", p, err)
	}

	p, err := ssoProviderFromEnv(envFrom(ssoDiscoveryEnv))
	if err != nil || p == nil {
		t.Fatalf("discovery config: provider=%v err=%v", p, err)
	}
	if p.Label() != "SSO" {
		t.Fatalf("default label = %q, want SSO", p.Label())
	}
	if p.AutoRedirect() {
		t.Fatal("unset AUTO_REDIRECT must default to false")
	}
	if pol := p.Policy(); pol != (auth.SSOPolicy{}) {
		t.Fatalf("unset policy must default to false: %+v", pol)
	}
	p, err = ssoProviderFromEnv(envFrom(withEnv(ssoDiscoveryEnv, "ONSHELF_SSO_AUTO_REDIRECT", "0")))
	if err != nil || p == nil || p.AutoRedirect() {
		t.Fatalf("AUTO_REDIRECT=0: provider=%v err=%v", p, err)
	}
	p, err = ssoProviderFromEnv(envFrom(withEnv(ssoDiscoveryEnv, "ONSHELF_SSO_AUTO_REDIRECT", "1")))
	if err != nil || p == nil || !p.AutoRedirect() {
		t.Fatalf("AUTO_REDIRECT=1: provider=%v err=%v", p, err)
	}
	p, err = ssoProviderFromEnv(envFrom(withEnv(ssoDiscoveryEnv, "ONSHELF_SSO_LABEL", "   ")))
	if err != nil || p == nil || p.Label() != "SSO" {
		t.Fatalf("blank label config: provider=%v err=%v", p, err)
	}
	p, err = ssoProviderFromEnv(envFrom(ssoExplicitEnv))
	if err != nil || p == nil {
		t.Fatalf("explicit config: provider=%v err=%v", p, err)
	}
	if p.Label() != "Authentik" {
		t.Fatalf("trimmed label = %q, want Authentik", p.Label())
	}
	if pol := p.Policy(); pol != (auth.SSOPolicy{AllowEmailLinking: true}) {
		t.Fatalf("explicit policy: %+v", pol)
	}
	if p.AccessTokensEnabled() {
		t.Fatal("access tokens must stay disabled without a resource URI")
	}
	p, err = ssoProviderFromEnv(envFrom(ssoAccessTokenEnv))
	if err != nil || p == nil || !p.AccessTokensEnabled() {
		t.Fatalf("access token config: provider=%v err=%v", p, err)
	}
}

var ssoAccessTokenEnv = withEnv(withEnv(ssoDiscoveryEnv,
	"ONSHELF_SSO_RESOURCE_URI", "https://onshelf.example.test/api/v1"),
	"ONSHELF_SSO_INTROSPECTION", "1")

func TestSSOLegacyVariablesAreIgnored(t *testing.T) {
	t.Parallel()
	legacy := map[string]string{
		"ONSHELF_SSO_ALLOW_PROVISIONING": "yes",
		"ONSHELF_SSO_TRUST_ADMIN_ROLE":   "maybe",
		"ONSHELF_SSO_ADMIN_GROUP":        strings.Repeat("g", 999),
	}
	if p, err := ssoProviderFromEnv(envFrom(legacy)); p != nil || err != nil {
		t.Fatalf("legacy variables alone: provider=%v err=%v, want SSO disabled", p, err)
	}
	env := ssoDiscoveryEnv
	for k, v := range legacy {
		env = withEnv(env, k, v)
	}
	p, err := ssoProviderFromEnv(envFrom(env))
	if err != nil || p == nil || p.Policy() != (auth.SSOPolicy{}) {
		t.Fatalf("legacy variables with valid config: provider=%v err=%v", p, err)
	}
}

func TestSSOProviderFromEnvRejectsPartialOrInvalid(t *testing.T) {
	t.Parallel()
	for name, env := range map[string]map[string]string{
		"policy only":               {"ONSHELF_SSO_ALLOW_EMAIL_LINKING": "1"},
		"auto-redirect only":        {"ONSHELF_SSO_AUTO_REDIRECT": "1"},
		"label only":                {"ONSHELF_SSO_LABEL": "Authentik"},
		"client only":               {"ONSHELF_SSO_CLIENT_ID": "client", "ONSHELF_SSO_CLIENT_SECRET": "secret"},
		"missing secret":            withEnv(ssoDiscoveryEnv, "ONSHELF_SSO_CLIENT_SECRET", ""),
		"missing redirect":          withEnv(ssoDiscoveryEnv, "ONSHELF_SSO_REDIRECT_URL", " "),
		"bad redirect path":         withEnv(ssoDiscoveryEnv, "ONSHELF_SSO_REDIRECT_URL", "https://onshelf.example.test/"),
		"http issuer":               withEnv(ssoDiscoveryEnv, "ONSHELF_SSO_ISSUER_URL", "http://idp.example.test"),
		"issuer and explicit":       withEnv(ssoExplicitEnv, "ONSHELF_SSO_ISSUER_URL", "https://idp.example.test"),
		"partial explicit":          withEnv(ssoExplicitEnv, "ONSHELF_SSO_TOKEN_URL", ""),
		"explicit no namespace":     withEnv(ssoExplicitEnv, "ONSHELF_SSO_NAMESPACE", ""),
		"non-boolean policy":        withEnv(ssoDiscoveryEnv, "ONSHELF_SSO_ALLOW_EMAIL_LINKING", "true"),
		"non-boolean auto-redirect": withEnv(ssoDiscoveryEnv, "ONSHELF_SSO_AUTO_REDIRECT", "true"),
		"oversized label":           withEnv(ssoDiscoveryEnv, "ONSHELF_SSO_LABEL", strings.Repeat("a", 65)),
		"control char label":        withEnv(ssoDiscoveryEnv, "ONSHELF_SSO_LABEL", "Authentik\x00Auth"),
		"resource uri only":         {"ONSHELF_SSO_RESOURCE_URI": "https://onshelf.example.test/api/v1"},
		"introspection only":        {"ONSHELF_SSO_INTROSPECTION": "1"},
		"resource uri explicit":     withEnv(ssoExplicitEnv, "ONSHELF_SSO_RESOURCE_URI", "https://onshelf.example.test/api/v1"),
		"introspection no resource": withEnv(ssoDiscoveryEnv, "ONSHELF_SSO_INTROSPECTION", "1"),
		"http resource uri":         withEnv(ssoAccessTokenEnv, "ONSHELF_SSO_RESOURCE_URI", "http://onshelf.example.test/api/v1"),
		"relative resource uri":     withEnv(ssoAccessTokenEnv, "ONSHELF_SSO_RESOURCE_URI", "/api/v1"),
		"resource uri fragment":     withEnv(ssoAccessTokenEnv, "ONSHELF_SSO_RESOURCE_URI", "https://onshelf.example.test/api/v1#x"),
		"non-boolean introspection": withEnv(ssoAccessTokenEnv, "ONSHELF_SSO_INTROSPECTION", "yes"),
	} {
		p, err := ssoProviderFromEnv(envFrom(env))
		if err == nil || p != nil {
			t.Fatalf("%s: provider=%v err=%v, want a config error", name, p, err)
		}
		if !strings.Contains(strings.ToLower(err.Error()), "sso") {
			t.Fatalf("%s: unclear error %q", name, err)
		}
	}
}

func TestCookieSecureWarning(t *testing.T) {
	t.Parallel()
	const https = "https://onshelf.example.test/api/v1/auth/sso/callback"
	for name, tc := range map[string]struct {
		cookieSecure bool
		redirect     string
		warn         bool
	}{
		"https insecure cookie":  {false, https, true},
		"https uppercase scheme": {false, "HTTPS://onshelf.example.test/api/v1/auth/sso/callback", true},
		"https secure cookie":    {true, https, false},
		"http redirect":          {false, "http://onshelf.example.test/api/v1/auth/sso/callback", false},
		"sso disabled":           {false, "", false},
	} {
		if got := cookieSecureWarning(tc.cookieSecure, tc.redirect); (got != "") != tc.warn {
			t.Fatalf("%s: warning=%q, want warn=%v", name, got, tc.warn)
		}
	}
}
