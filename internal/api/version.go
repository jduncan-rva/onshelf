package api

import (
	"errors"
	"log"
	"net/http"

	"github.com/jduncan-rva/onshelf/internal/version"
)

func (s *Server) handleGetHouseholdVersion(w http.ResponseWriter, _ *http.Request) {
	if s.cfg.ReleaseChecker == nil {
		writeJSON(w, http.StatusOK, version.Current())
		return
	}
	writeJSON(w, http.StatusOK, s.cfg.ReleaseChecker.Current())
}

func (s *Server) handleCheckHouseholdVersion(w http.ResponseWriter, r *http.Request) {
	if s.cfg.ReleaseChecker == nil {
		writeErr(w, http.StatusServiceUnavailable, "release checker is unavailable")
		return
	}
	res, err := s.cfg.ReleaseChecker.Check(r.Context())
	if err != nil {
		if errors.Is(err, version.ErrDevBuild) {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		log.Printf("version: release check failed: %v", err)
		var upErr *version.UpstreamError
		if errors.As(err, &upErr) {
			writeErr(w, http.StatusBadGateway, upErr.Message)
			return
		}
		writeErr(w, http.StatusBadGateway, "failed to check GitHub releases")
		return
	}
	writeJSON(w, http.StatusOK, res)
}
