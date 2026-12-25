package api

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/jduncan-rva/onshelf/internal/importer"
	"github.com/jduncan-rva/onshelf/internal/library"
)

const (
	maxMultipartMemory   = 1 << 20 // 1 MiB in memory; larger uploads spill to disk
	maxConcurrentImports = 2
)

var (
	errMissingFileField = errors.New("missing 'file' form field")

	importLimitersMu sync.Mutex
	importLimiters   = make(map[*Server]chan struct{})
)

func (s *Server) acquireImportSlot() (func(), bool) {
	importLimitersMu.Lock()
	sem := importLimiters[s]
	if sem == nil {
		sem = make(chan struct{}, maxConcurrentImports)
		importLimiters[s] = sem
	}
	importLimitersMu.Unlock()
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, true
	default:
		return nil, false
	}
}

func writeImportBusy(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "5")
	writeErr(w, http.StatusTooManyRequests, "too many concurrent imports; try again shortly")
}

type tempFileReadSeeker struct{ rs io.ReadSeeker }

func (t tempFileReadSeeker) Read(p []byte) (int, error) {
	n, err := t.rs.Read(p)
	if err != nil && err != io.EOF {
		return n, fmt.Errorf("%w: read: %w", importer.ErrTempFile, err)
	}
	return n, err
}

func (t tempFileReadSeeker) Seek(offset int64, whence int) (int64, error) {
	n, err := t.rs.Seek(offset, whence)
	if err != nil {
		return n, fmt.Errorf("%w: seek: %w", importer.ErrTempFile, err)
	}
	return n, nil
}

func isMultipartTempFileErr(err error) bool {
	var pathErr *os.PathError
	return errors.As(err, &pathErr) || errors.Is(err, io.ErrShortWrite)
}

func openImportBody(w http.ResponseWriter, r *http.Request) (io.Reader, func(), error) {
	r.Body = http.MaxBytesReader(w, r.Body, importer.MaxCSVBytes)
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if !strings.HasPrefix(ct, "multipart/form-data") {
		return r.Body, func() {}, nil
	}
	if err := r.ParseMultipartForm(maxMultipartMemory); err != nil {
		if isMultipartTempFileErr(err) {
			return nil, nil, fmt.Errorf("%w: parse multipart: %w", importer.ErrTempFile, err)
		}
		return nil, nil, err
	}
	cleanup := func() { _ = r.MultipartForm.RemoveAll() }
	// Multipart parsing may stop at the final boundary. Check the entire
	// request, including any epilogue, before importing the file.
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		cleanup()
		return nil, nil, err
	}
	f, _, err := r.FormFile("file")
	if err != nil {
		cleanup()
		if errors.Is(err, http.ErrMissingFile) {
			return nil, nil, errMissingFileField
		}
		if isMultipartTempFileErr(err) {
			return nil, nil, fmt.Errorf("%w: open: %w", importer.ErrTempFile, err)
		}
		return nil, nil, err
	}
	return tempFileReadSeeker{rs: f}, func() {
		_ = f.Close()
		cleanup()
	}, nil
}

func (s *Server) handleImportStoryGraph(w http.ResponseWriter, r *http.Request) {
	s.handleCSVImport(w, r, importer.ImportStoryGraphCSV)
}

func (s *Server) handleImportGoodreads(w http.ResponseWriter, r *http.Request) {
	s.handleCSVImport(w, r, importer.ImportGoodreadsCSV)
}

type csvImporter func(context.Context, *library.Store, string, io.Reader) (*importer.Summary, error)

func (s *Server) handleCSVImport(w http.ResponseWriter, r *http.Request, importCSV csvImporter) {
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

// writeCSVRequestError reports upload-parsing failures: size and client errors
// stay verbatim, while server-side temp-file failures are logged and redacted.
func writeCSVRequestError(w http.ResponseWriter, err error) {
	if writeCSVTooLarge(w, err) {
		return
	}
	if errors.Is(err, importer.ErrTempFile) {
		writeInternalErr(w, err)
		return
	}
	writeErr(w, http.StatusBadRequest, err.Error())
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
	if errors.Is(err, importer.ErrTempFile) {
		writeInternalErr(w, err)
		return
	}
	var parseErr *csv.ParseError
	if errors.Is(err, library.ErrInvalidInput) ||
		errors.Is(err, importer.ErrTooManyRows) ||
		errors.Is(err, importer.ErrTooManyISBNs) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.As(err, &parseErr) ||
		strings.HasPrefix(err.Error(), "missing required ") ||
		strings.HasPrefix(err.Error(), "read csv") {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeInternalErr(w, err)
}
