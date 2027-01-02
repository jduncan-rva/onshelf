package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/llm"
	"github.com/jduncan-rva/onshelf/internal/metadata"
	"github.com/jduncan-rva/onshelf/internal/openwarnings"
	"github.com/jduncan-rva/onshelf/internal/tenant"
	"github.com/jduncan-rva/onshelf/internal/version"
)

// TenantRouterConfig wires the outer multi-family HTTP handler.
type TenantRouterConfig struct {
	MaxFamilyMembers int
	Control          *db.Control
	Pool             *tenant.Pool
	// Family builds one request's family-bound dependencies from its lease.
	// The router sets Auth, the instance-wide fields below, and the
	// request-context wake hook; the returned Config must not be used after the
	// request returns.
	Family func(ctx context.Context, familyID string, lease *tenant.Lease) (Config, error)
	// Wake schedules a coordinator pass for a family; nil skips wakes.
	Wake func(familyID string)

	AuditLogger             *slog.Logger
	Resolver                *metadata.Resolver
	OpenWarnings            *openwarnings.Service
	ReleaseChecker          *version.ReleaseChecker
	SSO                     *auth.SSOProvider
	CookieSecure            bool
	AllowInstanceAdminRoles bool
	TrustedProxies          []netip.Prefix
}

// TenantRouter is the instance HTTP handler. It serves health, static assets,
// the OpenAPI spec and anonymous auth status without opening a family, routes
// sign-in through the control registry, and dispatches every other API request
// into the caller's family under a pool lease held for the request.
type TenantRouter struct {
	cfg      TenantRouterConfig
	base     *Server // route table and family-free handlers
	own      *http.ServeMux
	handler  http.Handler
	accounts *tenantAccounts
	identity *TenantIdentityRouter

	queryEmbedCache *llm.QueryEmbedCache
	rerankCache     *llm.RerankCache
	limitsMu        sync.Mutex
	limits          map[string]*endpointLimiter // per-family endpoint budgets
}

// familyBinding is the family context of one dispatched request.
type familyBinding struct {
	family   db.Family
	control  *db.Control
	accounts *tenantAccounts
	conn     *sql.DB
	// grant is the OIDC access token the router verified and routed, if any.
	queryEmbedCache         *llm.QueryEmbedCache
	rerankCache             *llm.RerankCache
	grant                   *auth.AccessTokenGrant
	allowInstanceAdminRoles bool
}

func NewTenantRouter(cfg TenantRouterConfig) (*TenantRouter, error) {
	if cfg.Control == nil || cfg.Pool == nil || cfg.Family == nil {
		return nil, errors.New("tenant router requires a control registry, pool and family builder")
	}
	t := &TenantRouter{
		cfg:             cfg,
		accounts:        newTenantAccounts(cfg.Control, cfg.Pool),
		identity:        NewTenantIdentityRouter(cfg.Control, cfg.Pool, cfg.SSO),
		limits:          make(map[string]*endpointLimiter),
		queryEmbedCache: llm.NewQueryEmbedCache(),
		rerankCache:     llm.NewRerankCache(),
	}
	t.accounts.maxMembers = cfg.MaxFamilyMembers
	t.base = newServer(t.instanceConfig(Config{}), newSharedState(cfg.TrustedProxies), newEndpointLimiter(), nil)
	t.base.hasAccounts = t.hasFamilies
	t.own = http.NewServeMux()
	t.own.HandleFunc("GET /api/v1/auth/status", t.handleAuthStatus)
	t.own.HandleFunc("POST /api/v1/auth/setup", requireJSON(t.handleSetup))
	t.own.HandleFunc("POST /api/v1/auth/login", requireJSON(t.handleLogin))
	t.own.HandleFunc("POST /api/v1/auth/logout", t.handleLogout)
	t.own.HandleFunc("GET /api/v1/auth/sso/start", t.base.handleSSOStart)
	t.own.HandleFunc("GET /api/v1/auth/sso/callback", t.handleSSOCallback)
	t.familyRoutes()
	t.handler = protect(http.HandlerFunc(t.route), cfg.CookieSecure)
	return t, nil
}

func (t *TenantRouter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	extendLongDeadline(w, r)
	t.handler.ServeHTTP(w, r)
}

func (t *TenantRouter) instanceConfig(cfg Config) Config {
	cfg.AuditLogger = t.cfg.AuditLogger
	cfg.Resolver = t.cfg.Resolver
	cfg.OpenWarnings = t.cfg.OpenWarnings
	cfg.ReleaseChecker = t.cfg.ReleaseChecker
	cfg.SSO = t.cfg.SSO
	cfg.CookieSecure = t.cfg.CookieSecure
	cfg.TrustedProxies = t.cfg.TrustedProxies
	return cfg
}

