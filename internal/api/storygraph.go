package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/importer"
	"github.com/jduncan-rva/onshelf/internal/library"
)

func (s *Server) handleImportStoryGraph(w http.ResponseWriter, r *http.Request) {
	s.handleCSVImport(w, r, importer.ImportStoryGraphCSV)
}

func (s *Server) handleImportGoodreads(w http.ResponseWriter, r *http.Request) {
	s.handleCSVImport(w, r, importer.ImportGoodreadsCSV)
}

type csvImporter func(context.Context, *library.Store, string, io.Reader) (*importer.Summary, error)

func (s *Server) handleCSVImport(w http.ResponseWriter, r *http.Request, importCSV csvImporter) {
	r.Body = http.MaxBytesReader(w, r.Body, importer.MaxCSVBytes)
	var reader io.Reader = r.Body
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		if err := r.ParseMultipartForm(importer.MaxCSVBytes); err != nil {
			writeCSVImportError(w, err)
			return
		}
		defer r.MultipartForm.RemoveAll()
		// Multipart parsing may stop at the final boundary. Check the entire
		// request, including any epilogue, before importing the file.
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			writeCSVImportError(w, err)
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
	sum, err := importCSV(r.Context(), s.cfg.Library, currentUser(r).ID, reader)
	if s.cfg.Enricher != nil && sum != nil && sum.EnrichmentPending {
		s.cfg.Enricher.Notify()
	}
	if err != nil {
		writeCSVImportError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sum)
}

func writeCSVImportError(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) || errors.Is(err, importer.ErrCSVTooLarge) {
		writeErr(w, http.StatusRequestEntityTooLarge, importer.ErrCSVTooLarge.Error())
		return
	}
	writeErr(w, http.StatusBadRequest, err.Error())
}
