package api

import (
	"log"
	"net/http"

	"github.com/jduncan-rva/onshelf/internal/library"
)

// wakeExtraction wakes the worker after a save that left an extraction pending.
func (s *Server) wakeExtraction(ub *library.UserBook) {
	if ub.ImpressionExtraction != nil && ub.ImpressionExtraction.Status == library.ExtractionPending {
		s.cfg.Extractor.Notify()
	}
}

// llmEnabled writes 409 (or 500) and returns false unless an LLM provider is enabled.
func (s *Server) llmEnabled(w http.ResponseWriter, r *http.Request) bool {
	if s.cfg.LLM == nil {
		writeErr(w, http.StatusConflict, "LLM features are disabled")
		return false
	}
	st, err := s.cfg.LLM.Get(r.Context())
	if err != nil {
		log.Printf("llm: read settings: %v", err)
		writeErr(w, http.StatusInternalServerError, "read llm settings failed")
		return false
	}
	if !st.Enabled {
		writeErr(w, http.StatusConflict, "LLM features are disabled; an admin can enable an LLM provider in Settings")
		return false
	}
	return true
}

func (s *Server) handleExtractImpression(w http.ResponseWriter, r *http.Request) {
	if hasNonEmptyBody(r) {
		writeErr(w, http.StatusBadRequest, "request body is not accepted")
		return
	}
	if !s.llmEnabled(w, r) {
		return
	}
	ub, err := s.cfg.Library.RequestImpressionExtraction(r.Context(), currentUser(r).ID, r.PathValue("id"))
	if err != nil {
		mapErr(w, err)
		return
	}
	s.cfg.Extractor.Notify()
	writeJSON(w, http.StatusAccepted, ub)
}

func (s *Server) handleBackfillImpressions(w http.ResponseWriter, r *http.Request) {
	if hasNonEmptyBody(r) {
		writeErr(w, http.StatusBadRequest, "request body is not accepted")
		return
	}
	if !s.llmEnabled(w, r) {
		return
	}
	n, err := s.cfg.Library.BackfillImpressionExtractions(r.Context(), currentUser(r).ID)
	if err != nil {
		mapErr(w, err)
		return
	}
	s.cfg.Extractor.Notify()
	writeJSON(w, http.StatusAccepted, map[string]int{"queued": n})
}

func (s *Server) handleIndexWorkTags(w http.ResponseWriter, r *http.Request) {
	if hasNonEmptyBody(r) {
		writeErr(w, http.StatusBadRequest, "request body is not accepted")
		return
	}
	if !s.llmEnabled(w, r) {
		return
	}
	detail, err := s.cfg.Library.RequestWorkTagIndexing(r.Context(), currentUser(r).ID, r.PathValue("id"))
	if err != nil {
		mapErr(w, err)
		return
	}
	if s.cfg.Extractor != nil {
		s.cfg.Extractor.Notify()
	}
	writeJSON(w, http.StatusAccepted, detail)
}

func (s *Server) handleBackfillWorkTags(w http.ResponseWriter, r *http.Request) {
	if hasNonEmptyBody(r) {
		writeErr(w, http.StatusBadRequest, "request body is not accepted")
		return
	}
	if !s.llmEnabled(w, r) {
		return
	}
	n, err := s.cfg.Library.BackfillWorkTagIndexing(r.Context(), currentUser(r).ID)
	if err != nil {
		mapErr(w, err)
		return
	}
	if s.cfg.Extractor != nil {
		s.cfg.Extractor.Notify()
	}
	writeJSON(w, http.StatusAccepted, map[string]int{"queued": n})
}

func (s *Server) registerImpressionExtractionRoutes(m *http.ServeMux) {
	m.HandleFunc("POST /api/v1/works/{id}/impression/extract", s.requireAuth(s.handleExtractImpression))
	m.HandleFunc("POST /api/v1/impression-extractions/backfill", s.requireAuth(s.handleBackfillImpressions))
	m.HandleFunc("POST /api/v1/works/{id}/tags/index", s.requireAuth(s.handleIndexWorkTags))
	m.HandleFunc("POST /api/v1/works/tags/backfill", s.requireAuth(s.handleBackfillWorkTags))
}
