package auth

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	// SSOCallbackPath is the required path suffix of the registered redirect URI.
	SSOCallbackPath = "/api/v1/auth/sso/callback"

	ssoHTTPTimeout     = 15 * time.Second
	ssoMaxResponseSize = 1 << 20
	ssoMaxClaimLength  = 255
	ssoMaxGroups       = 255
	defaultAdminGroup  = "admin"
	ssoMaxLabelLength  = 64
	defaultSSOLabel    = "SSO"
)

var (
	// ErrSSOUpstream means the provider could not be reached or answered a
	// discovery, token or UserInfo request with an error.
	ErrSSOUpstream = errors.New("sso provider request failed")
	// ErrSSOInvalidIdentity means the provider answered, but its ID token or
	// UserInfo claims do not prove an acceptable identity.
	ErrSSOInvalidIdentity = errors.New("sso identity rejected")

	defaultSSOScopes = []string{oidc.ScopeOpenID, "profile", "email"}
)

// SSOConfig configures the single optional SSO provider. Set IssuerURL for
// OIDC discovery, or AuthURL + TokenURL + UserInfoURL + Namespace for a trusted
// plain OAuth2 provider; the two modes are mutually exclusive.
type SSOConfig struct {
	ClientID     string
	ClientSecret string
	RedirectURL  string

	IssuerURL string

	AuthURL     string
	TokenURL    string
	UserInfoURL string
	// Namespace is the stable identity namespace for explicit endpoints.
	// Discovery mode always uses the issuer URL.
	Namespace string

	// Scopes defaults to "openid profile email", plus "groups" when TrustAdminRole is enabled.
	Scopes []string
	// Label is the operator-configured provider display label (defaults to "SSO").
	Label string
	// AutoRedirect opts unauthenticated browser visits into automatically
	// starting SSO sign-in once initial local setup is complete.
	AutoRedirect bool
	Policy       SSOPolicy
	// AdminGroup is the exact group name mapped to admin (defaults to "admin").
	AdminGroup string

	// ResourceURI opts discovery mode into accepting RFC 9068 access tokens
	// whose aud contains this exact canonical RFC 8707 resource URI.
	ResourceURI string
	// Introspect additionally requires every access token to be reported
	// active by the discovered RFC 7662 introspection endpoint.
	Introspect bool

	// Transport overrides the base HTTP transport (tests trust a mock CA with
	// it). HTTPS-only, timeout, size and redirect limits always apply on top.
	Transport http.RoundTripper
}

func (c SSOConfig) discovery() bool { return c.IssuerURL != "" }

func (c SSOConfig) validate() error {
	if c.ClientID == "" || c.ClientSecret == "" {
		return errors.New("sso: client ID and client secret are required")
	}
	if err := validateSSORedirectURL(c.RedirectURL); err != nil {
		return err
	}
	if err := validateSSOLabel(c.Label); err != nil {
		return err
	}
	if len(c.AdminGroup) > ssoMaxClaimLength {
		return errors.New("sso: admin group is oversized")
	}
	if err := c.validateAccessTokens(); err != nil {
		return err
	}
	if c.discovery() {
		return c.validateDiscovery()
	}
	return c.validateExplicit()
}

func validateSSOLabel(raw string) error {
	if strings.ContainsFunc(raw, unicode.IsControl) {
		return errors.New("sso: label must not contain control characters")
	}
	if utf8.RuneCountInString(strings.TrimSpace(raw)) > ssoMaxLabelLength {
		return fmt.Errorf("sso: label must be at most %d characters", ssoMaxLabelLength)
	}
	return nil
}

func (c SSOConfig) validateDiscovery() error {
	if c.AuthURL != "" || c.TokenURL != "" || c.UserInfoURL != "" || c.Namespace != "" {
		return errors.New("sso: issuer discovery conflicts with explicit authorization/token/userinfo URLs and namespace; configure one mode")
	}
	if !slices.Contains(c.scopes(), oidc.ScopeOpenID) {
		return errors.New("sso: issuer discovery requires the openid scope")
	}
	return requireHTTPSURL("issuer URL", c.IssuerURL)
}

func (c SSOConfig) validateExplicit() error {
	if c.AuthURL == "" || c.TokenURL == "" || c.UserInfoURL == "" {
		return errors.New("sso: set an issuer URL, or all of the authorization, token and userinfo URLs")
	}
	if strings.TrimSpace(c.Namespace) == "" || len(c.Namespace) > ssoMaxClaimLength {
		return errors.New("sso: explicit endpoints require a stable identity namespace")
	}
	for name, raw := range map[string]string{
		"authorization URL": c.AuthURL,
		"token URL":         c.TokenURL,
		"userinfo URL":      c.UserInfoURL,
	} {
		if err := requireHTTPSURL(name, raw); err != nil {
			return err
		}
	}
	return nil
}

