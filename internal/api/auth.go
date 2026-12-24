package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/auth"
)

func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	n, err := s.cfg.Auth.UserCount(r.Context())
	if err != nil {
		mapErr(w, err)
		return
	}
	u, err := s.cfg.Auth.ResolveRequestUser(r)
	if err != nil && !errors.Is(err, auth.ErrUnauthorized) {
		mapErr(w, err)
		return
	}
	ssoEnabled := s.cfg.SSO != nil && n > 0
	ssoLabel := ""
	ssoAutoRedirect := false
	if ssoEnabled {
		ssoLabel = s.cfg.SSO.Label()
		ssoAutoRedirect = s.cfg.SSO.AutoRedirect()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"needs_setup":        n == 0,
		"authenticated":      u != nil,
		"user":               u,
		"sso_enabled":        ssoEnabled,
		"sso_label":          ssoLabel,
		"sso_auto_redirect":  ssoAutoRedirect,
		"enrichment_enabled": s.cfg.Resolver != nil && s.cfg.Resolver.Enabled(),
	})
}

func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email       string `json:"email"`
		DisplayName string `json:"display_name"`
		Password    string `json:"password"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	u, err := s.cfg.Auth.SetupAdmin(r.Context(), body.Email, body.DisplayName, body.Password)
	if err != nil {
		mapErr(w, err)
		return
	}
	tok, exp, err := s.cfg.Auth.CreateSession(r.Context(), u.ID)
	if err != nil {
		mapErr(w, err)
		return
	}
	s.setSessionCookie(w, tok, exp)
	writeJSON(w, http.StatusCreated, map[string]any{"user": u})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	account, client := "login:"+strings.TrimSpace(strings.ToLower(body.Email)), clientAddr(r)
	if !s.authLimits.allow(w, account, client) {
		return
	}
	release, ok := s.authLimits.acquire(r.Context())
	if !ok {
		return
	}
	u, tok, exp, err := s.cfg.Auth.LoginPassword(r.Context(), body.Email, body.Password)
	release()
	if errors.Is(err, auth.ErrInvalidCreds) {
		s.authLimits.fail(account, client)
	}
	if err != nil {
		mapErr(w, err)
		return
	}
	s.authLimits.succeed(account)
	if err := s.revokePresentedSession(r); err != nil {
		mapErr(w, err)
		return
	}
	s.setSessionCookie(w, tok, exp)
	writeJSON(w, http.StatusOK, map[string]any{"user": u})
}

// revokePresentedSession deletes the server-side row of any session cookie on
// r, so signing in again never leaves the previous session valid.
func (s *Server) revokePresentedSession(r *http.Request) error {
	c, err := r.Cookie(auth.SessionCookieName)
	if err != nil {
		return nil
	}
	if err := s.cfg.Auth.DeleteSession(r.Context(), c.Value); err != nil {
		return fmt.Errorf("revoke prior session: %w", err)
	}
	return nil
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(auth.SessionCookieName); err == nil && c.Value != "" {
		if err := s.cfg.Auth.DeleteSession(r.Context(), c.Value); err != nil {
			mapErr(w, err)
			return
		}
	}
	s.clearSessionCookie(w)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, currentUser(r))
}

func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	var keepSessionToken string
	if strings.TrimSpace(r.Header.Get("Authorization")) == "" {
		if cookie, err := r.Cookie(auth.SessionCookieName); err == nil {
			keepSessionToken = cookie.Value
		}
	}
	userID := currentUser(r).ID
	account, client := "password:"+userID, clientAddr(r)
	if !s.authLimits.allow(w, account, client) {
		return
	}
	release, ok := s.authLimits.acquire(r.Context())
	if !ok {
		return
	}
	err := s.cfg.Auth.ChangePassword(r.Context(), userID, body.CurrentPassword, body.NewPassword, keepSessionToken)
	release()
	if errors.Is(err, auth.ErrWrongPassword) {
		s.authLimits.fail(account, client)
	}
	if err != nil {
		mapErr(w, err)
		return
	}
	s.authLimits.succeed(account)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleSetPassword(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == currentUser(r).ID {
		writeErr(w, http.StatusBadRequest, "use PUT /api/v1/auth/password to change your own password")
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	if err := s.cfg.Auth.SetPassword(r.Context(), id, body.Password); err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleListAPIKeys(w http.ResponseWriter, r *http.Request) {
	keys, err := s.cfg.Auth.ListAPIKeys(r.Context(), currentUser(r).ID)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"api_keys": keys})
}

func (s *Server) handleCreateAPIKey(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	key, raw, err := s.cfg.Auth.CreateAPIKey(r.Context(), currentUser(r).ID, body.Name)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"api_key": key, "token": raw})
}

func (s *Server) handleDeleteAPIKey(w http.ResponseWriter, r *http.Request) {
	if err := s.cfg.Auth.DeleteAPIKey(r.Context(), currentUser(r).ID, r.PathValue("id")); err != nil {
		mapErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.cfg.Auth.ListUsers(r.Context())
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": users})
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email       string `json:"email"`
		DisplayName string `json:"display_name"`
		Password    string `json:"password"`
		Role        string `json:"role"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	if body.Role == "" {
		body.Role = "member"
	}
	u, err := s.cfg.Auth.CreateUser(r.Context(), body.Email, body.DisplayName, body.Password, body.Role)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, u)
}

