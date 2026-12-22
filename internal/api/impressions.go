package api

import "net/http"

func (s *Server) handleImpressionFacets(w http.ResponseWriter, r *http.Request) {
	out, err := s.cfg.Library.ImpressionFacets(r.Context(), currentUser(r).ID)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
