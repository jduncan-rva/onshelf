package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/library"
)

func (s *Server) handleCheck(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	var res library.Resolver
	if s.cfg.Resolver != nil && s.cfg.Resolver.Enabled() {
		res = s.cfg.Resolver
	}
	out, err := s.cfg.Library.CheckBook(r.Context(), currentUser(r).ID, q, res)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleLookup(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeErr(w, http.StatusBadRequest, "query parameter q is required")
		return
	}
	parsed := library.ParseLookupInput(q)
	if parsed.Kind == library.LookupKindShortLink {
		writeJSON(w, http.StatusOK, map[string]any{
			"candidates": []any{},
			"input_kind": parsed.Kind,
			"notice":     parsed.Notice,
		})
		return
	}
	resp := map[string]any{
		"candidates": []any{},
		"input_kind": parsed.Kind,
	}
	if parsed.ASIN != "" {
		resp["asin"] = parsed.ASIN
	}
	if s.cfg.Resolver == nil || !s.cfg.Resolver.Enabled() {
		resp["enrichment_enabled"] = false
		writeJSON(w, http.StatusOK, resp)
		return
	}
	cands, err := s.lookupCandidates(r.Context(), parsed)
	if err != nil {
		resp["error"] = err.Error()
		writeJSON(w, http.StatusOK, resp)
		return
	}
	if len(cands) > 0 {
		resp["candidates"] = cands
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) lookupCandidates(ctx context.Context, parsed library.LookupInput) ([]library.CandidateBook, error) {
	switch parsed.Kind {
	case library.LookupKindISBN:
		cand, err := s.cfg.Resolver.LookupISBN(ctx, parsed.ISBN13)
		if err != nil || cand == nil {
			return nil, err
		}
		return []library.CandidateBook{*cand}, nil
	case library.LookupKindASIN, library.LookupKindKindleLink:
		return s.lookupASIN(ctx, parsed.ASIN, parsed.Text)
	default:
		return s.cfg.Resolver.Search(ctx, parsed.Text)
	}
}

func (s *Server) lookupASIN(ctx context.Context, asin, fallbackText string) ([]library.CandidateBook, error) {
	cand, err := s.cfg.Resolver.LookupASIN(ctx, asin)
	if err != nil {
		return nil, err
	}
	if cand != nil {
		cand.ASIN = asin
		return []library.CandidateBook{*cand}, nil
	}
	if fallbackText == "" {
		return nil, nil
	}
	cands, err := s.cfg.Resolver.Search(ctx, fallbackText)
	if err != nil {
		return nil, err
	}
	for i := range cands {
		cands[i].ASIN = asin
	}
	return cands, nil
}

func (s *Server) handleListWorks(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset, err := parsePagination(q)
	if err != nil {
		mapErr(w, err)
		return
	}
	f := library.ListFilter{
		Query: q.Get("q"),
		Mood:  q.Get("mood"), Pace: q.Get("pace"), Worked: q.Get("worked"), Dragged: q.Get("dragged"), DNFReason: q.Get("dnf_reason"), Keep: q.Get("keep"),
		Filter:       q.Get("filter"),
		Ownership:    q.Get("ownership"),
		ReadingState: q.Get("reading_state"),
		Format:       q.Get("format"),
		Provider:     q.Get("provider"),
		AuthorID:     q.Get("author_id"),
		SeriesID:     q.Get("series_id"),
		Title:        q.Get("title"),
		Author:       q.Get("author"),
		Genres:       q["genre"],
		Tags:         q["tag"],
		Length:       q.Get("length"),
		Sort:         q.Get("sort"),
		Limit:        limit,
		Offset:       offset,
	}
	if err := parseStructuredBounds(q, &f); err != nil {
		mapErr(w, err)
		return
	}
	res, err := s.cfg.Library.SearchWorks(r.Context(), currentUser(r).ID, f, s.search)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// parsePagination parses limit and offset; omitted or empty values keep the
// zero defaults, and any other non-integer value is rejected.
func parsePagination(q url.Values) (limit, offset int, err error) {
	for name, dst := range map[string]*int{"limit": &limit, "offset": &offset} {
		if raw := q.Get(name); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil {
				return 0, 0, fmt.Errorf("%w: %s must be an integer, got %q", library.ErrInvalidInput, name, raw)
			}
			*dst = v
		}
	}
	return limit, offset, nil
}

// parseStructuredBounds parses the typed length and rating query parameters;
// range and consistency checks live in library.ListWorks.
func parseStructuredBounds(q url.Values, f *library.ListFilter) error {
	for name, dst := range map[string]**int{
		"min_pages": &f.MinPages, "max_pages": &f.MaxPages,
		"min_duration_minutes": &f.MinDurationMinutes, "max_duration_minutes": &f.MaxDurationMinutes,
	} {
		if raw := q.Get(name); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil {
				return fmt.Errorf("%w: %s must be a non-negative integer, got %q", library.ErrInvalidInput, name, raw)
			}
			*dst = &v
		}
	}
	for name, dst := range map[string]**float64{"min_rating": &f.MinRating, "max_rating": &f.MaxRating} {
		if raw := q.Get(name); raw != "" {
			v, err := strconv.ParseFloat(raw, 64)
			if err != nil {
				return fmt.Errorf("%w: %s must be a number, got %q", library.ErrInvalidInput, name, raw)
			}
			*dst = &v
		}
	}
	switch raw := q.Get("rated"); raw {
	case "":
	case "true", "false":
		rated := raw == "true"
		f.Rated = &rated
	default:
		return fmt.Errorf("%w: rated must be true or false, got %q", library.ErrInvalidInput, raw)
	}
	return nil
}

