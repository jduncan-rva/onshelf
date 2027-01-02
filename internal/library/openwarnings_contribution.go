package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/jduncan-rva/onshelf/internal/openwarnings/taxonomy"
)

const (
	// MaxOpenWarningsContributionNoteBytes is the maximum UTF-8 byte length allowed
	// for each warning note submitted to OpenWarnings.
	MaxOpenWarningsContributionNoteBytes = 240
	// MaxOpenWarningsContributionScopeChars is the maximum length in UTF-16 code units
	// (matching JavaScript string.length) allowed for each warning scope submitted to OpenWarnings.
	MaxOpenWarningsContributionScopeChars = 64
)

// OpenWarningsCreator is a public creator credit on an OpenWarnings contribution payload.
type OpenWarningsCreator struct {
	Name string `json:"name"`
	Role string `json:"role"`
}

// OpenWarningsIdentifiers holds public bibliographic identifiers for a contributed work.
type OpenWarningsIdentifiers struct {
	ISBN13          []string `json:"isbn13,omitempty"`
	ISBN10          []string `json:"isbn10,omitempty"`
	OpenLibraryWork string   `json:"openlibrary_work,omitempty"`
}

// OpenWarningsContributionWork holds public-metadata-only work fields for an OpenWarnings contribution.
type OpenWarningsContributionWork struct {
	MediaType   string                  `json:"media_type"`
	Title       string                  `json:"title"`
	Creators    []OpenWarningsCreator   `json:"creators"`
	ReleaseYear *int                    `json:"release_year,omitempty"`
	Identifiers OpenWarningsIdentifiers `json:"identifiers"`
}

// OpenWarningsContributionWarning is one eligible manual warning candidate prepared for contribution.
type OpenWarningsContributionWarning struct {
	LocalID        string `json:"local_id"`
	Label          string `json:"label"`
	CanonicalID    string `json:"canonical_id,omitempty"`
	CanonicalLabel string `json:"canonical_label,omitempty"`
	Domain         string `json:"domain,omitempty"`
	Severity       string `json:"severity"`
	Spoiler        bool   `json:"spoiler"`
	Scope          string `json:"scope,omitempty"`
	Note           string `json:"note"`
	Unmapped       bool   `json:"unmapped"`
}

// OpenWarningsContributionDraft summarizes eligible manual warnings and public work metadata
// for an explicit CC0 contribution to OpenWarnings.
type OpenWarningsContributionDraft struct {
	Work                      OpenWarningsContributionWork      `json:"work"`
	EligibleWarnings          []OpenWarningsContributionWarning `json:"eligible_warnings"`
	ExcludedClosedSourceCount int                               `json:"excluded_closed_source_count"`
	ExcludedDatasetCount      int                               `json:"excluded_dataset_count"`
	ExcludedIdenticalCount    int                               `json:"excluded_identical_count"`
}

// OpenWarningsContributionWarningInput selects one eligible local warning by ID
// with caller-reviewed severity, spoiler flag, scope, and note.
type OpenWarningsContributionWarningInput struct {
	LocalID  string `json:"local_id"`
	Severity string `json:"severity,omitempty"`
	Spoiler  bool   `json:"spoiler,omitempty"`
	Scope    string `json:"scope,omitempty"`
	Note     string `json:"note,omitempty"`
}

// OpenWarningsContributionInput is the caller's explicit, confirmed contribution request.
type OpenWarningsContributionInput struct {
	CC0Confirmed        bool                                   `json:"cc0_confirmed"`
	OriginalObservation bool                                   `json:"original_observation"`
	Warnings            []OpenWarningsContributionWarningInput `json:"warnings"`
}

// OpenWarningsContributionCanonicalEntry is one validated canonical warning ready for submission.
type OpenWarningsContributionCanonicalEntry struct {
	WarningID string `json:"warning_id"`
	Severity  string `json:"severity,omitempty"`
	Spoiler   bool   `json:"spoiler"`
	Scope     string `json:"scope,omitempty"`
	Note      string `json:"note,omitempty"`
}

// ValidatedOpenWarningsContribution is the authoritative, firewall-checked submission
// payload produced by Store.ValidateOpenWarningsContribution.
type ValidatedOpenWarningsContribution struct {
	Work           OpenWarningsContributionWork             `json:"work"`
	Warnings       []OpenWarningsContributionCanonicalEntry `json:"warnings"`
	UnmappedLabels []string                                 `json:"unmapped_labels"`
}

