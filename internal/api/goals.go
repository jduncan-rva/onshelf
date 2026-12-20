package api

import (
	"github.com/jduncan-rva/onshelf/internal/library"
	"net/http"
)

func (s *Server) handleSetGoal(w http.ResponseWriter, r *http.Request) {
	var in library.ReadingGoalInput
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	goal, err := s.cfg.Library.SetReadingGoal(r.Context(), currentUser(r).ID, r.PathValue("year"), in)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, goal)
}
func (s *Server) handleDeleteGoal(w http.ResponseWriter, r *http.Request) {
	if err := s.cfg.Library.DeleteReadingGoal(r.Context(), currentUser(r).ID, r.PathValue("year")); err != nil {
		mapErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