func (c SSOConfig) scopes() []string {
	if len(c.Scopes) == 0 {
		if c.Policy.TrustAdminRole {
			return append(slices.Clone(defaultSSOScopes), "groups")
		}
		return defaultSSOScopes
	}
	return c.Scopes
}

func validateSSORedirectURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("sso: redirect URL must be an absolute http(s) URL")
	}
	if !strings.HasSuffix(u.Path, SSOCallbackPath) || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("sso: redirect URL must end with %s", SSOCallbackPath)
	}
	return nil
}

func requireHTTPSURL(name, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Fragment != "" {
		return fmt.Errorf("sso: %s must be an absolute https URL", name)
	}
	return nil
}

// ssoTransport refuses non-HTTPS provider requests and bounds response bodies.
type ssoTransport struct{ base http.RoundTripper }

func (t ssoTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" {
		return nil, fmt.Errorf("sso: refusing non-https provider request to %s", req.URL.Host)
	}
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body = http.MaxBytesReader(nil, resp.Body, ssoMaxResponseSize)
	return resp, nil
}

type ssoEndpoints struct {
	oauth       oauth2.Config
	userInfoURL string
	verifier    *oidc.IDTokenVerifier // nil for explicit endpoints

	// Set only when access tokens are enabled (discovery mode).
	accessKeys       *oidc.RemoteKeySet
	introspectionURL string // set only when introspection is enabled
}

// SSOProvider runs the authorization code flow against the configured provider.
type SSOProvider struct {
	cfg    SSOConfig
	client *http.Client

	mu        sync.Mutex
	endpoints *ssoEndpoints
	attempt   *ssoDiscoveryAttempt
}

type ssoDiscoveryAttempt struct {
	done      chan struct{}
	endpoints *ssoEndpoints
	err       error
}

// NewSSOProvider validates cfg without contacting the provider. OIDC discovery
// happens on first use and is retried until it succeeds.
func NewSSOProvider(cfg SSOConfig) (*SSOProvider, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	cfg.Label = strings.TrimSpace(cfg.Label)
	if cfg.Label == "" {
		cfg.Label = defaultSSOLabel
	}
	if cfg.AdminGroup == "" {
		cfg.AdminGroup = defaultAdminGroup
	}
	base := cfg.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	p := &SSOProvider{
		cfg: cfg,
		client: &http.Client{
			Transport: ssoTransport{base: base},
			Timeout:   ssoHTTPTimeout,
			// Never follow provider redirects: credentials and tokens must
			// only reach the configured or discovered endpoints.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New("sso: provider redirects are not followed")
			},
		},
	}
	if !cfg.discovery() {
		p.endpoints = &ssoEndpoints{
			oauth:       p.oauthConfig(oauth2.Endpoint{AuthURL: cfg.AuthURL, TokenURL: cfg.TokenURL}),
			userInfoURL: cfg.UserInfoURL,
		}
	}
	return p, nil
}

// Label returns the operator-configured provider display label.
func (p *SSOProvider) Label() string { return p.cfg.Label }

// AutoRedirect reports whether unauthenticated browser visits should
// automatically initiate SSO sign-in.
func (p *SSOProvider) AutoRedirect() bool { return p.cfg.AutoRedirect }

// Policy returns the operator's linking and provisioning permissions.
func (p *SSOProvider) Policy() SSOPolicy { return p.cfg.Policy }

func (p *SSOProvider) namespace() string {
	if p.cfg.discovery() {
		return p.cfg.IssuerURL
	}
	return p.cfg.Namespace
}

func (p *SSOProvider) oauthConfig(endpoint oauth2.Endpoint) oauth2.Config {
	return oauth2.Config{
		ClientID:     p.cfg.ClientID,
		ClientSecret: p.cfg.ClientSecret,
		RedirectURL:  p.cfg.RedirectURL,
		Endpoint:     endpoint,
		Scopes:       p.cfg.scopes(),
	}
}

func (p *SSOProvider) resolveEndpoints(ctx context.Context) (*ssoEndpoints, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("%w: discovery wait: %w", ErrSSOUpstream, err)
	}
	p.mu.Lock()
	if ep := p.endpoints; ep != nil {
		p.mu.Unlock()
		return ep, nil
	}
	attempt := p.attempt
	if attempt == nil {
		attempt = &ssoDiscoveryAttempt{done: make(chan struct{})}
		p.attempt = attempt
		go p.runDiscovery(attempt)
	}
	p.mu.Unlock()

	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("%w: discovery wait: %w", ErrSSOUpstream, ctx.Err())
	case <-attempt.done:
		return attempt.endpoints, attempt.err
	}
}

