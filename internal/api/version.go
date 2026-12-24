package api

import (
	"net/http"

	"github.com/jduncan-rva/onshelf/internal/version"
)

func (s *Server) handleGetHouseholdVersion(w http.ResponseWriter, r *http.Request) {
	if s.cfg.ReleaseChecker == nil {
		writeJSON(w, http.StatusOK, version.Status{Info: version.Current()})
		return
	}
	writeJSON(w, http.StatusOK, s.cfg.ReleaseChecker.Check(r.Context()))
}
