package api

import (
	"net/http"

	"github.com/jduncan-rva/onshelf/internal/library"
)

func (s *Server) registerContentWarningRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/content-warnings", s.requireAuth(s.handleContentWarningVocabulary))
	m.HandleFunc("POST /api/v1/works/{id}/content-warnings", s.requireAuth(requireJSON(s.handleAddContentWarning)))
	m.HandleFunc("POST /api/v1/works/{id}/content-warnings/dismissals", s.requireAuth(requireJSON(s.handleDismissContentWarning)))
	m.HandleFunc("DELETE /api/v1/works/{id}/content-warnings/dismissals/{warning_id}", s.requireAuth(s.handleRestoreContentWarning))
	m.HandleFunc("PATCH /api/v1/content-warnings/{id}", s.requireAuth(requireJSON(s.handleUpdateContentWarning)))
	m.HandleFunc("DELETE /api/v1/content-warnings/{id}", s.requireAuth(s.handleDeleteContentWarning))
}

type dismissContentWarningInput struct {
	WarningID string `json:"warning_id"`
	Label     string `json:"label"`
}

func (s *Server) handleContentWarningVocabulary(w http.ResponseWriter, r *http.Request) {
	vocab, err := s.cfg.Library.SearchContentWarningVocabulary(r.Context(), currentUser(r).ID, r.URL.Query().Get("q"))
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, vocab)
}

func (s *Server) handleAddContentWarning(w http.ResponseWriter, r *http.Request) {
	var in library.ContentWarningInput
	if err := decodeJSONLimit(r, &in, 1<<20); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	cw, err := s.cfg.Library.AddContentWarning(r.Context(), currentUser(r).ID, r.PathValue("id"), in)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, cw)
}

func (s *Server) handleDismissContentWarning(w http.ResponseWriter, r *http.Request) {
	var in dismissContentWarningInput
	if err := decodeJSONLimit(r, &in, 1<<20); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	d, err := s.cfg.Library.DismissContentWarning(r.Context(), currentUser(r).ID, r.PathValue("id"), in.WarningID, in.Label)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, d)
}

func (s *Server) handleRestoreContentWarning(w http.ResponseWriter, r *http.Request) {
	if err := s.cfg.Library.RestoreContentWarning(r.Context(), currentUser(r).ID, r.PathValue("id"), r.PathValue("warning_id")); err != nil {
		mapErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleUpdateContentWarning(w http.ResponseWriter, r *http.Request) {
	var in library.ContentWarningInput
	if err := decodeJSONLimit(r, &in, 1<<20); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	cw, err := s.cfg.Library.UpdateContentWarning(r.Context(), currentUser(r).ID, r.PathValue("id"), in)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, cw)
}

func (s *Server) handleDeleteContentWarning(w http.ResponseWriter, r *http.Request) {
	if err := s.cfg.Library.DeleteContentWarning(r.Context(), currentUser(r).ID, r.PathValue("id")); err != nil {
		mapErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
