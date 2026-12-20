package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/version"
)

const mcpMaxBodyBytes = 2 << 20

// mcpHandler serves the stateless MCP Streamable HTTP endpoint. Every request
// must carry a Bearer API key; session cookies are never accepted here.
func (s *Server) mcpHandler() http.Handler {
	srv := mcp.NewServer(&mcp.Implementation{Name: "onshelf", Version: version.Current().Version}, nil)
	s.registerMCPTools(srv)
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{
		Stateless:           true,
		JSONResponse:        true,
		MaxRequestBodyBytes: mcpMaxBodyBytes,
	})
	// Native MCP clients omit Origin; browsers send Origin/Sec-Fetch-Site and are
	// rejected unless same-origin.
	return s.requireMCPKey(http.NewCrossOriginProtection().Handler(h))
}

func (s *Server) requireMCPKey(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := bearerToken(r.Header.Values("Authorization"))
		if !ok {
			mcpUnauthorized(w)
			return
		}
		u, err := s.cfg.Auth.AuthenticateAPIKey(r.Context(), token)
		if errors.Is(err, auth.ErrUnauthorized) {
			mcpUnauthorized(w)
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		next.ServeHTTP(w, r.WithContext(auth.WithUser(r.Context(), u)))
	})
}

// bearerToken accepts exactly one "Bearer <token>" header (scheme case-insensitive).
func bearerToken(values []string) (string, bool) {
	if len(values) != 1 {
		return "", false
	}
	scheme, token, ok := strings.Cut(strings.TrimSpace(values[0]), " ")
	token = strings.TrimSpace(token)
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" || strings.ContainsAny(token, " \t") {
		return "", false
	}
	return token, true
}

func mcpUnauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="onshelf"`)
	writeErr(w, http.StatusUnauthorized, "authentication required: send Authorization: Bearer <onshelf API key>")
}
