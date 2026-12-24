package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/version"
)

const mcpMaxBodyBytes = 2 << 20

// mcpHandler serves the stateless MCP Streamable HTTP endpoint. Every request
// must carry a Bearer API key or OIDC access token; session cookies are never
// accepted here.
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
		u, grant, err := s.authenticateBearer(r.Context(), token)
		if errors.Is(err, auth.ErrInvalidAccessToken) {
			writeInvalidToken(w, err)
			return
		}
		if errors.Is(err, auth.ErrUnauthorized) {
			mcpUnauthorized(w)
			return
		}
		if err != nil {
			writeInternalErr(w, err)
			return
		}
		if grant != nil && !mcpGrantAllows(w, r, grant) {
			return
		}
		next.ServeHTTP(w, withCaller(r, u, grant))
	})
}

// mcpGrantAllows checks an OIDC grant against the scope the request needs,
// writing the error response when it does not.
func mcpGrantAllows(w http.ResponseWriter, r *http.Request, grant *auth.AccessTokenGrant) bool {
	scope, err := mcpRequiredScope(r)
	if err != nil {
		log.Printf("mcp: read request body: %v", err)
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	if !grant.Allows(scope) {
		writeInsufficientScope(w, scope)
		return false
	}
	return true
}

// mcpRequiredScope peeks at the JSON-RPC body (restoring it for the SDK) and
// returns onshelf:write when any message calls a mutating tool, otherwise
// onshelf:read. Oversized bodies are left for the SDK to reject.
func mcpRequiredScope(r *http.Request) (string, error) {
	if r.Method != http.MethodPost {
		return auth.ScopeRead, nil
	}
	buf, err := io.ReadAll(io.LimitReader(r.Body, mcpMaxBodyBytes+1))
	if err != nil {
		return "", fmt.Errorf("read request body: %w", err)
	}
	r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(buf), r.Body))
	type message struct {
		Method string `json:"method"`
		Params struct {
			Name string `json:"name"`
		} `json:"params"`
	}
	var msgs []message
	if err := json.Unmarshal(buf, &msgs); err != nil {
		var one message
		if json.Unmarshal(buf, &one) != nil {
			return auth.ScopeRead, nil // malformed: the SDK rejects it
		}
		msgs = []message{one}
	}
	for _, m := range msgs {
		if m.Method == "tools/call" && mcpToolScope(m.Params.Name) == auth.ScopeWrite {
			return auth.ScopeWrite, nil
		}
	}
	return auth.ScopeRead, nil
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
	writeErr(w, http.StatusUnauthorized, "authentication required: send Authorization: Bearer <onshelf API key or OIDC access token>")
}
