package api

import "net/http"

func (s *Server) handleGetDiscover(w http.ResponseWriter, r *http.Request) {
	rail, err := s.cfg.Library.GetDiscoverRail(r.Context(), currentUser(r).ID)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rail)
}

func (s *Server) handleRefreshDiscover(w http.ResponseWriter, r *http.Request) {
	if err := s.cfg.Library.RequestDiscoverRefresh(r.Context(), currentUser(r).ID); err != nil {
		mapErr(w, err)
		return
	}
	if s.cfg.DiscoverNotify != nil {
		s.cfg.DiscoverNotify()
	}
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) handleDismissDiscover(w http.ResponseWriter, r *http.Request) {
	if err := s.cfg.Library.DismissDiscoverCandidate(r.Context(), currentUser(r).ID, r.PathValue("id")); err != nil {
		mapErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleWishlistDiscover(w http.ResponseWriter, r *http.Request) {
	work, err := s.cfg.Library.WishlistDiscoverCandidate(r.Context(), currentUser(r).ID, r.PathValue("id"))
	if err != nil {
		s.auditWorkLimit(r, err)
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, work)
}