// apiKeyPrefix marks OnShelf API keys; other Bearer tokens are OIDC access
// tokens when the SSO provider accepts them.
const apiKeyPrefix = "onshelf_"

type accessTokenGrantKey struct{}

// accessTokenGrant returns the OIDC access-token grant that authenticated r,
// or nil for API key and session callers (which are never scope-limited).
func accessTokenGrant(ctx context.Context) *auth.AccessTokenGrant {
	g, _ := ctx.Value(accessTokenGrantKey{}).(*auth.AccessTokenGrant)
	return g
}

// withCaller stores the authenticated user and, for OIDC callers, the grant.
func withCaller(r *http.Request, u *auth.User, grant *auth.AccessTokenGrant) *http.Request {
	ctx := auth.WithUser(r.Context(), u)
	if grant != nil {
		ctx = context.WithValue(ctx, accessTokenGrantKey{}, grant)
	}
	return r.WithContext(ctx)
}

// authenticateBearer resolves a Bearer token: onshelf_ API keys always, and
// any other token as an OIDC access token when the SSO provider accepts them.
func (s *Server) authenticateBearer(ctx context.Context, token string) (*auth.User, *auth.AccessTokenGrant, error) {
	if strings.HasPrefix(token, apiKeyPrefix) || !s.cfg.SSO.AccessTokensEnabled() {
		u, err := s.cfg.Auth.AuthenticateAPIKey(ctx, token)
		return u, nil, err
	}
	g, err := s.cfg.Auth.AuthenticateAccessToken(ctx, s.cfg.SSO, token)
	if err != nil {
		return nil, nil, err
	}
	return g.User, &g, nil
}

// resolveRESTCaller authenticates a REST request by session cookie, API key or
// OIDC access token.
func (s *Server) resolveRESTCaller(r *http.Request) (*auth.User, *auth.AccessTokenGrant, error) {
	if token, ok := bearerToken(r.Header.Values("Authorization")); ok && !strings.HasPrefix(token, apiKeyPrefix) && s.cfg.SSO.AccessTokensEnabled() {
		return s.authenticateBearer(r.Context(), token)
	}
	u, err := s.cfg.Auth.ResolveRequestUser(r)
	return u, nil, err
}

// writeInvalidToken answers a rejected OIDC access token with an RFC 6750
// challenge; the reason is logged, never returned (it holds no raw token).
func writeInvalidToken(w http.ResponseWriter, err error) {
	log.Printf("api: rejected OIDC access token: %v", err)
	w.Header().Set("WWW-Authenticate", `Bearer realm="onshelf", error="invalid_token"`)
	writeErr(w, http.StatusUnauthorized, "invalid_token")
}

// writeInsufficientScope answers an OIDC caller lacking scope (RFC 6750).
func writeInsufficientScope(w http.ResponseWriter, scope string) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="onshelf", error="insufficient_scope", scope="`+scope+`"`)
	writeErr(w, http.StatusForbidden, "insufficient_scope: requires "+scope)
}

// requiredRESTScope is onshelf:read for safe methods, else onshelf:write.
func requiredRESTScope(method string) string {
	if method == http.MethodGet || method == http.MethodHead {
		return auth.ScopeRead
	}
	return auth.ScopeWrite
}

// denyAccessTokens blocks OIDC callers from managing credentials, accounts,
// or provider settings that escape their scope and lifetime limits.
func denyAccessTokens(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if accessTokenGrant(r.Context()) != nil {
			writeErr(w, http.StatusForbidden, "OIDC access tokens cannot manage credentials, accounts, or provider settings")
			return
		}
		next(w, r)
	}
}

// requireSession blocks API key and OIDC access token callers so routes like
// local password change require an authenticated browser session cookie.
func requireSession(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if accessTokenGrant(r.Context()) != nil || strings.TrimSpace(r.Header.Get("Authorization")) != "" {
			writeErr(w, http.StatusForbidden, "session authentication required")
			return
		}
		next(w, r)
	}
}
