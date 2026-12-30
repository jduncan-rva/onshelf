package api

import (
	"net/http"

	"github.com/jduncan-rva/onshelf/internal/library"
)

type householdSearchLinksPayload struct {
	Links []library.HouseholdSearchLink `json:"links"`
}

func (s *Server) handleGetHouseholdSearchLinks(w http.ResponseWriter, r *http.Request) {
	links, err := s.cfg.Library.ListHouseholdSearchLinks(r.Context())
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, householdSearchLinksPayload{Links: links})
}

func (s *Server) handleSetHouseholdSearchLinks(w http.ResponseWriter, r *http.Request) {
	var in householdSearchLinksPayload
	if err := decodeJSONLimit(r, &in, 1<<20); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	if in.Links == nil {
		writeErr(w, http.StatusBadRequest, "links array is required")
		return
	}
	saved, err := s.cfg.Library.SetHouseholdSearchLinks(r.Context(), in.Links)
	if err != nil {
		mapErr(w, err)
		return
	}
	s.audit(r, "settings.search_links.update", "success", "")
	writeJSON(w, http.StatusOK, householdSearchLinksPayload{Links: saved})
}