func (s *Server) handleCreateWork(w http.ResponseWriter, r *http.Request) {
	var in library.CreateWorkInput
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	detail, err := s.cfg.Library.CreateWork(r.Context(), currentUser(r).ID, in)
	if err != nil {
		s.auditWorkLimit(r, err)
		mapErr(w, err)
		return
	}
	if detail.EnrichmentStatus == "pending" || detail.IndexTagsStatus == "pending" {
		s.wake(r.Context())
	}
	writeJSON(w, http.StatusCreated, detail)
}

func (s *Server) handleGetWork(w http.ResponseWriter, r *http.Request) {
	detail, err := s.cfg.Library.GetWork(r.Context(), currentUser(r).ID, r.PathValue("id"))
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) handleUpdateWork(w http.ResponseWriter, r *http.Request) {
	var in library.UpdateWorkInput
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	detail, err := s.cfg.Library.UpdateWork(r.Context(), currentUser(r).ID, r.PathValue("id"), in)
	if err != nil {
		mapErr(w, err)
		return
	}
	if detail.EnrichmentStatus == "pending" {
		s.wake(r.Context())
	}
	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) handleDeleteWork(w http.ResponseWriter, r *http.Request) {
	if err := s.cfg.Library.DeleteWork(r.Context(), currentUser(r).ID, r.PathValue("id")); err != nil {
		mapErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleEnrichWork(w http.ResponseWriter, r *http.Request) {
	if err := s.cfg.Library.QueueEnrichment(r.Context(), currentUser(r).ID, r.PathValue("id")); err != nil {
		mapErr(w, err)
		return
	}
	s.wake(r.Context())
	writeJSON(w, http.StatusAccepted, map[string]bool{"queued": true})
}

func (s *Server) handleAddCopy(w http.ResponseWriter, r *http.Request) {
	var in library.CopyInput
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	c, err := s.cfg.Library.AddCopy(r.Context(), currentUser(r).ID, r.PathValue("id"), in)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, c)
}

func (s *Server) handleUpdateCopy(w http.ResponseWriter, r *http.Request) {
	var in library.CopyUpdate
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	c, err := s.cfg.Library.UpdateCopy(r.Context(), currentUser(r).ID, r.PathValue("id"), in)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) handleDeleteCopy(w http.ResponseWriter, r *http.Request) {
	if err := s.cfg.Library.DeleteCopy(r.Context(), currentUser(r).ID, r.PathValue("id")); err != nil {
		mapErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleUpsertUserState(w http.ResponseWriter, r *http.Request) {
	var in library.UserStateInput
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid user state: "+err.Error()+"; use reflection and impression instead of review, private_notes, moods and pace")
		return
	}
	ub, err := s.cfg.Library.UpsertUserState(r.Context(), currentUser(r).ID, r.PathValue("id"), in)
	if err != nil {
		mapErr(w, err)
		return
	}
	s.wakeExtraction(r.Context(), ub)
	writeJSON(w, http.StatusOK, ub)
}

func (s *Server) handleLeaveTBR(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Copies []library.ConfirmedCopy `json:"copies"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	visible, err := s.cfg.Library.LeaveTBR(r.Context(), currentUser(r).ID, r.PathValue("id"), in.Copies)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"visible": visible})
}

func (s *Server) handleAddReadRun(w http.ResponseWriter, r *http.Request) {
	var in library.ReadRunInput
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	run, err := s.cfg.Library.AddReadRun(r.Context(), currentUser(r).ID, r.PathValue("id"), in)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, run)
}

func (s *Server) handleUpdateReadRun(w http.ResponseWriter, r *http.Request) {
	var in library.ReadRunPatch
	if err := decodeJSON(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	run, err := s.cfg.Library.UpdateReadRun(r.Context(), currentUser(r).ID, r.PathValue("id"), in)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, run)
}

func (s *Server) handleDeleteReadRun(w http.ResponseWriter, r *http.Request) {
	if err := s.cfg.Library.DeleteReadRun(r.Context(), currentUser(r).ID, r.PathValue("id")); err != nil {
		mapErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
