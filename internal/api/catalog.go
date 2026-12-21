package api

import (
	"errors"
	"log"
	"net/http"

	"github.com/jduncan-rva/onshelf/internal/library"
)

func (s *Server) handleListAuthors(w http.ResponseWriter, r *http.Request) {
	authors, err := s.cfg.Library.ListAuthors(r.Context(), currentUser(r).ID)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"authors": authors})
}

func (s *Server) handleListSeries(w http.ResponseWriter, r *http.Request) {
	items, err := s.cfg.Library.ListSeries(r.Context(), currentUser(r).ID)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"series": items})
}

func (s *Server) handleGetSeries(w http.ResponseWriter, r *http.Request) {
	item, err := s.cfg.Library.GetSeries(r.Context(), currentUser(r).ID, r.PathValue("id"))
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	stats, err := s.cfg.Library.Stats(r.Context(), currentUser(r).ID, r.URL.Query().Get("year"))
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func (s *Server) handleCover(w http.ResponseWriter, r *http.Request) {
	full, err := s.cfg.Library.GetCoverPath(r.Context(), r.PathValue("work_id"))
	if err != nil {
		if errors.Is(err, library.ErrNotFound) {
			http.NotFound(w, r)
		} else {
			log.Printf("cover: %v", err)
			http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		}
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=86400")
	http.ServeFile(w, r, full)
}
