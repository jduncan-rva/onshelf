package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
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
	var user *userPayload
	if u != nil {
		p, err := s.userPayload(r.Context(), u)
		if err != nil {
			mapErr(w, err)
			return
		}
		user = &p
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"needs_setup":        n == 0,
		"authenticated":      u != nil,
		"user":               user,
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
	s.audit(withCaller(r, u, nil), "auth.setup", "success", u.ID)
	s.writeUser(w, r, http.StatusCreated, u, true)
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
	finish, ok := s.authLimits.begin(w, r, "login:"+strings.TrimSpace(strings.ToLower(body.Email)))
	if !ok {
		if r.Context().Err() == nil {
			s.audit(r, "auth.login", "throttled", "", "account_fingerprint", accountFingerprint(body.Email))
		}
		return
	}
	u, tok, exp, err := s.cfg.Auth.LoginPassword(r.Context(), body.Email, body.Password)
	finish(err, errors.Is(err, auth.ErrInvalidCreds))
	if err != nil {
		s.audit(r, "auth.login", "failure", "", "account_fingerprint", accountFingerprint(body.Email))
		mapErr(w, err)
		return
	}
	if err := s.revokePresentedSession(r); err != nil {
		mapErr(w, err)
		return
	}
	s.setSessionCookie(w, tok, exp)
	s.audit(withCaller(r, u, nil), "auth.login", "success", u.ID)
	s.writeUser(w, r, http.StatusOK, u, true)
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
	u, _, _ := s.resolveRESTCaller(r)
	if c, err := r.Cookie(auth.SessionCookieName); err == nil && c.Value != "" {
		if err := s.cfg.Auth.DeleteSession(r.Context(), c.Value); err != nil {
			mapErr(w, err)
			return
		}
	}
	s.clearSessionCookie(w)
	if u != nil {
		r = withCaller(r, u, nil)
	}
	s.audit(r, "auth.logout", "success", "")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	s.writeUser(w, r, http.StatusOK, currentUser(r), false)
}

// userPayload is the User contract: the account plus its family context.
// allow_instance_admin_roles reports whether ONSHELF_ALLOW_INSTANCE_ADMIN_ROLES is enabled.
type userPayload struct {
	*auth.User
	FamilyID                string `json:"family_id"`
	FamilyName              string `json:"family_name"`
	IsInstanceAdmin         bool   `json:"is_instance_admin"`
	AllowInstanceAdminRoles bool   `json:"allow_instance_admin_roles"`
}

func familyUserPayload(ctx context.Context, control *db.Control, family db.Family, u *auth.User, allowRoles bool) (userPayload, error) {
	admin, err := control.IsInstanceAdmin(ctx, family.ID, u.ID)
	if err != nil {
		return userPayload{}, err
	}
	return userPayload{
		User:                    u,
		FamilyID:                family.ID,
		FamilyName:              family.Name,
		IsInstanceAdmin:         admin,
		AllowInstanceAdminRoles: allowRoles,
	}, nil
}

// standaloneFamilyID is the reserved stable family_id reported by a standalone
// single-household Server so User and offline-snapshot share one nonempty
// (family_id, user_id) cache identity key.
const standaloneFamilyID = "standalone"

func (s *Server) familyID() string {
	if s.tenant != nil {
		return s.tenant.family.ID
	}
	return standaloneFamilyID
}

func (s *Server) userPayload(ctx context.Context, u *auth.User) (userPayload, error) {
	if s.tenant != nil {
		return familyUserPayload(ctx, s.tenant.control, s.tenant.family, u, s.tenant.allowInstanceAdminRoles)
	}
	return userPayload{User: u, FamilyID: standaloneFamilyID, IsInstanceAdmin: u.Role == "admin"}, nil
}

// isInstanceAdmin reports the control.db grant for family-routed callers; a
// standalone single-household Server treats its admins as the instance.
func (s *Server) isInstanceAdmin(ctx context.Context, u *auth.User) (bool, error) {
	if s.tenant != nil {
		return s.tenant.control.IsInstanceAdmin(ctx, s.tenant.family.ID, u.ID)
	}
	return u.Role == "admin", nil
}

