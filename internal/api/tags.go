package api

import "net/http"

func (s *Server) handleListTags(w http.ResponseWriter, r *http.Request) {
	tags, err := s.cfg.Library.ListTags(r.Context(), currentUser(r).ID, facetScopeFromQuery(r))
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tags": tags})
}
