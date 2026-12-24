package api

import (
	"io"
	"net/http"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/importer"
)

func (s *Server) handleImportISBNs(w http.ResponseWriter, r *http.Request) {
	format, err := importer.NormalizeISBNImportFormat(r.URL.Query().Get("format"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, importer.MaxCSVBytes)
	var reader io.Reader = r.Body
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		if err := r.ParseMultipartForm(importer.MaxCSVBytes); err != nil {
			writeCSVRequestError(w, err)
			return
		}
		defer r.MultipartForm.RemoveAll()
		// Multipart parsing may stop at the final boundary. Check the entire
		// request, including any epilogue, before importing the file.
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			writeCSVRequestError(w, err)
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
	sum, err := importer.ImportISBNs(r.Context(), s.cfg.Library, currentUser(r).ID, format, reader)
	if s.cfg.Enricher != nil && sum != nil && sum.EnrichmentPending {
		s.cfg.Enricher.Notify()
	}
	if err != nil {
		writeCSVImportError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sum)
}
