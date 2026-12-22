package api

import (
	"errors"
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
	u, err := s.cfg.Auth.AuthenticatePassword(r.Context(), body.Email, body.Password)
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
	writeJSON(w, http.StatusOK, map[string]any{"user": u})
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
	if err := s.cfg.Auth.ChangePassword(r.Context(), currentUser(r).ID, body.CurrentPassword, body.NewPassword, keepSessionToken); err != nil {
		mapErr(w, err)
		return
	}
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
