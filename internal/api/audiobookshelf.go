package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"unicode"

	"github.com/jduncan-rva/onshelf/internal/audiobookshelf"
)

func (s *Server) handleGetAudiobookshelf(w http.ResponseWriter, r *http.Request) {
	st, err := s.cfg.Audiobookshelf.Status(r.Context(), currentUser(r).ID)
	if err != nil {
		writeAudiobookshelfErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handlePutAudiobookshelf(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ServerURL string `json:"server_url"`
		Token     string `json:"token"`
	}
	if err := decodeStrictJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	st, err := s.cfg.Audiobookshelf.SaveCredentials(r.Context(), currentUser(r).ID, body.ServerURL, body.Token)
	if err != nil {
		writeAudiobookshelfErr(w, err)
		return
	}
	s.audit(r, "audiobookshelf.link", "success", currentUser(r).ID)
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleDeleteAudiobookshelf(w http.ResponseWriter, r *http.Request) {
	if err := s.cfg.Audiobookshelf.DeleteCredentials(r.Context(), currentUser(r).ID); err != nil {
		writeAudiobookshelfErr(w, err)
		return
	}
	s.audit(r, "audiobookshelf.unlink", "success", currentUser(r).ID)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleTestAudiobookshelf(w http.ResponseWriter, r *http.Request) {
	if hasNonEmptyBody(r) {
		writeErr(w, http.StatusBadRequest, "request body is not accepted")
		return
	}
	if err := s.cfg.Audiobookshelf.TestConnection(r.Context(), currentUser(r).ID); err != nil {
		writeAudiobookshelfErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleSyncAudiobookshelf(w http.ResponseWriter, r *http.Request) {
	if hasNonEmptyBody(r) {
		writeErr(w, http.StatusBadRequest, "request body is not accepted")
		return
	}
	st, err := s.cfg.Audiobookshelf.SyncUser(r.Context(), currentUser(r).ID)
	if err != nil {
		writeAudiobookshelfErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func decodeStrictJSON(r *http.Request, dst any) error {
	if err := requireJSONContentType(r); err != nil {
		return err
	}
	if r.Body == nil {
		return io.EOF
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("unexpected trailing json")
	}
	return nil
}

// hasNonEmptyBody reports whether the request carries any non-whitespace
// character, using the same Unicode whitespace rules as bytes.TrimSpace. It
// streams the whole body rune by rune and stops at the first content rune, so
// large whitespace prefixes cannot hide content and the result does not depend
// on how reads are chunked. A read error is reported as nonempty so the caller
// rejects the request instead of treating it as empty.
func hasNonEmptyBody(r *http.Request) bool {
	if r.Body == nil || r.Body == http.NoBody {
		return false
	}
	br := bufio.NewReader(r.Body)
	for {
		ch, _, err := br.ReadRune()
		if errors.Is(err, io.EOF) {
			return false
		}
		if err != nil || !unicode.IsSpace(ch) {
			return true
		}
	}
}

func writeAudiobookshelfErr(w http.ResponseWriter, err error) {
	var safeErr *audiobookshelf.SafeError
	safeMsg := ""
	if errors.As(err, &safeErr) {
		safeMsg = safeErr.Message
	}

	switch {
	case errors.Is(err, audiobookshelf.ErrUnavailable):
		writeErr(w, http.StatusServiceUnavailable, orDefault(safeMsg, "audiobookshelf connector is disabled"))
	case errors.Is(err, audiobookshelf.ErrInvalidInput), errors.Is(err, audiobookshelf.ErrDisallowedURL):
		writeErr(w, http.StatusBadRequest, orDefault(safeMsg, "invalid audiobookshelf configuration"))
	case errors.Is(err, audiobookshelf.ErrNotLinked):
		writeErr(w, http.StatusNotFound, "audiobookshelf account is not linked")
	case errors.Is(err, audiobookshelf.ErrBusy):
		writeErr(w, http.StatusConflict, orDefault(safeMsg, "audiobookshelf sync already in progress"))
	case errors.Is(err, audiobookshelf.ErrDecrypt):
		writeErr(w, http.StatusBadGateway, orDefault(safeMsg, "stored credentials could not be decrypted; save a new token"))
	default:
		var upErr *audiobookshelf.UpstreamError
		if errors.As(err, &upErr) {
			writeErr(w, http.StatusBadGateway, orDefault(upErr.Message, "audiobookshelf request failed"))
			return
		}
		if errors.Is(err, context.DeadlineExceeded) {
			writeErr(w, http.StatusBadGateway, "audiobookshelf request timed out")
			return
		}
		writeErr(w, http.StatusInternalServerError, orDefault(safeMsg, "audiobookshelf operation failed"))
	}
}

func orDefault(s, fallback string) string {
	if s != "" {
		return s
	}
	return fallback
}

func (s *Server) registerAudiobookshelfRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/audiobookshelf", s.requireAuth(s.handleGetAudiobookshelf))
	m.HandleFunc("PUT /api/v1/audiobookshelf", s.requireAuth(denyAccessTokens(requireJSON(s.handlePutAudiobookshelf))))
	m.HandleFunc("DELETE /api/v1/audiobookshelf", s.requireAuth(denyAccessTokens(s.handleDeleteAudiobookshelf)))
	m.HandleFunc("POST /api/v1/audiobookshelf/test", s.requireAuth(s.handleTestAudiobookshelf))
	m.HandleFunc("POST /api/v1/audiobookshelf/sync", s.requireAuth(s.handleSyncAudiobookshelf))
}
