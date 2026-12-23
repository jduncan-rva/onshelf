package api

import (
	"net/http"

	"github.com/jduncan-rva/onshelf/internal/library"
)

func facetScopeFromQuery(r *http.Request) library.FacetScope {
	q := r.URL.Query()
	return library.FacetScope{
		Ownership:    q.Get("ownership"),
		ReadingState: q.Get("reading_state"),
	}
}

func (s *Server) handleListGenres(w http.ResponseWriter, r *http.Request) {
	genres, err := s.cfg.Library.ListGenres(r.Context(), currentUser(r).ID, facetScopeFromQuery(r))
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"genres": genres})
}
