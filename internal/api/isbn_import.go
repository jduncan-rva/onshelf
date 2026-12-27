package api

import (
	"net/http"

	"github.com/jduncan-rva/onshelf/internal/importer"
	"github.com/jduncan-rva/onshelf/internal/library"
)

func (s *Server) handleImportISBNs(w http.ResponseWriter, r *http.Request) {
	format, err := importer.NormalizeISBNImportFormat(r.URL.Query().Get("format"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	release, ok := s.acquireImportSlot()
	if !ok {
		writeImportBusy(w)
		return
	}
	defer release()
	reader, cleanup, err := openImportBody(w, r)
	if err != nil {
		writeCSVRequestError(w, err)
		return
	}
	defer cleanup()
	sum, err := importer.ImportISBNs(r.Context(), s.cfg.Library, currentUser(r).ID, format, reader)
	if sum != nil && sum.WorkLimitDenied {
		s.auditWorkLimit(r, library.ErrWorkLimit)
	}
	if sum != nil && sum.EnrichmentPending {
		s.wake(r.Context(), WorkerEnricher)
	}
	if err != nil {
		writeCSVImportError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sum)
}