type datasetWarningKey struct {
	canonicalID string
	severity    string
	note        string
}

type datasetSubmissionKey struct {
	datasetWarningKey
	scope   string
	spoiler bool
}

type contributionExclusion uint8

const (
	contributionExcludedClosedSource contributionExclusion = iota + 1
	contributionExcludedDataset
	contributionExcludedIdentical
)

// PrepareOpenWarningsContribution builds the public-metadata-only contribution draft
// for a work visible to userID, excluding closed-source, unmodified dataset, and
// identically-present dataset warnings.
func (s *Store) PrepareOpenWarningsContribution(ctx context.Context, userID, workID string) (*OpenWarningsContributionDraft, error) {
	if err := requireVisibleWork(ctx, s.db, userID, workID); err != nil {
		return nil, err
	}
	work, local, ow, tax, err := s.loadOpenWarningsContributionContext(ctx, workID)
	if err != nil {
		return nil, err
	}
	draft := &OpenWarningsContributionDraft{
		Work:                 work,
		ExcludedDatasetCount: countUnmodifiedDatasetWarnings(local, ow, tax),
	}
	draft.EligibleWarnings = evaluateOpenWarningsEligibility(local, ow, tax, draft)
	return draft, nil
}

// ValidateOpenWarningsContribution enforces visibility, explicit CC0 and original-observation
// confirmations, the closed-ToS firewall, canonical ID vs unmapped_labels shaping, severity
// normalization, and the 240-byte UTF-8 note limit.
func (s *Store) ValidateOpenWarningsContribution(ctx context.Context, userID, workID string, in OpenWarningsContributionInput) (*ValidatedOpenWarningsContribution, error) {
	if err := requireVisibleWork(ctx, s.db, userID, workID); err != nil {
		return nil, err
	}
	if !in.CC0Confirmed || !in.OriginalObservation {
		return nil, fmt.Errorf("%w: both cc0_confirmed and original_observation must be confirmed", ErrInvalidInput)
	}
	if len(in.Warnings) == 0 {
		return nil, fmt.Errorf("%w: at least one eligible warning is required", ErrInvalidInput)
	}

	work, local, ow, tax, err := s.loadOpenWarningsContributionContext(ctx, workID)
	if err != nil {
		return nil, err
	}
	eligible := evaluateOpenWarningsEligibility(local, ow, tax, nil)
	submissionIdentical := buildDatasetSubmissionKeys(ow, tax)
	out := &ValidatedOpenWarningsContribution{
		Work:           work,
		Warnings:       make([]OpenWarningsContributionCanonicalEntry, 0, len(in.Warnings)),
		UnmappedLabels: make([]string, 0),
	}
	if err := validateContributionEntries(in.Warnings, eligible, submissionIdentical, out); err != nil {
		return nil, err
	}
	return out, nil
}

func validateContributionEntries(items []OpenWarningsContributionWarningInput, eligible []OpenWarningsContributionWarning, submissionIdentical map[datasetSubmissionKey]struct{}, out *ValidatedOpenWarningsContribution) error {
	eligibleByID := make(map[string]OpenWarningsContributionWarning, len(eligible))
	for _, w := range eligible {
		eligibleByID[w.LocalID] = w
	}
	v := &contributionEntryValidator{
		eligibleByID:  eligibleByID,
		seenLocal:     make(map[string]struct{}, len(items)),
		seenCanonical: make(map[string]struct{}, len(items)),
		identical:     submissionIdentical,
	}
	for _, item := range items {
		if err := v.validateAndAppend(item, out); err != nil {
			return err
		}
	}
	return nil
}

type contributionEntryValidator struct {
	eligibleByID  map[string]OpenWarningsContributionWarning
	seenLocal     map[string]struct{}
	seenCanonical map[string]struct{}
	identical     map[datasetSubmissionKey]struct{}
}

