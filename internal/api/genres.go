package api

import "net/http"

func (s *Server) handleListGenres(w http.ResponseWriter, r *http.Request) {
	genres, err := s.cfg.Library.ListGenres(r.Context(), currentUser(r).ID)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"genres": genres})
}
