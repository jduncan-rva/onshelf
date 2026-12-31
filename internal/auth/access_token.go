package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
)

// OAuth scopes OnShelf grants to OIDC access tokens. Write implies read.
const (
	ScopeRead  = "onshelf:read"
	ScopeWrite = "onshelf:write"
)

const (
	accessTokenSkew    = time.Minute
	accessTokenMaxSize = 16 << 10
)

// ErrInvalidAccessToken means a Bearer access token was rejected: it is
// malformed, fails verification, is inactive, could not be verified because
// the provider failed (fail closed), or its subject is not linked to a local
// user. Errors wrapping it never contain the raw token. Any other error from
// AuthenticateAccessToken is a local store failure.
var ErrInvalidAccessToken = errors.New("invalid access token")

// AccessTokenGrant is the local user an OIDC access token authenticates and
// the OnShelf scopes it grants.
type AccessTokenGrant struct {
	User   *User
	Scopes []string
}

// Allows reports whether the grant carries scope; onshelf:write implies
// onshelf:read. Scopes never affect the user's role.
func (g AccessTokenGrant) Allows(scope string) bool {
	for _, s := range g.Scopes {
		if s == scope || (scope == ScopeRead && s == ScopeWrite) {
			return true
		}
	}
	return false
}

// AccessTokensEnabled reports whether OIDC access tokens are accepted.
func (p *SSOProvider) AccessTokensEnabled() bool { return p != nil && p.cfg.ResourceURI != "" }

// VerifiedAccessToken is an RFC 9068 access token that passed provider
// verification (header, signature, issuer, audience, timestamps, and optional
// introspection) before local linked-user resolution.
type VerifiedAccessToken struct {
	Issuer  string
	Subject string
	Scopes  []string
}

// VerifyAccessToken verifies an RFC 9068 access token against the configured
// OIDC issuer without consulting a user store. p may be nil (SSO disabled).
func (p *SSOProvider) VerifyAccessToken(ctx context.Context, raw string) (VerifiedAccessToken, error) {
	if !p.AccessTokensEnabled() {
		return VerifiedAccessToken{}, invalidAccessToken("access tokens are not enabled")
	}
	claims, err := p.verifyAccessToken(ctx, raw)
	if err != nil {
		return VerifiedAccessToken{}, err
	}
	return VerifiedAccessToken{
		Issuer:  p.namespace(),
		Subject: claims.Subject,
		Scopes:  claims.grantedScopes(),
	}, nil
}

// ResolveAccessToken maps an already verified access token's (issuer, subject)
// to an existing linked local user. When expectedUserID is non-empty, the
// local link must resolve to that exact user ID. It never links or provisions.
func (s *Store) ResolveAccessToken(ctx context.Context, tok VerifiedAccessToken, expectedUserID string) (AccessTokenGrant, error) {
	if strings.TrimSpace(tok.Issuer) == "" || strings.TrimSpace(tok.Subject) == "" {
		return AccessTokenGrant{}, invalidAccessToken("missing verified issuer or subject")
	}
	u, err := s.LinkedSSOUser(ctx, tok.Issuer, tok.Subject)
	if err != nil {
		return AccessTokenGrant{}, err
	}
	if u == nil || (expectedUserID != "" && u.ID != expectedUserID) {
		return AccessTokenGrant{}, invalidAccessToken("subject is not linked to a local user")
	}
	return AccessTokenGrant{User: u, Scopes: slices.Clone(tok.Scopes)}, nil
}

// AuthenticateAccessToken verifies an RFC 9068 access token from the
// configured OIDC issuer and maps its (iss, sub) to an already linked local
// user. It never links or provisions accounts. p may be nil (SSO disabled).
func (s *Store) AuthenticateAccessToken(ctx context.Context, p *SSOProvider, raw string) (AccessTokenGrant, error) {
	tok, err := p.VerifyAccessToken(ctx, raw)
	if err != nil {
		return AccessTokenGrant{}, err
	}
	return s.ResolveAccessToken(ctx, tok, "")
}

