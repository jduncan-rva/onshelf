package api

import (
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/jduncan-rva/onshelf/internal/audiobookshelf"
	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/llm"
	"github.com/jduncan-rva/onshelf/internal/metadata"
	"github.com/jduncan-rva/onshelf/internal/openwarnings"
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
	OpenWarnings   *openwarnings.Service
	LLM            *llm.Store
	// Extractor is the impression-extraction worker; nil only skips the immediate wake.
	Extractor *llm.Extractor
	// Embeddings is the household embedding provider settings store.
	Embeddings *llm.EmbeddingStore
	// Reranker is the household reranker provider settings store.
	Reranker *llm.RerankerStore
	// EmbeddingIndexer is the catalog embedding worker; nil only skips the immediate wake.
	EmbeddingIndexer *llm.EmbeddingIndexer
	CookieSecure     bool
	// DiscoverNotify wakes the Discover worker after a refresh request; nil skips the wake.
	DiscoverNotify func()
	// ReleaseChecker runs explicit live checks against GitHub's latest public release; nil disables checks (503) while GET still returns running build info.
	ReleaseChecker *version.ReleaseChecker
	// SSO is the optional single sign-on provider; nil disables SSO.
	SSO *auth.SSOProvider
}

type Server struct {
	cfg         Config
	mux         *http.ServeMux
	handler     http.Handler
	ssoAttempts *ssoAttempts
	authLimits  *authLimiter
	// search holds the optional hybrid-search embedder and reranker; nil stages are skipped.
	search library.SearchProviders
}

func NewServer(cfg Config) *Server {
	s := &Server{cfg: cfg, mux: http.NewServeMux(), ssoAttempts: newSSOAttempts(), authLimits: newAuthLimiter()}
	if cfg.Embeddings != nil {
		s.search.Embedder = llm.NewQueryEmbedder(cfg.Embeddings)
	}
	if cfg.Reranker != nil {
		s.search.Reranker = llm.NewQueryReranker(cfg.Reranker)
	}
	s.routes()
	cop := http.NewCrossOriginProtection()
	cop.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeErr(w, http.StatusForbidden, "cross-origin request rejected")
	}))
	s.handler = withSecurityHeaders(cop.Handler(s.mux))
	return s
}

// longRequestTimeout is the read/write deadline for routes that upload or
// stream large bodies or run longer than the server's default WriteTimeout.
const longRequestTimeout = 30 * time.Minute

func hasLongDeadline(r *http.Request) bool {
	p := r.URL.Path
	switch {
	case r.Method == http.MethodPost && strings.HasPrefix(p, "/api/v1/import/"),
		r.Method == http.MethodGet && strings.HasPrefix(p, "/api/v1/export/"),
		r.Method == http.MethodPost && (p == "/api/v1/audiobookshelf/sync" ||
			p == "/api/v1/household/openwarnings/refresh" ||
			p == "/api/v1/impression-extractions/backfill" ||
			p == "/api/v1/works/tags/backfill"),
		p == "/api/v1/mcp":
		return true
	}
	return false
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if hasLongDeadline(r) {
		// ErrNotSupported (wrapped writers, tests) leaves the server defaults in place.
		rc := http.NewResponseController(w)
		deadline := time.Now().Add(longRequestTimeout)
		_ = rc.SetReadDeadline(deadline)
		_ = rc.SetWriteDeadline(deadline)
	}
	s.handler.ServeHTTP(w, r)
}

