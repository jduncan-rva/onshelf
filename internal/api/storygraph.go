package api

import (
	"context"
	"encoding/csv"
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

// writeCSVRequestError reports upload-parsing failures, which are client errors.
func writeCSVRequestError(w http.ResponseWriter, err error) {
	if !writeCSVTooLarge(w, err) {
		writeErr(w, http.StatusBadRequest, err.Error())
	}
}

func writeCSVTooLarge(w http.ResponseWriter, err error) bool {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) || errors.Is(err, importer.ErrCSVTooLarge) {
		writeErr(w, http.StatusRequestEntityTooLarge, importer.ErrCSVTooLarge.Error())
		return true
	}
	return false
}

// writeCSVImportError reports importer failures: parse/validation errors stay
// verbatim, anything else is logged and redacted.
func writeCSVImportError(w http.ResponseWriter, err error) {
	if writeCSVTooLarge(w, err) {
		return
	}
	var parseErr *csv.ParseError
	if errors.Is(err, library.ErrInvalidInput) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.As(err, &parseErr) ||
		strings.HasPrefix(err.Error(), "missing required ") || strings.HasPrefix(err.Error(), "read csv") {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeInternalErr(w, err)
}