func (p *SSOProvider) runDiscovery(attempt *ssoDiscoveryAttempt) {
	attempt.endpoints, attempt.err = p.discoverEndpoints()
	p.mu.Lock()
	defer p.mu.Unlock()
	if attempt.err == nil {
		p.endpoints = attempt.endpoints
	}
	p.attempt = nil
	close(attempt.done)
}

func (p *SSOProvider) discoverEndpoints() (*ssoEndpoints, error) {
	// Discovery and later JWKS refreshes are independent of any caller.
	// The shared HTTP client timeout bounds each provider call.
	ctx := oidc.ClientContext(context.Background(), p.client)
	provider, err := oidc.NewProvider(ctx, p.cfg.IssuerURL)
	if err != nil {
		return nil, fmt.Errorf("%w: discovery: %v", ErrSSOUpstream, err)
	}
	var meta struct {
		JWKSURL string `json:"jwks_uri"`
	}
	if err := provider.Claims(&meta); err != nil {
		return nil, fmt.Errorf("%w: discovery metadata: %v", ErrSSOUpstream, err)
	}
	endpoint := provider.Endpoint()
	for name, raw := range map[string]string{
		"discovered authorization endpoint": endpoint.AuthURL,
		"discovered token endpoint":         endpoint.TokenURL,
		"discovered userinfo endpoint":      provider.UserInfoEndpoint(),
		"discovered jwks_uri":               meta.JWKSURL,
	} {
		if err := requireHTTPSURL(name, raw); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrSSOUpstream, err)
		}
	}
	ep := &ssoEndpoints{
		oauth:       p.oauthConfig(endpoint),
		userInfoURL: provider.UserInfoEndpoint(),
		verifier:    provider.Verifier(&oidc.Config{ClientID: p.cfg.ClientID}),
	}
	if err := p.resolveAccessTokenEndpoints(ctx, provider, meta.JWKSURL, ep); err != nil {
		return nil, err
	}
	return ep, nil
}

// AuthCodeURL builds the provider authorization URL for one sign-in attempt
// with an S256 PKCE challenge and, for OIDC discovery, the nonce.
func (p *SSOProvider) AuthCodeURL(state, pkceVerifier, nonce string) (string, error) {
	return p.AuthCodeURLContext(context.Background(), state, pkceVerifier, nonce)
}

// AuthCodeURLContext builds the authorization URL, waiting for discovery only
// while ctx is live.
func (p *SSOProvider) AuthCodeURLContext(ctx context.Context, state, pkceVerifier, nonce string) (string, error) {
	ep, err := p.resolveEndpoints(ctx)
	if err != nil {
		return "", err
	}
	opts := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(pkceVerifier)}
	if ep.verifier != nil {
		opts = append(opts, oidc.Nonce(nonce))
	}
	return ep.oauth.AuthCodeURL(state, opts...), nil
}

// Exchange redeems the authorization code with the PKCE verifier and returns
// the validated identity from the provider's UserInfo endpoint. In discovery
// mode the ID token is verified (issuer, signature, audience, expiry, nonce)
// and its subject must equal the UserInfo subject.
func (p *SSOProvider) Exchange(ctx context.Context, code, pkceVerifier, nonce string) (SSOIdentity, error) {
	ep, err := p.resolveEndpoints(ctx)
	if err != nil {
		return SSOIdentity{}, err
	}
	ctx = context.WithValue(ctx, oauth2.HTTPClient, p.client)
	tok, err := ep.oauth.Exchange(ctx, code, oauth2.VerifierOption(pkceVerifier))
	if err != nil {
		return SSOIdentity{}, tokenExchangeError(err)
	}
	idTokenSubject := ""
	if ep.verifier != nil {
		if idTokenSubject, err = verifyIDToken(ctx, ep.verifier, tok, nonce); err != nil {
			return SSOIdentity{}, err
		}
	}
	claims, err := p.fetchUserInfo(ctx, ep.userInfoURL, tok.AccessToken)
	if err != nil {
		return SSOIdentity{}, err
	}
	if ep.verifier != nil && claims.Subject != idTokenSubject {
		return SSOIdentity{}, fmt.Errorf("%w: userinfo subject does not match ID token subject", ErrSSOInvalidIdentity)
	}
	return claims.identity(p.namespace(), p.cfg.AdminGroup, p.cfg.Policy.TrustAdminRole)
}

// tokenExchangeError drops the provider's response body from the error.
func tokenExchangeError(err error) error {
	var re *oauth2.RetrieveError
	if errors.As(err, &re) && re.Response != nil {
		return fmt.Errorf("%w: token endpoint returned status %d (%q)", ErrSSOUpstream, re.Response.StatusCode, re.ErrorCode)
	}
	return fmt.Errorf("%w: token exchange: %v", ErrSSOUpstream, err)
}

