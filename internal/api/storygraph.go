package api

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/importer"
)

func (s *Server) handleImportStoryGraph(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, importer.MaxCSVBytes)
	var reader io.Reader = r.Body
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		if err := r.ParseMultipartForm(importer.MaxCSVBytes); err != nil {
			writeStoryGraphError(w, err)
			return
		}
		defer r.MultipartForm.RemoveAll()
		// Multipart parsing may stop at the final boundary. Check the entire
		// request, including any epilogue, before importing the file.
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			writeStoryGraphError(w, err)
			return
		}
		f, _, err := r.FormFile("file")
		if err != nil {
			writeErr(w, http.StatusBadRequest, "missing 'file' form field")
			return
		}
		defer f.Close()
		reader = f
	}
	sum, err := importer.ImportStoryGraphCSV(r.Context(), s.cfg.Library, currentUser(r).ID, reader)
	if err != nil {
		writeStoryGraphError(w, err)
		return
	}
	if s.cfg.Enricher != nil && sum.WorksCreated > 0 {
		s.cfg.Enricher.Notify()
	}
	writeJSON(w, http.StatusOK, sum)
}

func writeStoryGraphError(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) || errors.Is(err, importer.ErrCSVTooLarge) {
		writeErr(w, http.StatusRequestEntityTooLarge, importer.ErrCSVTooLarge.Error())
		return
	}
	writeErr(w, http.StatusBadRequest, err.Error())
}