// writeUser writes u as a User payload, wrapped as {"user": ...} when wrap.
func (s *Server) writeUser(w http.ResponseWriter, r *http.Request, status int, u *auth.User, wrap bool) {
	p, err := s.userPayload(r.Context(), u)
	if err != nil {
		mapErr(w, err)
		return
	}
	if wrap {
		writeJSON(w, status, map[string]any{"user": p})
		return
	}
	writeJSON(w, status, p)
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
	finish, ok := s.authLimits.begin(w, r, "password:"+userID)
	if !ok {
		if r.Context().Err() == nil {
			s.audit(r, "auth.password_change", "throttled", userID)
		}
		return
	}
	err := s.cfg.Auth.ChangePassword(r.Context(), userID, body.CurrentPassword, body.NewPassword, keepSessionToken)
	finish(err, errors.Is(err, auth.ErrWrongPassword))
	if err != nil {
		s.audit(r, "auth.password_change", "failure", userID)
		mapErr(w, err)
		return
	}
	s.audit(r, "auth.password_change", "success", userID)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleSetPassword(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == currentUser(r).ID {
		writeErr(w, http.StatusBadRequest, "use PUT /api/v1/auth/password to change your own password")
		return
	}
	if s.tenant != nil {
		granted, err := s.tenant.control.IsInstanceAdmin(r.Context(), s.tenant.family.ID, id)
		if err == nil && granted {
			var callerGranted bool
			callerGranted, err = s.isInstanceAdmin(r.Context(), currentUser(r))
			if err == nil && !callerGranted {
				s.audit(r, "user.password_reset", "failure", id)
				writeErr(w, http.StatusForbidden, "instance admin grant required")
				return
			}
		}
		if err != nil {
			s.audit(r, "user.password_reset", "failure", id)
			mapErr(w, err)
			return
		}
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
	s.audit(r, "user.password_reset", "success", id)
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
	s.audit(r, "api_key.create", "success", key.ID)
	writeJSON(w, http.StatusCreated, map[string]any{"api_key": key, "token": raw})
}

func (s *Server) handleDeleteAPIKey(w http.ResponseWriter, r *http.Request) {
	if err := s.cfg.Auth.DeleteAPIKey(r.Context(), currentUser(r).ID, r.PathValue("id")); err != nil {
		mapErr(w, err)
		return
	}
	s.audit(r, "api_key.revoke", "success", r.PathValue("id"))
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.cfg.Auth.ListUsers(r.Context())
	if err != nil {
		mapErr(w, err)
		return
	}
	out := make([]userPayload, len(users))
	for i := range users {
		if out[i], err = s.userPayload(r.Context(), &users[i]); err != nil {
			mapErr(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": out})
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
	var u *auth.User
	var err error
	if s.tenant != nil {
		u, err = s.tenant.accounts.CreateUser(r.Context(), s.tenant.conn, s.tenant.family.ID, body.Email, body.DisplayName, body.Password, body.Role)
	} else {
		u, err = s.cfg.Auth.CreateUser(r.Context(), body.Email, body.DisplayName, body.Password, body.Role)
	}
	if err != nil {
		if errors.Is(err, errFamilyMemberLimit) {
			s.audit(r, "family_limit", "denied", "", "limit", "members", "max", s.tenant.accounts.maxMembers)
		}
		mapErr(w, err)
		return
	}
	s.audit(r, "user.create", "success", u.ID)
	s.writeUser(w, r, http.StatusCreated, u, false)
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
	if s.tenant != nil {
		// The router verified and routed this token before leasing the family.
		if g := s.tenant.grant; g != nil {
			return g.User, g, nil
		}
		return nil, nil, auth.ErrInvalidAccessToken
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

// writeInvalidToken records a fixed invalid_token auth failure in the audit
// log and writes an RFC 6750 401 challenge. The response carries no detail
// about the rejected token.
func (s *Server) writeInvalidToken(w http.ResponseWriter, r *http.Request) {
	s.audit(r, "auth.access_token", "failure", "", "reason", "invalid_token")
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