func invalidAccessToken(reason string) error {
	return fmt.Errorf("%w: %s", ErrInvalidAccessToken, reason)
}

// accessTokenUpstream fails closed: provider errors reject the token.
func accessTokenUpstream(err error) error {
	return fmt.Errorf("%w: %w", ErrInvalidAccessToken, err)
}

func (c SSOConfig) validateAccessTokens() error {
	if c.ResourceURI == "" {
		if c.Introspect {
			return errors.New("sso: access token introspection requires a resource URI")
		}
		return nil
	}
	if !c.discovery() {
		return errors.New("sso: access token resource URI requires issuer discovery")
	}
	u, err := url.Parse(c.ResourceURI)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("sso: resource URI must be an absolute https URL without query or fragment")
	}
	return nil
}

// resolveAccessTokenEndpoints records the validated JWKS and, when enabled,
// introspection endpoints for access-token verification.
func (p *SSOProvider) resolveAccessTokenEndpoints(ctx context.Context, provider *oidc.Provider, jwksURL string, ep *ssoEndpoints) error {
	if !p.AccessTokensEnabled() {
		return nil
	}
	if p.cfg.Introspect {
		var meta struct {
			Introspection string `json:"introspection_endpoint"`
		}
		if err := provider.Claims(&meta); err != nil {
			return fmt.Errorf("%w: discovery metadata: %v", ErrSSOUpstream, err)
		}
		if err := requireHTTPSURL("discovered introspection endpoint", meta.Introspection); err != nil {
			return fmt.Errorf("%w: %v", ErrSSOUpstream, err)
		}
		ep.introspectionURL = meta.Introspection
	}
	ep.accessKeys = oidc.NewRemoteKeySet(ctx, jwksURL)
	return nil
}

type accessTokenClaims struct {
	Issuer    string         `json:"iss"`
	Subject   string         `json:"sub"`
	Audience  accessTokenAud `json:"aud"`
	Expiry    *json.Number   `json:"exp"`
	NotBefore *json.Number   `json:"nbf"`
	IssuedAt  *json.Number   `json:"iat"`
	ID        string         `json:"jti"`
	Scope     string         `json:"scope"`
}

// accessTokenAud accepts the JWT aud claim as a string or array of strings.
type accessTokenAud []string

func (a *accessTokenAud) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*a = accessTokenAud{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return errors.New("aud must be a string or array of strings")
	}
	*a = many
	return nil
}

func (p *SSOProvider) verifyAccessToken(ctx context.Context, raw string) (accessTokenClaims, error) {
	if err := checkAccessTokenHeader(raw); err != nil {
		return accessTokenClaims{}, err
	}
	ep, err := p.resolveEndpoints(ctx)
	if err != nil {
		return accessTokenClaims{}, accessTokenUpstream(err)
	}
	// The header was checked above, so only RS256 signatures reach the key
	// set; it refetches the JWKS when no cached key verifies (rotation).
	payload, err := ep.accessKeys.VerifySignature(ctx, raw)
	if err != nil {
		return accessTokenClaims{}, invalidAccessToken("signature verification failed: " + err.Error())
	}
	var claims accessTokenClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return accessTokenClaims{}, invalidAccessToken("claims are not a valid JSON object")
	}
	if err := claims.validate(p.cfg.IssuerURL, p.cfg.ResourceURI, time.Now()); err != nil {
		return accessTokenClaims{}, err
	}
	if p.cfg.Introspect {
		if err := p.introspect(ctx, ep.introspectionURL, raw); err != nil {
			return accessTokenClaims{}, err
		}
	}
	return claims, nil
}