// credentialMode selects which credentials may route a request.
type credentialMode uint8

const (
	credentialREST   credentialMode = iota // Bearer (API key or OIDC) first, else session cookie
	credentialNative                       // like REST, but never verifies OIDC tokens
	credentialBearer                       // MCP: Bearer only, never cookies
	credentialCookie                       // offline snapshot: session cookie only
)

func (t *TenantRouter) route(w http.ResponseWriter, r *http.Request) {
	if _, pattern := t.own.Handler(r); pattern != "" {
		t.own.ServeHTTP(w, r) // ServeHTTP, not the returned handler, sets path values
		return
	}
	switch _, pattern := t.base.mux.Handler(r); pattern {
	case "", "/", "GET /api/v1/health", "GET /api/v1/openapi.yaml":
		t.base.mux.ServeHTTP(w, r)
	case "/api/v1/mcp":
		t.dispatch(w, r, credentialBearer)
	case "GET /api/v1/offline-snapshot":
		t.dispatch(w, r, credentialCookie)
	default:
		t.dispatch(w, r, credentialREST)
	}
}

// routedCaller is the family a request's credential selects. Native tokens
// are only parsed here; the family store authenticates them strictly.
type routedCaller struct {
	familyID string
	grant    *auth.AccessTokenGrant
}

func (t *TenantRouter) routeCaller(r *http.Request, mode credentialMode) (routedCaller, error) {
	if mode != credentialCookie {
		values := r.Header.Values("Authorization")
		if len(values) > 1 {
			return routedCaller{}, auth.ErrUnauthorized
		}
		if len(values) == 1 && strings.TrimSpace(values[0]) != "" {
			token, ok := bearerToken(values)
			if !ok {
				return routedCaller{}, auth.ErrUnauthorized
			}
			return t.routeBearer(r.Context(), token, mode != credentialNative)
		}
		if mode == credentialBearer {
			return routedCaller{}, auth.ErrUnauthorized
		}
	}
	c, err := r.Cookie(auth.SessionCookieName)
	if err != nil {
		return routedCaller{}, auth.ErrUnauthorized
	}
	id, ok := auth.SessionFamilyID(c.Value)
	if !ok {
		return routedCaller{}, auth.ErrUnauthorized
	}
	return routedCaller{familyID: id}, nil
}

// routeBearer routes native API keys by their family prefix. Anything that
// looks native but does not parse is rejected and never reaches OIDC.
func (t *TenantRouter) routeBearer(ctx context.Context, token string, allowOIDC bool) (routedCaller, error) {
	native := strings.HasPrefix(token, apiKeyPrefix) || strings.HasPrefix(token, "f.")
	if native || !allowOIDC || !t.cfg.SSO.AccessTokensEnabled() {
		id, ok := auth.APIKeyFamilyID(token)
		if !ok {
			return routedCaller{}, auth.ErrUnauthorized
		}
		return routedCaller{familyID: id}, nil
	}
	g, err := t.identity.AuthenticateAccessToken(ctx, token)
	if err != nil {
		return routedCaller{}, err
	}
	return routedCaller{familyID: g.FamilyID, grant: &g.Grant}, nil
}

func (t *TenantRouter) dispatch(w http.ResponseWriter, r *http.Request, mode credentialMode) {
	caller, err := t.routeCaller(r, mode)
	if err == nil {
		err = t.serveFamily(w, r, caller)
	}
	switch {
	case err == nil:
	case errors.Is(err, auth.ErrInvalidAccessToken):
		t.base.writeInvalidToken(w, r)
	case mode == credentialBearer && errors.Is(err, auth.ErrUnauthorized):
		mcpUnauthorized(w)
	default:
		mapErr(w, err)
	}
}