func (s *Server) routes() {
	m := s.mux

	// Public API endpoints
	m.HandleFunc("GET /api/v1/health", s.handleHealth)
	m.HandleFunc("GET /api/v1/openapi.yaml", s.handleOpenAPI)
	m.HandleFunc("GET /api/v1/auth/status", s.handleAuthStatus)
	m.HandleFunc("POST /api/v1/auth/setup", requireJSON(s.handleSetup))
	m.HandleFunc("POST /api/v1/auth/login", requireJSON(s.handleLogin))
	m.HandleFunc("POST /api/v1/auth/logout", s.handleLogout)
	m.HandleFunc("GET /api/v1/auth/sso/start", s.handleSSOStart)
	m.HandleFunc("GET /api/v1/auth/sso/callback", s.handleSSOCallback)
	m.HandleFunc("GET /api/v1/covers/{work_id}", s.requireAuth(s.handleCover))
	m.HandleFunc("GET /api/v1/authors/{id}/photo", s.requireAuth(s.handleAuthorPhoto))

	// Authenticated API endpoints
	m.HandleFunc("GET /api/v1/auth/me", s.requireAuth(s.handleMe))
	m.HandleFunc("PUT /api/v1/auth/password", s.requireAuth(requireSession(requireJSON(s.handleChangePassword))))
	m.HandleFunc("GET /api/v1/api-keys", s.requireAuth(denyAccessTokens(s.handleListAPIKeys)))
	m.HandleFunc("POST /api/v1/api-keys", s.requireAuth(denyAccessTokens(requireJSON(s.handleCreateAPIKey))))
	m.HandleFunc("DELETE /api/v1/api-keys/{id}", s.requireAuth(denyAccessTokens(s.handleDeleteAPIKey)))

	m.HandleFunc("GET /api/v1/users", s.requireAdmin(s.handleListUsers))
	m.HandleFunc("POST /api/v1/users", s.requireAdmin(denyAccessTokens(requireJSON(s.handleCreateUser))))
	m.HandleFunc("PUT /api/v1/users/{id}/password", s.requireAdmin(denyAccessTokens(requireJSON(s.handleSetPassword))))
	m.HandleFunc("GET /api/v1/household/search-links", s.requireAuth(s.handleGetHouseholdSearchLinks))
	m.HandleFunc("PUT /api/v1/household/search-links", s.requireAdmin(requireJSON(s.handleSetHouseholdSearchLinks)))
	m.HandleFunc("GET /api/v1/household/version", s.requireAdmin(s.handleGetHouseholdVersion))
	m.HandleFunc("POST /api/v1/household/version/check", s.requireAdmin(s.handleCheckHouseholdVersion))

	m.HandleFunc("GET /api/v1/offline-snapshot", s.handleOfflineSnapshot)
	m.HandleFunc("GET /api/v1/check", s.requireAuth(s.handleCheck))
	m.HandleFunc("GET /api/v1/lookup", s.requireAuth(s.handleLookup))

	m.HandleFunc("GET /api/v1/works", s.requireAuth(s.handleListWorks))
	m.HandleFunc("POST /api/v1/works", s.requireAuth(requireJSON(s.handleCreateWork)))
	m.HandleFunc("GET /api/v1/works/{id}", s.requireAuth(s.handleGetWork))
	m.HandleFunc("PATCH /api/v1/works/{id}", s.requireAuth(requireJSON(s.handleUpdateWork)))
	m.HandleFunc("DELETE /api/v1/works/{id}", s.requireAuth(s.handleDeleteWork))
	m.HandleFunc("POST /api/v1/works/{id}/enrich", s.requireAuth(s.handleEnrichWork))

	m.HandleFunc("POST /api/v1/works/{id}/copies", s.requireAuth(requireJSON(s.handleAddCopy)))
	m.HandleFunc("PATCH /api/v1/copies/{id}", s.requireAuth(requireJSON(s.handleUpdateCopy)))
	m.HandleFunc("DELETE /api/v1/copies/{id}", s.requireAuth(s.handleDeleteCopy))

	m.HandleFunc("PUT /api/v1/works/{id}/user-state", s.requireAuth(requireJSON(s.handleUpsertUserState)))
	m.HandleFunc("POST /api/v1/works/{id}/leave-tbr", s.requireAuth(requireJSON(s.handleLeaveTBR)))

	m.HandleFunc("POST /api/v1/works/{id}/read-runs", s.requireAuth(requireJSON(s.handleAddReadRun)))
	m.HandleFunc("PATCH /api/v1/read-runs/{id}", s.requireAuth(requireJSON(s.handleUpdateReadRun)))
	m.HandleFunc("DELETE /api/v1/read-runs/{id}", s.requireAuth(s.handleDeleteReadRun))

	m.HandleFunc("GET /api/v1/export/storygraph", s.requireAuth(s.handleExportStoryGraph))
	m.HandleFunc("GET /api/v1/export/json", s.requireAuth(s.handleExportJSON))
	m.HandleFunc("GET /api/v1/authors", s.requireAuth(s.handleListAuthors))
	m.HandleFunc("GET /api/v1/authors/{id}", s.requireAuth(s.handleGetAuthor))
	m.HandleFunc("POST /api/v1/authors/{id}/enrich", s.requireAuth(s.handleEnrichAuthor))
	m.HandleFunc("GET /api/v1/tags", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		s.requireAuth(s.handleListTags)(w, r)
	})
	m.HandleFunc("GET /api/v1/impression-facets", s.requireAuth(s.handleImpressionFacets))
	m.HandleFunc("GET /api/v1/genres", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		s.requireAuth(s.handleListGenres)(w, r)
	})
	m.HandleFunc("GET /api/v1/series", s.requireAuth(s.handleListSeries))
	m.HandleFunc("GET /api/v1/series/{id}", s.requireAuth(s.handleGetSeries))
	m.HandleFunc("POST /api/v1/series/{id}/enrich", s.requireAuth(s.handleEnrichSeries))
	m.HandleFunc("POST /api/v1/series/{id}/volumes/{position}/wishlist", s.requireAuth(s.handleWishlistSeriesVolume))
	m.HandleFunc("GET /api/v1/discover", s.requireAuth(s.handleGetDiscover))
	m.HandleFunc("POST /api/v1/discover/refresh", s.requireAuth(s.handleRefreshDiscover))
	m.HandleFunc("POST /api/v1/discover/{id}/dismiss", s.requireAuth(s.handleDismissDiscover))
	m.HandleFunc("POST /api/v1/discover/{id}/wishlist", s.requireAuth(s.handleWishlistDiscover))
	m.HandleFunc("PUT /api/v1/goals/{year}", s.requireAuth(requireJSON(s.handleSetGoal)))
	m.HandleFunc("DELETE /api/v1/goals/{year}", s.requireAuth(s.handleDeleteGoal))
	m.HandleFunc("GET /api/v1/stats", s.requireAuth(s.handleStats))
	m.HandleFunc("POST /api/v1/import/storygraph", s.requireAuth(s.handleImportStoryGraph))
	m.HandleFunc("POST /api/v1/import/goodreads", s.requireAuth(s.handleImportGoodreads))
	m.HandleFunc("POST /api/v1/import/isbns", s.requireAuth(s.handleImportISBNs))

	s.registerAudiobookshelfRoutes(m)
	s.registerLLMRoutes(m)
	s.registerEmbeddingRoutes(m)
	s.registerRerankerRoutes(m)
	s.registerImpressionExtractionRoutes(m)
	s.registerUpNextRoutes(m)
	s.registerContentWarningRoutes(m)
	s.registerOpenWarningsRoutes(m)

	// MCP Streamable HTTP (Bearer API key or OIDC access token, all methods)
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