func verifyIDToken(ctx context.Context, verifier *oidc.IDTokenVerifier, tok *oauth2.Token, nonce string) (string, error) {
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		return "", fmt.Errorf("%w: token response has no ID token", ErrSSOInvalidIdentity)
	}
	idToken, err := verifier.Verify(ctx, raw)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrSSOInvalidIdentity, err)
	}
	if nonce == "" || subtle.ConstantTimeCompare([]byte(idToken.Nonce), []byte(nonce)) != 1 {
		return "", fmt.Errorf("%w: ID token nonce mismatch", ErrSSOInvalidIdentity)
	}
	return idToken.Subject, nil
}

type ssoClaims struct {
	Subject       string          `json:"sub"`
	Email         string          `json:"email"`
	EmailVerified bool            `json:"email_verified"`
	Name          string          `json:"name"`
	Groups        json.RawMessage `json:"groups"`
}

func (p *SSOProvider) fetchUserInfo(ctx context.Context, userInfoURL, accessToken string) (ssoClaims, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, userInfoURL, nil)
	if err != nil {
		return ssoClaims{}, fmt.Errorf("%w: build userinfo request: %v", ErrSSOUpstream, err)
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return ssoClaims{}, fmt.Errorf("%w: userinfo: %v", ErrSSOUpstream, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ssoClaims{}, fmt.Errorf("%w: userinfo endpoint returned status %d", ErrSSOUpstream, resp.StatusCode)
	}
	var claims ssoClaims
	dec := json.NewDecoder(resp.Body)
	if err := dec.Decode(&claims); err != nil {
		return ssoClaims{}, fmt.Errorf("%w: userinfo response is not a JSON claims object", ErrSSOUpstream)
	}
	// Only whitespace may follow the claims object, and all of it must fit the
	// transport byte cap (an over-cap read surfaces here as a non-EOF error).
	if err := dec.Decode(&json.RawMessage{}); err != io.EOF {
		return ssoClaims{}, fmt.Errorf("%w: userinfo response has trailing data after the claims object", ErrSSOUpstream)
	}
	return claims, nil
}

// identity validates the claims OnShelf relies on, independently of whatever
// checks the provider or ID token verification already performed. Groups are
// parsed and mapped only when trustAdminRole is true; otherwise they are
// ignored and Role is always "member".
func (c ssoClaims) identity(namespace, adminGroup string, trustAdminRole bool) (SSOIdentity, error) {
	reject := func(reason string) (SSOIdentity, error) {
		return SSOIdentity{}, fmt.Errorf("%w: %s", ErrSSOInvalidIdentity, reason)
	}
	if strings.TrimSpace(c.Subject) == "" || len(c.Subject) > ssoMaxClaimLength {
		return reject("missing or oversized sub claim")
	}
	email := strings.ToLower(strings.TrimSpace(c.Email))
	if addr, err := mail.ParseAddress(email); err != nil || addr.Address != email || len(email) > ssoMaxClaimLength {
		return reject("missing or invalid email claim")
	}
	if !c.EmailVerified {
		return reject("email is not verified by the provider")
	}
	name := strings.TrimSpace(c.Name)
	if name == "" || len(name) > ssoMaxClaimLength {
		return reject("missing or oversized name claim")
	}
	role := "member"
	if trustAdminRole {
		var err error
		if role, err = c.groupRole(adminGroup); err != nil {
			return SSOIdentity{}, err
		}
	}
	return SSOIdentity{Provider: namespace, Subject: c.Subject, Email: email, DisplayName: name, Role: role}, nil
}

// groupRole maps exact group membership, rejecting malformed claims without
// including their content in errors.
func (c ssoClaims) groupRole(adminGroup string) (string, error) {
	// Decode independently so malformed groups reject the identity rather than
	// being treated as an upstream failure. Null array elements are not strings.
	var groups []*string
	if len(c.Groups) != 0 {
		if err := json.Unmarshal(c.Groups, &groups); err != nil {
			return "", fmt.Errorf("%w: invalid groups claim", ErrSSOInvalidIdentity)
		}
	}
	if len(groups) > ssoMaxGroups {
		return "", fmt.Errorf("%w: too many groups", ErrSSOInvalidIdentity)
	}
	role := "member"
	for _, group := range groups {
		if group == nil || len(*group) > ssoMaxClaimLength {
			return "", fmt.Errorf("%w: invalid or oversized group", ErrSSOInvalidIdentity)
		}
		if *group == adminGroup {
			role = "admin"
		}
	}
	return role, nil
}