func (v *contributionEntryValidator) validateAndAppend(item OpenWarningsContributionWarningInput, out *ValidatedOpenWarningsContribution) error {
	localID := strings.TrimSpace(item.LocalID)
	elig, ok := v.eligibleByID[localID]
	if !ok {
		return fmt.Errorf("%w: warning %q is not eligible for OpenWarnings contribution", ErrInvalidInput, localID)
	}
	if _, dup := v.seenLocal[localID]; dup {
		return fmt.Errorf("%w: duplicate warning %q in contribution", ErrInvalidInput, localID)
	}
	v.seenLocal[localID] = struct{}{}

	severity, err := validateContributionSeverity(item.Severity)
	if err != nil {
		return err
	}
	note := strings.TrimSpace(item.Note)
	if len(note) > MaxOpenWarningsContributionNoteBytes {
		return fmt.Errorf("%w: contribution note must be at most %d UTF-8 bytes", ErrInvalidInput, MaxOpenWarningsContributionNoteBytes)
	}
	scope := strings.TrimSpace(item.Scope)
	if !utf8.ValidString(scope) || len(utf16.Encode([]rune(scope))) > MaxOpenWarningsContributionScopeChars {
		return fmt.Errorf("%w: contribution scope must be valid UTF-8 and at most %d characters", ErrInvalidInput, MaxOpenWarningsContributionScopeChars)
	}
	if elig.Unmapped {
		out.UnmappedLabels = append(out.UnmappedLabels, elig.Label)
		return nil
	}
	if _, dup := v.seenCanonical[elig.CanonicalID]; dup {
		return fmt.Errorf("%w: duplicate canonical warning %q in contribution", ErrInvalidInput, elig.CanonicalID)
	}
	v.seenCanonical[elig.CanonicalID] = struct{}{}
	if _, identical := v.identical[datasetSubmissionKey{datasetWarningKey{elig.CanonicalID, severity, note}, scope, item.Spoiler}]; identical {
		return fmt.Errorf("%w: warning %q is already identically present in OpenWarnings", ErrInvalidInput, elig.CanonicalID)
	}
	out.Warnings = append(out.Warnings, OpenWarningsContributionCanonicalEntry{
		WarningID: elig.CanonicalID,
		Severity:  severity,
		Spoiler:   item.Spoiler,
		Scope:     scope,
		Note:      note,
	})
	return nil
}

func (s *Store) loadOpenWarningsContributionContext(ctx context.Context, workID string) (OpenWarningsContributionWork, []ContentWarning, *OpenWarningsResult, *taxonomy.Taxonomy, error) {
	work, err := s.loadPublicContributionWork(ctx, workID)
	if err != nil {
		return OpenWarningsContributionWork{}, nil, nil, nil, err
	}
	local, err := s.loadContentWarnings(ctx, workID)
	if err != nil {
		return OpenWarningsContributionWork{}, nil, nil, nil, err
	}
	ow, err := s.lookupOpenWarnings(ctx, openWarningsQueryForContribution(work))
	if err != nil {
		return OpenWarningsContributionWork{}, nil, nil, nil, err
	}
	return work, local, ow, s.activeTaxonomy(), nil
}

// loadPublicContributionWork reads only public catalog columns from works,
// work_authors/authors, and editions (never user_books, read_runs, copies, or users).
func (s *Store) loadPublicContributionWork(ctx context.Context, workID string) (OpenWarningsContributionWork, error) {
	work := OpenWarningsContributionWork{
		MediaType: "book",
		Creators:  []OpenWarningsCreator{},
	}
	var firstYear *int
	var olWorkKey string
	err := s.db.QueryRowContext(ctx, `
		SELECT title, first_published_year, openlibrary_work_key
		FROM works
		WHERE id = ?
	`, workID).Scan(&work.Title, &firstYear, &olWorkKey)
	if errors.Is(err, sql.ErrNoRows) {
		return work, ErrNotFound
	}
	if err != nil {
		return work, fmt.Errorf("load contribution work: %w", err)
	}
	work.Identifiers.OpenLibraryWork = strings.TrimPrefix(strings.TrimSpace(olWorkKey), "/works/")

	creators, err := s.loadPublicContributionCreators(ctx, workID)
	if err != nil {
		return work, err
	}
	work.Creators = creators

	isbn13s, isbn10s, earliestEditionYear, err := s.loadPublicContributionEditionMeta(ctx, workID)
	if err != nil {
		return work, err
	}
	work.Identifiers.ISBN13 = isbn13s
	work.Identifiers.ISBN10 = isbn10s
	work.ReleaseYear = pickReleaseYear(firstYear, earliestEditionYear)
	return work, nil
}

