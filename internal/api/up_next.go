package api

import (
	"context"
	"net/http"

	"github.com/jduncan-rva/onshelf/internal/library"
)

type addUpNextArgs struct {
	WorkID   string `json:"work_id"`
	Position *int   `json:"position,omitempty"`
}

type reorderUpNextArgs struct {
	WorkIDs []string `json:"work_ids"`
}

type upNextResult struct {
	Works []library.WorkSummary `json:"works"`
	Total int                   `json:"total"`
}

func (s *Server) registerUpNextRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/up-next", s.requireAuth(s.handleGetUpNext))
	m.HandleFunc("POST /api/v1/up-next", s.requireAuth(requireJSON(s.handleAddUpNext)))
	m.HandleFunc("PUT /api/v1/up-next/order", s.requireAuth(requireJSON(s.handleReorderUpNext)))
	m.HandleFunc("DELETE /api/v1/up-next/{work_id}", s.requireAuth(s.handleRemoveUpNext))
}

func (s *Server) getUpNext(ctx context.Context, userID string) (upNextResult, error) {
	works, total, err := s.cfg.Library.GetUpNext(ctx, userID)
	return upNextResult{works, total}, err
}

func (s *Server) handleGetUpNext(w http.ResponseWriter, r *http.Request) {
	out, err := s.getUpNext(r.Context(), currentUser(r).ID)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleAddUpNext(w http.ResponseWriter, r *http.Request) {
	var in addUpNextArgs
	if err := decodeJSONLimit(r, &in, 1<<20); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	if err := s.cfg.Library.AddToUpNext(r.Context(), currentUser(r).ID, in.WorkID, in.Position); err != nil {
		mapErr(w, err)
		return
	}
	s.handleGetUpNext(w, r)
}

func (s *Server) handleReorderUpNext(w http.ResponseWriter, r *http.Request) {
	var in reorderUpNextArgs
	if err := decodeJSONLimit(r, &in, 1<<20); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	if err := s.cfg.Library.ReorderUpNext(r.Context(), currentUser(r).ID, in.WorkIDs); err != nil {
		mapErr(w, err)
		return
	}
	s.handleGetUpNext(w, r)
}

func (s *Server) handleRemoveUpNext(w http.ResponseWriter, r *http.Request) {
	if err := s.cfg.Library.RemoveFromUpNext(r.Context(), currentUser(r).ID, r.PathValue("work_id")); err != nil {
		mapErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
