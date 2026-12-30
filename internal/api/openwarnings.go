package api

import (
	"errors"
	"net/http"

	"github.com/jduncan-rva/onshelf/internal/openwarnings"
)

func (s *Server) registerOpenWarningsRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/household/openwarnings", s.requireAuth(s.handleGetOpenWarnings))
	m.HandleFunc("PUT /api/v1/household/openwarnings", s.requireInstanceAdmin(denyAccessTokens(requireJSON(s.handlePutOpenWarnings))))
	m.HandleFunc("POST /api/v1/household/openwarnings/refresh", s.requireInstanceAdmin(s.handleRefreshOpenWarnings))
	m.HandleFunc("GET /api/v1/works/{id}/content-warnings/contribution", s.requireAuth(s.handleGetOpenWarningsContribution))
	m.HandleFunc("POST /api/v1/works/{id}/content-warnings/contribution", s.requireAuth(requireJSON(s.handleSubmitOpenWarningsContribution)))
}

func (s *Server) requireOpenWarnings(w http.ResponseWriter) bool {
	if s.cfg.OpenWarnings == nil {
		writeErr(w, http.StatusServiceUnavailable, "OpenWarnings dataset service is unavailable")
		return false
	}
	return true
}

func (s *Server) handleGetOpenWarnings(w http.ResponseWriter, r *http.Request) {
	if !s.requireOpenWarnings(w) {
		return
	}
	st, err := s.cfg.OpenWarnings.Status(r.Context())
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handlePutOpenWarnings(w http.ResponseWriter, r *http.Request) {
	if !s.requireOpenWarnings(w) {
		return
	}
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeJSONLimit(r, &body, 1<<20); err != nil || body.Enabled == nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	if err := s.cfg.OpenWarnings.SetEnabled(r.Context(), *body.Enabled); err != nil {
		mapErr(w, err)
		return
	}
	s.audit(r, "settings.openwarnings.update", "success", "")
	st, err := s.cfg.OpenWarnings.Status(r.Context())
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleRefreshOpenWarnings(w http.ResponseWriter, r *http.Request) {
	if !s.requireOpenWarnings(w) {
		return
	}
	if hasNonEmptyBody(r) {
		writeErr(w, http.StatusBadRequest, "request body is not accepted")
		return
	}
	if err := s.cfg.OpenWarnings.SyncNow(r.Context()); err != nil {
		switch {
		case errors.Is(err, openwarnings.ErrEnrichmentDisabled):
			writeErr(w, http.StatusConflict, err.Error())
		case errors.Is(err, openwarnings.ErrSyncFailed):
			writeErr(w, http.StatusBadGateway, err.Error())
		default:
			mapErr(w, err)
		}
		return
	}
	st, err := s.cfg.OpenWarnings.Status(r.Context())
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}