func (s *Store) loadPublicContributionCreators(ctx context.Context, workID string) ([]OpenWarningsCreator, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT a.name, wa.role
		FROM work_authors wa
		JOIN authors a ON a.id = wa.author_id
		WHERE wa.work_id = ?
		ORDER BY wa.position ASC, a.name ASC
	`, workID)
	if err != nil {
		return nil, fmt.Errorf("load contribution creators: %w", err)
	}
	defer rows.Close()
	creators := make([]OpenWarningsCreator, 0)
	for rows.Next() {
		var name, role string
		if err := rows.Scan(&name, &role); err != nil {
			return nil, err
		}
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		role = strings.TrimSpace(role)
		if role == "" {
			role = "author"
		}
		creators = append(creators, OpenWarningsCreator{Name: name, Role: role})
	}
	return creators, rows.Err()
}

func (s *Store) loadPublicContributionEditionMeta(ctx context.Context, workID string) (isbn13s, isbn10s []string, earliestYear *int, err error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT isbn13, isbn10, published_year
		FROM editions
		WHERE work_id = ?
		ORDER BY created_at ASC
	`, workID)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("load contribution editions: %w", err)
	}
	defer rows.Close()
	seen13 := make(map[string]struct{})
	seen10 := make(map[string]struct{})
	for rows.Next() {
		var e13, e10 string
		var pubYear *int
		if err := rows.Scan(&e13, &e10, &pubYear); err != nil {
			return nil, nil, nil, err
		}
		for _, raw := range []string{e13, e10} {
			i10, i13, ok := NormalizeISBN(raw)
			if !ok {
				continue
			}
			isbn13s = appendSeen(isbn13s, seen13, i13)
			isbn10s = appendSeen(isbn10s, seen10, i10)
		}
		if pubYear != nil && *pubYear > 0 && (earliestYear == nil || *pubYear < *earliestYear) {
			y := *pubYear
			earliestYear = &y
		}
	}
	return isbn13s, isbn10s, earliestYear, rows.Err()
}

func appendSeen(dst []string, seen map[string]struct{}, val string) []string {
	if val == "" {
		return dst
	}
	if _, dup := seen[val]; dup {
		return dst
	}
	seen[val] = struct{}{}
	return append(dst, val)
}

func pickReleaseYear(firstYear, earliestEditionYear *int) *int {
	if firstYear != nil && *firstYear > 0 {
		y := *firstYear
		return &y
	}
	return earliestEditionYear
}

func openWarningsQueryForContribution(work OpenWarningsContributionWork) OpenWarningsQuery {
	author := ""
	if len(work.Creators) > 0 {
		author = work.Creators[0].Name
	}
	var isbn13, isbn10 string
	if len(work.Identifiers.ISBN13) > 0 {
		isbn13 = work.Identifiers.ISBN13[0]
	}
	if len(work.Identifiers.ISBN10) > 0 {
		isbn10 = work.Identifiers.ISBN10[0]
	}
	return OpenWarningsQuery{
		ISBN13:            isbn13,
		ISBN10:            isbn10,
		OpenLibraryWorkID: work.Identifiers.OpenLibraryWork,
		Title:             work.Title,
		Author:            author,
	}
}

func evaluateOpenWarningsEligibility(local []ContentWarning, ow *OpenWarningsResult, tax *taxonomy.Taxonomy, draft *OpenWarningsContributionDraft) []OpenWarningsContributionWarning {
	eligible := make([]OpenWarningsContributionWarning, 0)
	var identical map[datasetWarningKey]struct{}
	for _, cw := range local {
		source := strings.ToLower(strings.TrimSpace(cw.Source))
		if source == ContentWarningOriginOpenWarnings {
			recordContributionExclusion(draft, contributionExcludedDataset)
			continue
		}
		if source != contentWarningSourceManual {
			recordContributionExclusion(draft, contributionExcludedClosedSource)
			continue
		}
		if identical == nil {
			identical = buildDatasetWarningKeys(ow, tax)
		}
		cand, dup := classifyManualWarning(cw, identical, tax)
		if dup {
			recordContributionExclusion(draft, contributionExcludedIdentical)
			continue
		}
		eligible = append(eligible, cand)
	}
	return eligible
}

func recordContributionExclusion(draft *OpenWarningsContributionDraft, reason contributionExclusion) {
	if draft == nil {
		return
	}
	switch reason {
	case contributionExcludedClosedSource:
		draft.ExcludedClosedSourceCount++
	case contributionExcludedDataset:
		draft.ExcludedDatasetCount++
	case contributionExcludedIdentical:
		draft.ExcludedIdenticalCount++
	}
}

func countUnmodifiedDatasetWarnings(local []ContentWarning, ow *OpenWarningsResult, tax *taxonomy.Taxonomy) int {
	if ow == nil {
		return 0
	}
	suppressedIDs, suppressedLabels := buildSuppressionSets(local, nil, tax)
	count := 0
	for _, rw := range ow.Warnings {
		if !isDatasetWarningSuppressed(rw, suppressedIDs, suppressedLabels, tax) {
			count++
		}
	}
	return count
}

