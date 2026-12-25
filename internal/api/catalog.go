package api

import (
	"errors"
	"log"
	"net/http"
	"strconv"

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

func (s *Server) handleGetAuthor(w http.ResponseWriter, r *http.Request) {
	author, err := s.cfg.Library.GetAuthor(r.Context(), currentUser(r).ID, r.PathValue("id"))
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, author)
}

func (s *Server) handleEnrichAuthor(w http.ResponseWriter, r *http.Request) {
	authorID := r.PathValue("id")
	if _, err := s.cfg.Library.GetAuthor(r.Context(), currentUser(r).ID, authorID); err != nil {
		mapErr(w, err)
		return
	}
	if err := s.cfg.Library.QueueAuthorEnrichment(r.Context(), authorID); err != nil {
		mapErr(w, err)
		return
	}
	if s.cfg.Enricher != nil {
		s.cfg.Enricher.Notify()
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "pending"})
}

func (s *Server) handleAuthorPhoto(w http.ResponseWriter, r *http.Request) {
	full, err := s.cfg.Library.GetAuthorPhotoPath(r.Context(), currentUser(r).ID, r.PathValue("id"))
	if err != nil {
		if errors.Is(err, library.ErrNotFound) {
			http.NotFound(w, r)
		} else {
			log.Printf("author photo: %v", err)
			http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		}
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeFile(w, r, full)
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

func (s *Server) handleEnrichSeries(w http.ResponseWriter, r *http.Request) {
	seriesID := r.PathValue("id")
	if _, err := s.cfg.Library.GetSeries(r.Context(), currentUser(r).ID, seriesID); err != nil {
		mapErr(w, err)
		return
	}
	if s.cfg.Resolver == nil || !s.cfg.Resolver.Enabled() {
		writeJSON(w, http.StatusOK, map[string]string{"status": "disabled"})
		return
	}
	if err := s.cfg.Library.QueueSeriesEnrichment(r.Context(), seriesID); err != nil {
		mapErr(w, err)
		return
	}
	if s.cfg.Enricher != nil {
		s.cfg.Enricher.Notify()
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "pending"})
}

func (s *Server) handleWishlistSeriesVolume(w http.ResponseWriter, r *http.Request) {
	position, err := strconv.Atoi(r.PathValue("position"))
	if err != nil || position < 1 {
		writeErr(w, http.StatusBadRequest, "position must be a positive integer")
		return
	}
	work, err := s.cfg.Library.WishlistSeriesVolume(r.Context(), currentUser(r).ID, r.PathValue("id"), position)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, work)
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
	full, err := s.cfg.Library.GetCoverPath(r.Context(), currentUser(r).ID, r.PathValue("work_id"))
	if err != nil {
		if errors.Is(err, library.ErrNotFound) {
			http.NotFound(w, r)
		} else {
			log.Printf("cover: %v", err)
			http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		}
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeFile(w, r, full)
}