// serveFamily serves r in the caller's family. It returns an error only when
// nothing has been written yet.
func (t *TenantRouter) serveFamily(w http.ResponseWriter, r *http.Request, caller routedCaller) error {
	fam, lease, err := t.leaseFamily(r.Context(), caller.familyID)
	if err != nil {
		return err
	}
	defer func() {
		if err := lease.Release(); err != nil {
			log.Printf("tenant: release family %s: %v", fam.ID, err)
		}
	}()
	cfg, err := t.cfg.Family(r.Context(), fam.ID, lease)
	if err != nil {
		return fmt.Errorf("build family %s: %w", fam.ID, err)
	}
	if cfg.Auth, err = auth.NewFamilyStore(lease.DB, fam.ID); err != nil {
		return err
	}
	cfg = t.instanceConfig(cfg)
	s := newServer(cfg, t.base.sharedState, t.familyLimits(fam.ID), &familyBinding{
		family: fam, control: t.cfg.Control, accounts: t.accounts, conn: lease.DB, grant: caller.grant,
		queryEmbedCache: t.queryEmbedCache, rerankCache: t.rerankCache,
		allowInstanceAdminRoles: t.cfg.AllowInstanceAdminRoles,
	})
	ctx := WithWorkerWake(r.Context(), t.wakeFamily(fam.ID))
	s.mux.ServeHTTP(w, withAuditFamily(r.WithContext(ctx), fam.ID))
	return nil
}

// wakeFamily binds only the family ID, never the request lease.
func (t *TenantRouter) wakeFamily(familyID string) func() {
	return func() {
		if t.cfg.Wake != nil {
			t.cfg.Wake(familyID)
		}
	}
}

func (t *TenantRouter) familyLimits(familyID string) *endpointLimiter {
	t.limitsMu.Lock()
	defer t.limitsMu.Unlock()
	l := t.limits[familyID]
	if l == nil {
		l = newEndpointLimiter()
		t.limits[familyID] = l
	}
	return l
}

// leaseFamily leases a registered, active family through the pool's active
// admission. Unknown, malformed and inactive IDs are ErrUnauthorized and never
// open storage, so forged tokens cannot create storage or reveal which
// families exist.
func (t *TenantRouter) leaseFamily(ctx context.Context, familyID string) (db.Family, *tenant.Lease, error) {
	fam, lease, err := t.cfg.Pool.AcquireActive(ctx, t.cfg.Control, familyID)
	if errors.Is(err, tenant.ErrInactive) || errors.Is(err, tenant.ErrInvalidFamily) {
		return db.Family{}, nil, auth.ErrUnauthorized
	}
	if err != nil {
		return db.Family{}, nil, err
	}
	return fam, lease, nil
}

// withFamily runs fn against the family's strict auth store under a lease.
func (t *TenantRouter) withFamily(ctx context.Context, familyID string, fn func(db.Family, *auth.Store) error) (err error) {
	fam, lease, err := t.leaseFamily(ctx, familyID)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lease.Release()) }()
	store, err := auth.NewFamilyStore(lease.DB, fam.ID)
	if err != nil {
		return err
	}
	return fn(fam, store)
}

func (t *TenantRouter) hasFamilies(ctx context.Context) (bool, error) {
	families, err := t.cfg.Control.ListFamilies(ctx)
	return len(families) > 0, err
}

func (t *TenantRouter) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	set, err := t.hasFamilies(r.Context())
	if err != nil {
		mapErr(w, err)
		return
	}
	user, err := t.statusUser(r)
	if err != nil {
		mapErr(w, err)
		return
	}
	ssoEnabled := t.cfg.SSO != nil && set
	ssoLabel := ""
	ssoAutoRedirect := false
	if ssoEnabled {
		ssoLabel = t.cfg.SSO.Label()
		ssoAutoRedirect = t.cfg.SSO.AutoRedirect()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"needs_setup":        !set,
		"authenticated":      user != nil,
		"user":               user,
		"sso_enabled":        ssoEnabled,
		"sso_label":          ssoLabel,
		"sso_auto_redirect":  ssoAutoRedirect,
		"enrichment_enabled": t.cfg.Resolver != nil && t.cfg.Resolver.Enabled(),
	})
}

// statusUser resolves a native session or API key caller; anything else is
// anonymous and discloses no family.
func (t *TenantRouter) statusUser(r *http.Request) (*userPayload, error) {
	caller, err := t.routeCaller(r, credentialNative)
	if errors.Is(err, auth.ErrUnauthorized) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out *userPayload
	err = t.withFamily(r.Context(), caller.familyID, func(fam db.Family, store *auth.Store) error {
		u, err := store.ResolveRequestUser(r)
		if err != nil {
			return err
		}
		p, err := familyUserPayload(r.Context(), t.cfg.Control, fam, u, t.cfg.AllowInstanceAdminRoles)
		out = &p
		return err
	})
	if errors.Is(err, auth.ErrUnauthorized) {
		return nil, nil
	}
	return out, err
}

