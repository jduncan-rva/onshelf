package api

import (
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/jduncan-rva/onshelf/internal/audiobookshelf"
	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/metadata"
	"github.com/jduncan-rva/onshelf/internal/version"
	"github.com/jduncan-rva/onshelf/web"
)

//go:embed openapi.yaml
var openAPIFS embed.FS

type Config struct {
	Auth           *auth.Store
	Library        *library.Store
	Resolver       *metadata.Resolver
	Enricher       *metadata.Enricher
	Audiobookshelf *audiobookshelf.Service
	CookieSecure   bool
	// SSO is the optional single sign-on provider; nil disables SSO.
	SSO *auth.SSOProvider
}

type Server struct {
	cfg         Config
	mux         *http.ServeMux
	ssoAttempts *ssoAttempts
}

func NewServer(cfg Config) *Server {
	s := &Server{cfg: cfg, mux: http.NewServeMux(), ssoAttempts: newSSOAttempts()}
	s.routes()
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) routes() {
	m := s.mux

	// Public API endpoints
	m.HandleFunc("GET /api/v1/health", s.handleHealth)
	m.HandleFunc("GET /api/v1/openapi.yaml", s.handleOpenAPI)
	m.HandleFunc("GET /api/v1/auth/status", s.handleAuthStatus)
	m.HandleFunc("POST /api/v1/auth/setup", s.handleSetup)
	m.HandleFunc("POST /api/v1/auth/login", s.handleLogin)
	m.HandleFunc("POST /api/v1/auth/logout", s.handleLogout)
	m.HandleFunc("GET /api/v1/auth/sso/start", s.handleSSOStart)
	m.HandleFunc("GET /api/v1/auth/sso/callback", s.handleSSOCallback)
	m.HandleFunc("GET /api/v1/covers/{work_id}", s.handleCover)

	// Authenticated API endpoints
	m.HandleFunc("GET /api/v1/auth/me", s.requireAuth(s.handleMe))
	m.HandleFunc("PUT /api/v1/auth/password", s.requireAuth(s.handleChangePassword))
	m.HandleFunc("GET /api/v1/api-keys", s.requireAuth(s.handleListAPIKeys))
	m.HandleFunc("POST /api/v1/api-keys", s.requireAuth(s.handleCreateAPIKey))
	m.HandleFunc("DELETE /api/v1/api-keys/{id}", s.requireAuth(s.handleDeleteAPIKey))

	m.HandleFunc("GET /api/v1/users", s.requireAdmin(s.handleListUsers))
	m.HandleFunc("POST /api/v1/users", s.requireAdmin(s.handleCreateUser))
	m.HandleFunc("PUT /api/v1/users/{id}/password", s.requireAdmin(s.handleSetPassword))

	m.HandleFunc("GET /api/v1/offline-snapshot", s.handleOfflineSnapshot)
	m.HandleFunc("GET /api/v1/check", s.requireAuth(s.handleCheck))
	m.HandleFunc("GET /api/v1/lookup", s.requireAuth(s.handleLookup))

	m.HandleFunc("GET /api/v1/works", s.requireAuth(s.handleListWorks))
	m.HandleFunc("POST /api/v1/works", s.requireAuth(s.handleCreateWork))
	m.HandleFunc("GET /api/v1/works/{id}", s.requireAuth(s.handleGetWork))
	m.HandleFunc("PATCH /api/v1/works/{id}", s.requireAuth(s.handleUpdateWork))
	m.HandleFunc("DELETE /api/v1/works/{id}", s.requireAuth(s.handleDeleteWork))
	m.HandleFunc("POST /api/v1/works/{id}/enrich", s.requireAuth(s.handleEnrichWork))

	m.HandleFunc("POST /api/v1/works/{id}/copies", s.requireAuth(s.handleAddCopy))
	m.HandleFunc("PATCH /api/v1/copies/{id}", s.requireAuth(s.handleUpdateCopy))
	m.HandleFunc("DELETE /api/v1/copies/{id}", s.requireAuth(s.handleDeleteCopy))

	m.HandleFunc("PUT /api/v1/works/{id}/user-state", s.requireAuth(s.handleUpsertUserState))

	m.HandleFunc("POST /api/v1/works/{id}/read-runs", s.requireAuth(s.handleAddReadRun))
	m.HandleFunc("PATCH /api/v1/read-runs/{id}", s.requireAuth(s.handleUpdateReadRun))
	m.HandleFunc("DELETE /api/v1/read-runs/{id}", s.requireAuth(s.handleDeleteReadRun))

	m.HandleFunc("GET /api/v1/export/storygraph", s.requireAuth(s.handleExportStoryGraph))
	m.HandleFunc("GET /api/v1/export/json", s.requireAuth(s.handleExportJSON))
	m.HandleFunc("GET /api/v1/authors", s.requireAuth(s.handleListAuthors))
	m.HandleFunc("GET /api/v1/genres", s.requireAuth(s.handleListGenres))
	m.HandleFunc("GET /api/v1/series", s.requireAuth(s.handleListSeries))
	m.HandleFunc("GET /api/v1/series/{id}", s.requireAuth(s.handleGetSeries))
	m.HandleFunc("PUT /api/v1/goals/{year}", s.requireAuth(s.handleSetGoal))
	m.HandleFunc("DELETE /api/v1/goals/{year}", s.requireAuth(s.handleDeleteGoal))
	m.HandleFunc("GET /api/v1/stats", s.requireAuth(s.handleStats))
	m.HandleFunc("POST /api/v1/import/storygraph", s.requireAuth(s.handleImportStoryGraph))
	m.HandleFunc("POST /api/v1/import/goodreads", s.requireAuth(s.handleImportGoodreads))

	s.registerAudiobookshelfRoutes(m)
	s.registerUpNextRoutes(m)

	// MCP Streamable HTTP (Bearer API key only, all methods)
	m.Handle("/api/v1/mcp", s.mcpHandler())

	// Embedded SPA fallback
	m.HandleFunc("/", s.handleSPA)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func decodeJSON(r *http.Request, dst any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 2<<20))
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}

func mapErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, auth.ErrUnauthorized):
		writeErr(w, http.StatusUnauthorized, "authentication required")
	case errors.Is(err, auth.ErrNotFound), errors.Is(err, library.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not found")
	case errors.Is(err, library.ErrConflict):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, auth.ErrAlreadySetUp):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, auth.ErrEmailTaken):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, auth.ErrWrongPassword):
		writeErr(w, http.StatusForbidden, err.Error())
	case errors.Is(err, auth.ErrInvalidCreds):
		writeErr(w, http.StatusUnauthorized, err.Error())
	case errors.Is(err, auth.ErrInvalidInput), errors.Is(err, library.ErrInvalidInput):
		writeErr(w, http.StatusBadRequest, err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, err.Error())
	}
}

func (s *Server) setSessionCookie(w http.ResponseWriter, token string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.cfg.CookieSecure,
	})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     auth.SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.cfg.CookieSecure,
	})
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, err := s.cfg.Auth.ResolveRequestUser(r)
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "authentication required")
			return
		}
		next(w, r.WithContext(auth.WithUser(r.Context(), u)))
	}
}

func (s *Server) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return s.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFromContext(r.Context())
		if u.Role != "admin" {
			writeErr(w, http.StatusForbidden, "admin access required")
			return
		}
		next(w, r)
	})
}

func currentUser(r *http.Request) *auth.User {
	u, _ := auth.UserFromContext(r.Context())
	return u
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":             "ok",
		"version":            version.Current(),
		"enrichment_enabled": s.cfg.Resolver != nil && s.cfg.Resolver.Enabled(),
	})
}

func (s *Server) handleOpenAPI(w http.ResponseWriter, _ *http.Request) {
	b, err := openAPIFS.ReadFile("openapi.yaml")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "openapi spec missing")
		return
	}
	w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}

func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	n, err := s.cfg.Auth.UserCount(r.Context())
	if err != nil {
		mapErr(w, err)
		return
	}
	u, _ := s.cfg.Auth.ResolveRequestUser(r)
	ssoEnabled := s.cfg.SSO != nil && n > 0
	ssoLabel := ""
	if ssoEnabled {
		ssoLabel = s.cfg.SSO.Label()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"needs_setup":        n == 0,
		"authenticated":      u != nil,
		"user":               u,
		"sso_enabled":        ssoEnabled,
		"sso_label":          ssoLabel,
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
	if r.Header.Get("Authorization") == "" {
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

func (s *Server) handleCheck(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	var res library.Resolver
	if s.cfg.Resolver != nil && s.cfg.Resolver.Enabled() {
		res = s.cfg.Resolver
	}
	out, err := s.cfg.Library.CheckBook(r.Context(), currentUser(r).ID, q, res)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleLookup(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeErr(w, http.StatusBadRequest, "query parameter q is required")
		return
	}
	if s.cfg.Resolver == nil || !s.cfg.Resolver.Enabled() {
		writeJSON(w, http.StatusOK, map[string]any{"candidates": []any{}, "enrichment_enabled": false})
		return
	}
	if _, _, ok := library.ParseISBNInput(q); ok {
		cand, err := s.cfg.Resolver.LookupISBN(r.Context(), q)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"candidates": []any{}, "error": err.Error()})
			return
		}
		if cand == nil {
			writeJSON(w, http.StatusOK, map[string]any{"candidates": []any{}})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"candidates": []any{cand}})
		return
	}
	cands, err := s.cfg.Resolver.Search(r.Context(), q)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"candidates": []any{}, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"candidates": cands})
}

func (s *Server) handleListWorks(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	items, total, err := s.cfg.Library.ListWorks(r.Context(), currentUser(r).ID, library.ListFilter{
		Query:    q.Get("q"),
		Filter:   q.Get("filter"),
		AuthorID: q.Get("author_id"),
		SeriesID: q.Get("series_id"),
		Tag:      q.Get("tag"),
		Genre:    q.Get("genre"),
		Sort:     q.Get("sort"),
		Limit:    limit,
		Offset:   offset,
	})
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"works": items, "total": total})
}