var errUnsupportedMediaType = errors.New("Content-Type must be application/json")

func requireJSONContentType(r *http.Request) error {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return errUnsupportedMediaType
	}
	return nil
}

func requireJSON(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := requireJSONContentType(r); err != nil {
			writeErr(w, http.StatusUnsupportedMediaType, err.Error())
			return
		}
		next(w, r)
	}
}

func decodeJSON(r *http.Request, dst any) error {
	if err := requireJSONContentType(r); err != nil {
		return err
	}
	if r.Body == nil {
		return io.EOF
	}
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
	case errors.Is(err, library.ErrConflict), errors.Is(err, auth.ErrPasswordChanged):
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
		writeInternalErr(w, err)
	}
}

const internalErrMsg = "internal server error"

// writeInternalErr logs an unexpected error server-side and returns a generic message.
func writeInternalErr(w http.ResponseWriter, err error) {
	log.Printf("api: internal error: %v", err)
	writeErr(w, http.StatusInternalServerError, internalErrMsg)
}

// csp is compatible with the built Vite SPA and sw.js.
const csp = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' https: data: blob:; " +
	"font-src 'self'; connect-src 'self'; media-src 'self' blob:; worker-src 'self'; manifest-src 'self'; " +
	"object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'"

// withSecurityHeaders sets browser hardening headers on every response and
// defaults API responses to no-store unless a handler sets its own policy.
func withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Permissions-Policy", "camera=(self), microphone=(), geolocation=(), payment=(), usb=()")
		h.Set("Content-Security-Policy", csp)
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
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
		u, grant, err := s.resolveRESTCaller(r)
		if errors.Is(err, auth.ErrInvalidAccessToken) {
			writeInvalidToken(w, err)
			return
		}
		if err != nil {
			mapErr(w, err)
			return
		}
		if scope := requiredRESTScope(r.Method); grant != nil && !grant.Allows(scope) {
			writeInsufficientScope(w, scope)
			return
		}
		next(w, withCaller(r, u, grant))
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