// checkAccessTokenHeader enforces an RS256 compact JWS typed as an RFC 9068
// access token, without key-location or critical-extension header params.
func checkAccessTokenHeader(raw string) error {
	if len(raw) > accessTokenMaxSize {
		return invalidAccessToken("token is oversized")
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return invalidAccessToken("token is not a compact JWS")
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return invalidAccessToken("header is not base64url")
	}
	var header map[string]json.RawMessage
	if err := json.Unmarshal(b, &header); err != nil {
		return invalidAccessToken("header is not a JSON object")
	}
	for _, name := range []string{"jku", "x5u", "jwk", "x5c", "crit"} {
		if _, ok := header[name]; ok {
			return invalidAccessToken("header parameter " + name + " is not allowed")
		}
	}
	var alg, typ string
	if json.Unmarshal(header["alg"], &alg) != nil || alg != "RS256" {
		return invalidAccessToken("alg must be RS256")
	}
	if json.Unmarshal(header["typ"], &typ) != nil || (!strings.EqualFold(typ, "at+jwt") && !strings.EqualFold(typ, "application/at+jwt")) {
		return invalidAccessToken("typ must be at+jwt")
	}
	return nil
}

func (c accessTokenClaims) validate(issuer, resource string, now time.Time) error {
	if c.Issuer != issuer {
		return invalidAccessToken("issuer mismatch")
	}
	if !slices.Contains(c.Audience, resource) {
		return invalidAccessToken("audience does not contain the resource URI")
	}
	if strings.TrimSpace(c.Subject) == "" || len(c.Subject) > ssoMaxClaimLength {
		return invalidAccessToken("missing or oversized sub claim")
	}
	if strings.TrimSpace(c.ID) == "" {
		return invalidAccessToken("missing jti claim")
	}
	exp, err := numericDate(c.Expiry)
	if err != nil || !now.Before(exp.Add(accessTokenSkew)) {
		return invalidAccessToken("missing or expired exp claim")
	}
	iat, err := numericDate(c.IssuedAt)
	if err != nil || iat.After(now.Add(accessTokenSkew)) {
		return invalidAccessToken("missing or future iat claim")
	}
	if c.NotBefore != nil {
		if nbf, err := numericDate(c.NotBefore); err != nil || nbf.After(now.Add(accessTokenSkew)) {
			return invalidAccessToken("token is not yet valid")
		}
	}
	return nil
}

func numericDate(n *json.Number) (time.Time, error) {
	if n == nil {
		return time.Time{}, errors.New("missing")
	}
	f, err := n.Float64()
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(int64(f), 0), nil
}

func (c accessTokenClaims) grantedScopes() []string {
	var out []string
	for _, s := range strings.Fields(c.Scope) {
		if (s == ScopeRead || s == ScopeWrite) && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// introspect asks the RFC 7662 endpoint whether the token is active,
// authenticating with the SSO client credentials; any failure rejects it.
func (p *SSOProvider) introspect(ctx context.Context, endpoint, raw string) error {
	form := url.Values{"token": {raw}, "token_type_hint": {"access_token"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return accessTokenUpstream(fmt.Errorf("%w: could not build introspection request", ErrSSOUpstream))
	}
	req.SetBasicAuth(url.QueryEscape(p.cfg.ClientID), url.QueryEscape(p.cfg.ClientSecret))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return accessTokenUpstream(fmt.Errorf("%w: introspection request failed", ErrSSOUpstream))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return accessTokenUpstream(fmt.Errorf("%w: introspection endpoint returned status %d", ErrSSOUpstream, resp.StatusCode))
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return accessTokenUpstream(fmt.Errorf("%w: could not read introspection response", ErrSSOUpstream))
	}
	var result struct {
		Active *bool `json:"active"`
	}
	if err := json.Unmarshal(body, &result); err != nil || result.Active == nil {
		return accessTokenUpstream(fmt.Errorf("%w: introspection response is not a valid JSON object", ErrSSOUpstream))
	}
	if !*result.Active {
		return invalidAccessToken("token is not active")
	}
	return nil
}