func classifyManualWarning(cw ContentWarning, identical map[datasetWarningKey]struct{}, tax *taxonomy.Taxonomy) (OpenWarningsContributionWarning, bool) {
	canonicalID, canonicalLabel, domain, unmapped := resolveCanonicalWarning(cw, tax)
	severity := normalizeContributionSeverity(cw.Severity)
	note := strings.TrimSpace(cw.Note)
	if !unmapped {
		if _, dup := identical[datasetWarningKey{canonicalID, severity, note}]; dup {
			return OpenWarningsContributionWarning{}, true
		}
	}
	return OpenWarningsContributionWarning{
		LocalID:        cw.ID,
		Label:          strings.TrimSpace(cw.Label),
		CanonicalID:    canonicalID,
		CanonicalLabel: canonicalLabel,
		Domain:         domain,
		Severity:       severity,
		Spoiler:        cw.Spoiler,
		Note:           note,
		Unmapped:       unmapped,
	}, false
}

func buildDatasetWarningKeys(ow *OpenWarningsResult, tax *taxonomy.Taxonomy) map[datasetWarningKey]struct{} {
	keys := make(map[datasetWarningKey]struct{})
	if ow == nil {
		return keys
	}
	for _, rw := range ow.Warnings {
		id := canonicalTaxonomyID(rw.WarningID, tax)
		if id == "" {
			continue
		}
		keys[datasetWarningKey{
			canonicalID: id,
			severity:    normalizeContributionSeverity(rw.Severity),
			note:        strings.TrimSpace(rw.Note),
		}] = struct{}{}
	}
	return keys
}

func buildDatasetSubmissionKeys(ow *OpenWarningsResult, tax *taxonomy.Taxonomy) map[datasetSubmissionKey]struct{} {
	keys := make(map[datasetSubmissionKey]struct{})
	if ow == nil {
		return keys
	}
	for _, rw := range ow.Warnings {
		id := canonicalTaxonomyID(rw.WarningID, tax)
		if id == "" {
			continue
		}
		for _, assertion := range rw.Assertions {
			keys[datasetSubmissionKey{datasetWarningKey{id, normalizeContributionSeverity(assertion.Severity), strings.TrimSpace(assertion.Note)}, strings.TrimSpace(assertion.Scope), assertion.Spoiler}] = struct{}{}
		}
		if len(rw.Assertions) == 0 {
			keys[datasetSubmissionKey{datasetWarningKey{id, normalizeContributionSeverity(rw.Severity), strings.TrimSpace(rw.Note)}, "", rw.Spoiler}] = struct{}{}
		}
	}
	return keys
}

func resolveCanonicalWarning(cw ContentWarning, tax *taxonomy.Taxonomy) (canonicalID, canonicalLabel, domain string, unmapped bool) {
	if wid := strings.TrimSpace(cw.WarningID); wid != "" {
		if tw, ok := tax.ByID(wid); ok {
			tw = resolveTaxonomyWarning(tw, tax)
			return tw.ID, tw.Label, tw.DomainLabel, false
		}
		return wid, strings.TrimSpace(cw.Label), cw.Domain, false
	}
	if tw, ok := tax.LookupWarning(cw.Label); ok {
		tw = resolveTaxonomyWarning(tw, tax)
		return tw.ID, tw.Label, tw.DomainLabel, false
	}
	return "", "", cw.Domain, true
}

func resolveTaxonomyWarning(tw taxonomy.Warning, tax *taxonomy.Taxonomy) taxonomy.Warning {
	if tax == nil {
		return tw
	}
	seen := map[string]struct{}{tw.ID: {}}
	for tw.Deprecated && strings.TrimSpace(tw.ReplacedBy) != "" {
		nextID := strings.TrimSpace(tw.ReplacedBy)
		if _, cycle := seen[nextID]; cycle {
			break
		}
		next, ok := tax.ByID(nextID)
		if !ok {
			break
		}
		seen[next.ID] = struct{}{}
		tw = next
	}
	return tw
}

func normalizeContributionSeverity(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

func validateContributionSeverity(raw string) (string, error) {
	severity := normalizeContributionSeverity(raw)
	switch severity {
	case "", "minor", "moderate", "graphic":
		return severity, nil
	default:
		return "", fmt.Errorf("%w: invalid severity %q (expected empty, minor, moderate, or graphic)", ErrInvalidInput, raw)
	}
}