func (t *TenantRouter) handleSetup(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email       string `json:"email"`
		DisplayName string `json:"display_name"`
		Password    string `json:"password"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	sess, err := t.accounts.Setup(r.Context(), body.Email, body.DisplayName, body.Password)
	if err != nil {
		mapErr(w, err)
		return
	}
	t.writeSession(w, r, http.StatusCreated, "auth.setup", sess)
}

func (t *TenantRouter) handleLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	finish, ok := t.base.authLimits.begin(w, r, "login:"+strings.TrimSpace(strings.ToLower(body.Email)))
	if !ok {
		if r.Context().Err() == nil {
			t.base.audit(r, "auth.login", "throttled", "", "account_fingerprint", accountFingerprint(body.Email))
		}
		return
	}
	sess, err := t.accounts.Login(r.Context(), body.Email, body.Password)
	finish(err, errors.Is(err, auth.ErrInvalidCreds))
	if err != nil {
		t.base.audit(r, "auth.login", "failure", "", "account_fingerprint", accountFingerprint(body.Email))
		mapErr(w, err)
		return
	}
	if err := t.revokePresentedSession(r); err != nil {
		mapErr(w, err)
		return
	}
	t.writeSession(w, r, http.StatusOK, "auth.login", sess)
}

// writeSession sets the new session cookie, audits event and writes the
// signed-in User payload.
func (t *TenantRouter) writeSession(w http.ResponseWriter, r *http.Request, status int, event string, sess accountSession) {
	fam, err := t.cfg.Control.Family(r.Context(), sess.FamilyID)
	if err != nil {
		mapErr(w, err)
		return
	}
	p, err := familyUserPayload(r.Context(), t.cfg.Control, fam, sess.User, t.cfg.AllowInstanceAdminRoles)
	if err != nil {
		mapErr(w, err)
		return
	}
	t.base.setSessionCookie(w, sess.Token, sess.Expires)
	t.base.audit(withAuditFamily(withCaller(r, sess.User, nil), fam.ID), event, "success", sess.User.ID)
	writeJSON(w, status, map[string]any{"user": p})
}

// revokePresentedSession deletes any presented session in its own family, so
// signing in again never leaves the previous session valid.
func (t *TenantRouter) revokePresentedSession(r *http.Request) error {
	c, err := r.Cookie(auth.SessionCookieName)
	if err != nil {
		return nil
	}
	id, ok := auth.SessionFamilyID(c.Value)
	if !ok {
		return nil
	}
	err = t.withFamily(r.Context(), id, func(_ db.Family, store *auth.Store) error {
		return store.DeleteSession(r.Context(), c.Value)
	})
	if err != nil && !errors.Is(err, auth.ErrUnauthorized) {
		return fmt.Errorf("revoke prior session: %w", err)
	}
	return nil
}

func (t *TenantRouter) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(auth.SessionCookieName); err == nil {
		if id, ok := auth.SessionFamilyID(c.Value); ok {
			var actor *auth.User
			err := t.withFamily(r.Context(), id, func(_ db.Family, store *auth.Store) error {
				actor, _ = store.AuthenticateSession(r.Context(), c.Value)
				return store.DeleteSession(r.Context(), c.Value)
			})
			if err != nil && !errors.Is(err, auth.ErrUnauthorized) {
				mapErr(w, err)
				return
			}
			if actor != nil {
				r = withAuditFamily(withCaller(r, actor, nil), id)
			}
		}
	}
	t.base.clearSessionCookie(w)
	t.base.audit(r, "auth.logout", "success", "")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (t *TenantRouter) handleSSOCallback(w http.ResponseWriter, r *http.Request) {
	b := t.base
	identity, ok := b.ssoCallbackIdentity(w, r)
	if !ok {
		return
	}
	routed, err := t.identity.ResolveBrowserSSO(r.Context(), identity, t.cfg.SSO.Policy())
	if err != nil {
		b.redirectSSOError(w, r, ssoErrorCode(err), "resolve identity failed: %v", err)
		return
	}
	if err := t.revokePresentedSession(r); err != nil {
		b.redirectSSOError(w, r, "failed", "%v", err)
		return
	}
	var tok string
	var exp time.Time
	err = t.withFamily(r.Context(), routed.FamilyID, func(_ db.Family, store *auth.Store) error {
		var err error
		tok, exp, err = store.CreateSession(r.Context(), routed.User.ID)
		return err
	})
	if err != nil {
		b.redirectSSOError(w, r, ssoErrorCode(err), "create session failed: %v", err)
		return
	}
	b.finishSSOLogin(w, withAuditFamily(withCaller(r, routed.User, nil), routed.FamilyID), routed.User, tok, exp)
}
