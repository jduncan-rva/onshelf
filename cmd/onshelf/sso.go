package main

import (
	"fmt"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/auth"
)

const ssoEnvPrefix = "ONSHELF_SSO_"

var ssoEnvNames = []string{
	"CLIENT_ID", "CLIENT_SECRET", "REDIRECT_URL",
	"ISSUER_URL",
	"AUTH_URL", "TOKEN_URL", "USERINFO_URL", "NAMESPACE",
	"SCOPES", "LABEL", "AUTO_REDIRECT",
	"ALLOW_EMAIL_LINKING", "ALLOW_PROVISIONING", "TRUST_ADMIN_ROLE", "ADMIN_GROUP",
	"RESOURCE_URI", "INTROSPECTION",
}

// ssoProviderFromEnv builds the optional SSO provider from ONSHELF_SSO_*
// settings. It returns nil when none are set (SSO disabled) and an error when
// the configuration is partial, conflicting or invalid.
func ssoProviderFromEnv(getenv func(string) string) (*auth.SSOProvider, error) {
	env := make(map[string]string, len(ssoEnvNames))
	configured := false
	for _, name := range ssoEnvNames {
		env[name] = strings.TrimSpace(getenv(ssoEnvPrefix + name))
		configured = configured || env[name] != ""
	}
	if !configured {
		return nil, nil
	}

	cfg := auth.SSOConfig{
		ClientID:     env["CLIENT_ID"],
		ClientSecret: env["CLIENT_SECRET"],
		RedirectURL:  env["REDIRECT_URL"],
		IssuerURL:    env["ISSUER_URL"],
		AuthURL:      env["AUTH_URL"],
		TokenURL:     env["TOKEN_URL"],
		UserInfoURL:  env["USERINFO_URL"],
		Namespace:    env["NAMESPACE"],
		Scopes:       strings.Fields(env["SCOPES"]),
		Label:        env["LABEL"],
		AdminGroup:   env["ADMIN_GROUP"],
		ResourceURI:  env["RESOURCE_URI"],
	}
	for name, dst := range map[string]*bool{
		"AUTO_REDIRECT":       &cfg.AutoRedirect,
		"ALLOW_EMAIL_LINKING": &cfg.Policy.AllowEmailLinking,
		"ALLOW_PROVISIONING":  &cfg.Policy.AllowProvisioning,
		"TRUST_ADMIN_ROLE":    &cfg.Policy.TrustAdminRole,
		"INTROSPECTION":       &cfg.Introspect,
	} {
		switch env[name] {
		case "", "0":
		case "1":
			*dst = true
		default:
			return nil, fmt.Errorf("%s%s must be 0 or 1", ssoEnvPrefix, name)
		}
	}
	return auth.NewSSOProvider(cfg)
}

// cookieSecureWarning returns a startup warning when SSO redirects over HTTPS
// but session cookies are not marked Secure. It returns "" otherwise.
func cookieSecureWarning(cookieSecure bool, ssoRedirectURL string) string {
	if cookieSecure || !strings.HasPrefix(strings.ToLower(strings.TrimSpace(ssoRedirectURL)), "https://") {
		return ""
	}
	return "ONSHELF_SSO_REDIRECT_URL uses https:// but ONSHELF_COOKIE_SECURE is not 1: session cookies will not be marked Secure; set ONSHELF_COOKIE_SECURE=1 behind HTTPS"
}
