package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/openwarnings"
)

type openWarningsContributionWarningResponse struct {
	LocalID        string `json:"local_id"`
	Label          string `json:"label"`
	CanonicalID    string `json:"canonical_id"`
	CanonicalLabel string `json:"canonical_label"`
	Domain         string `json:"domain"`
	Severity       string `json:"severity"`
	Spoiler        bool   `json:"spoiler"`
	Scope          string `json:"scope"`
	Note           string `json:"note"`
	Unmapped       bool   `json:"unmapped"`
}

type openWarningsContributionResponse struct {
	Work                      library.OpenWarningsContributionWork      `json:"work"`
	EligibleWarnings          []openWarningsContributionWarningResponse `json:"eligible_warnings"`
	ExcludedClosedSourceCount int                                       `json:"excluded_closed_source_count"`
	ExcludedDatasetCount      int                                       `json:"excluded_dataset_count"`
	ExcludedIdenticalCount    int                                       `json:"excluded_identical_count"`
	IntakeAvailable           bool                                      `json:"intake_available"`
	EnrichmentDisabled        bool                                      `json:"enrichment_disabled"`
	IntakeURL                 string                                    `json:"intake_url,omitempty"`
}

type openWarningsRateLimitResponse struct {
	Error             string `json:"error"`
	RetryAfterSeconds int    `json:"retry_after_seconds"`
}

func (s *Server) handleGetOpenWarningsContribution(w http.ResponseWriter, r *http.Request) {
	draft, err := s.cfg.Library.PrepareOpenWarningsContribution(r.Context(), currentUser(r).ID, r.PathValue("id"))
	if err != nil {
		mapErr(w, err)
		return
	}
	intakeURL, enrichmentDisabled, err := s.contributionIntakeState(r)
	if err != nil {
		mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, openWarningsContributionResponse{
		Work:                      draft.Work,
		EligibleWarnings:          toContributionWarningResponses(draft.EligibleWarnings),
		ExcludedClosedSourceCount: draft.ExcludedClosedSourceCount,
		ExcludedDatasetCount:      draft.ExcludedDatasetCount,
		ExcludedIdenticalCount:    draft.ExcludedIdenticalCount,
		IntakeAvailable:           intakeURL != "" && !enrichmentDisabled,
		EnrichmentDisabled:        enrichmentDisabled,
		IntakeURL:                 intakeURL,
	})
}

func (s *Server) contributionIntakeState(r *http.Request) (intakeURL string, enrichmentDisabled bool, err error) {
	if s.cfg.OpenWarnings == nil {
		return "", s.cfg.Resolver != nil && !s.cfg.Resolver.Enabled(), nil
	}
	st, err := s.cfg.OpenWarnings.Status(r.Context())
	if err != nil {
		return "", false, err
	}
	endpoint, _, err := s.cfg.OpenWarnings.ContributionEndpoint(r.Context())
	if errors.Is(err, openwarnings.ErrContributeNotConfigured) {
		return "", st.EnrichmentDisabled, nil
	}
	if err != nil {
		return "", false, err
	}
	return endpoint, st.EnrichmentDisabled, nil
}

func toContributionWarningResponses(in []library.OpenWarningsContributionWarning) []openWarningsContributionWarningResponse {
	out := make([]openWarningsContributionWarningResponse, len(in))
	for i, w := range in {
		item := openWarningsContributionWarningResponse{
			LocalID:        w.LocalID,
			Label:          w.Label,
			CanonicalID:    w.CanonicalID,
			CanonicalLabel: w.CanonicalLabel,
			Domain:         w.Domain,
			Severity:       w.Severity,
			Spoiler:        w.Spoiler,
			Scope:          w.Scope,
			Note:           w.Note,
			Unmapped:       w.Unmapped,
		}
		if w.Unmapped {
			item.CanonicalID = ""
			item.CanonicalLabel = ""
			item.Domain = ""
		}
		out[i] = item
	}
	return out
}

func (s *Server) handleSubmitOpenWarningsContribution(w http.ResponseWriter, r *http.Request) {
	var in library.OpenWarningsContributionInput
	if err := decodeStrictJSON(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json body")
		return
	}
	validated, err := s.cfg.Library.ValidateOpenWarningsContribution(r.Context(), currentUser(r).ID, r.PathValue("id"), in)
	if err != nil {
		mapErr(w, err)
		return
	}
	if s.cfg.OpenWarnings == nil {
		if s.cfg.Resolver != nil && !s.cfg.Resolver.Enabled() {
			writeErr(w, http.StatusConflict, openwarnings.ErrEnrichmentDisabled.Error())
			return
		}
		writeErr(w, http.StatusConflict, openwarnings.ErrContributeNotConfigured.Error())
		return
	}
	res, err := s.cfg.OpenWarnings.SubmitContribution(r.Context(), toContributionPayload(validated))
	if err != nil {
		mapContributeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

func toContributionPayload(v *library.ValidatedOpenWarningsContribution) openwarnings.ContributionPayload {
	creators := make([]openwarnings.ContributionCreator, len(v.Work.Creators))
	for i, c := range v.Work.Creators {
		creators[i] = openwarnings.ContributionCreator{Name: c.Name, Role: c.Role}
	}
	warnings := make([]openwarnings.ContributionWarning, len(v.Warnings))
	for i, cw := range v.Warnings {
		warnings[i] = openwarnings.ContributionWarning{
			ID:       cw.WarningID,
			Severity: cw.Severity,
			Spoiler:  cw.Spoiler,
			Scope:    cw.Scope,
			Note:     cw.Note,
		}
	}
	var releaseYear int
	if v.Work.ReleaseYear != nil {
		releaseYear = *v.Work.ReleaseYear
	}
	var olWork []string
	if id := strings.TrimPrefix(strings.TrimSpace(v.Work.Identifiers.OpenLibraryWork), "/works/"); id != "" {
		olWork = []string{id}
	}
	return openwarnings.ContributionPayload{
		MediaType:   v.Work.MediaType,
		Title:       v.Work.Title,
		Creators:    creators,
		ReleaseYear: releaseYear,
		Identifiers: openwarnings.ContributionIdentifiers{
			ISBN13:          v.Work.Identifiers.ISBN13,
			ISBN10:          v.Work.Identifiers.ISBN10,
			OpenLibraryWork: olWork,
		},
		VerifiedNone:        false,
		Warnings:            warnings,
		UnmappedLabels:      v.UnmappedLabels,
		CC0Confirmed:        true,
		OriginalObservation: true,
	}
}

func mapContributeError(w http.ResponseWriter, err error) {
	if errors.Is(err, openwarnings.ErrEnrichmentDisabled) || errors.Is(err, openwarnings.ErrContributeNotConfigured) {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	var cerr *openwarnings.ContributeError
	if !errors.As(err, &cerr) {
		mapErr(w, err)
		return
	}
	switch cerr.Kind {
	case openwarnings.ContributeErrValidation:
		writeErr(w, http.StatusBadRequest, cerr.Message)
	case openwarnings.ContributeErrRateLimited:
		if cerr.RetryAfterSeconds > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(cerr.RetryAfterSeconds))
		}
		writeJSON(w, http.StatusTooManyRequests, openWarningsRateLimitResponse{
			Error:             cerr.Message,
			RetryAfterSeconds: cerr.RetryAfterSeconds,
		})
	case openwarnings.ContributeErrUnavailable:
		writeErr(w, http.StatusServiceUnavailable, cerr.Message)
	default:
		writeErr(w, http.StatusBadGateway, cerr.Message)
	}
}