func (s *Server) handleCreateWork(w http.ResponseWriter, r *http.Request) {
	var in library.CreateWorkInput
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	detail, err := s.cfg.Library.CreateWork(r.Context(), currentUser(r).ID, in)
	if err != nil {
		mapErr(w, err)
		return
	}
	if s.cfg.Enricher != nil && detail.EnrichmentStatus == "pending" {
		s.cfg.Enricher.Notify()
	}
	writeJSON(w, http.StatusCreated, detail)
}

func (s *Server) handleGetWork(w http.ResponseWriter, r *http.Request) {
	detail, err := s.cfg.Library.GetWork(r.Context(), currentUser(r).ID, r.PathValue("id"))
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) handleUpdateWork(w http.ResponseWriter, r *http.Request) {
	var in library.UpdateWorkInput
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	detail, err := s.cfg.Library.UpdateWork(r.Context(), currentUser(r).ID, r.PathValue("id"), in)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) handleDeleteWork(w http.ResponseWriter, r *http.Request) {
	if err := s.cfg.Library.DeleteWork(r.Context(), currentUser(r).ID, r.PathValue("id")); err != nil {
		mapErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleEnrichWork(w http.ResponseWriter, r *http.Request) {
	if err := s.cfg.Library.QueueEnrichment(r.Context(), r.PathValue("id")); err != nil {
		mapErr(w, err)
		return
	}
	if s.cfg.Enricher != nil {
		s.cfg.Enricher.Notify()
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"queued": true})
}

func (s *Server) handleAddCopy(w http.ResponseWriter, r *http.Request) {
	var in library.CopyInput
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	c, err := s.cfg.Library.AddCopy(r.Context(), currentUser(r).ID, r.PathValue("id"), in)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, c)
}

func (s *Server) handleUpdateCopy(w http.ResponseWriter, r *http.Request) {
	var in library.CopyInput
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	c, err := s.cfg.Library.UpdateCopy(r.Context(), r.PathValue("id"), in)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) handleDeleteCopy(w http.ResponseWriter, r *http.Request) {
	if err := s.cfg.Library.DeleteCopy(r.Context(), r.PathValue("id")); err != nil {
		mapErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleUpsertUserState(w http.ResponseWriter, r *http.Request) {
	var in library.UserStateInput
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	ub, err := s.cfg.Library.UpsertUserState(r.Context(), currentUser(r).ID, r.PathValue("id"), in)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ub)
}

func (s *Server) handleAddReadRun(w http.ResponseWriter, r *http.Request) {
	var in library.ReadRunInput
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	run, err := s.cfg.Library.AddReadRun(r.Context(), currentUser(r).ID, r.PathValue("id"), in)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, run)
}

func (s *Server) handleUpdateReadRun(w http.ResponseWriter, r *http.Request) {
	var in library.ReadRunInput
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	run, err := s.cfg.Library.UpdateReadRun(r.Context(), currentUser(r).ID, r.PathValue("id"), in)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, run)
}

func (s *Server) handleDeleteReadRun(w http.ResponseWriter, r *http.Request) {
	if err := s.cfg.Library.DeleteReadRun(r.Context(), currentUser(r).ID, r.PathValue("id")); err != nil {
		mapErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListAuthors(w http.ResponseWriter, r *http.Request) {
	authors, err := s.cfg.Library.ListAuthors(r.Context(), currentUser(r).ID)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"authors": authors})
}

func (s *Server) handleListSeries(w http.ResponseWriter, r *http.Request) {
	items, err := s.cfg.Library.ListSeries(r.Context(), currentUser(r).ID)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"series": items})
}

func (s *Server) handleGetSeries(w http.ResponseWriter, r *http.Request) {
	item, err := s.cfg.Library.GetSeries(r.Context(), currentUser(r).ID, r.PathValue("id"))
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	stats, err := s.cfg.Library.Stats(r.Context(), currentUser(r).ID, r.URL.Query().Get("year"))
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func (s *Server) handleCover(w http.ResponseWriter, r *http.Request) {
	full, err := s.cfg.Library.GetCoverPath(r.Context(), r.PathValue("work_id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=86400")
	http.ServeFile(w, r, full)
}

func (s *Server) handleSPA(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeErr(w, http.StatusNotFound, "endpoint not found")
		return
	}
	clean := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if clean == "" {
		clean = "index.html"
	}
	if f, err := web.DistFS.Open(clean); err == nil {
		_ = f.Close()
		if st, err := fs.Stat(web.DistFS, clean); err == nil && !st.IsDir() {
			http.FileServerFS(web.DistFS).ServeHTTP(w, r)
			return
		}
	}
	raw, err := fs.ReadFile(web.DistFS, "index.html")
	if err != nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OnShelf UI not built yet. Run `make build-web`."))
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}
