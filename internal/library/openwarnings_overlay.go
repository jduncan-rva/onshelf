package library

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jduncan-rva/onshelf/internal/openwarnings/taxonomy"
)

// OpenWarningsQuery identifies a book for read-time lookup against the installed OpenWarnings dataset.
type OpenWarningsQuery struct {
	ISBN13            string
	ISBN10            string
	OpenLibraryWorkID string
	Title             string
	Author            string
}

// OpenWarningsResult is a matched book record returned by an OpenWarningsLookup.
type OpenWarningsResult struct {
	WarningStatus string
	Warnings      []OpenWarningsRolledUpWarning
}

// OpenWarningsRolledUpWarning is a rolled-up dataset warning entry with its per-source assertions.
type OpenWarningsRolledUpWarning struct {
	WarningID     string
	Label         string
	Domain        string
	Severity      string
	Spoiler       bool
	Sources       []string
	SourceLabel   string
	SourceURL     string
	Note          string
	LastUpdatedAt string
	Assertions    []ContentWarningAssertion
}

// OpenWarningsLookup is implemented by an adapter over openwarnings.Service so
// library.Store can overlay dataset warnings without importing internal/openwarnings.
type OpenWarningsLookup interface {
	LookupBook(ctx context.Context, q OpenWarningsQuery) (*OpenWarningsResult, error)
	LookupBooksBatch(ctx context.Context, queries []OpenWarningsQuery) ([]*OpenWarningsResult, error)
}

func (s *Store) lookupOpenWarnings(ctx context.Context, q OpenWarningsQuery) (*OpenWarningsResult, error) {
	lookup := s.activeOpenWarningsLookup()
	if lookup == nil {
		return nil, nil
	}
	res, err := lookup.LookupBook(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("lookup openwarnings: %w", err)
	}
	return res, nil
}

func (s *Store) overlayWorkOpenWarnings(ctx context.Context, d *WorkDetail) error {
	ow, err := s.lookupOpenWarnings(ctx, openWarningsQueryForWork(d))
	if err != nil {
		return err
	}
	tax := s.activeTaxonomy()
	d.OpenWarningsContributionEligible = false
	if len(evaluateOpenWarningsContribution(d.ContentWarnings, ow, tax).eligible) > 0 {
		if fn := s.activeOpenWarningsContributionAvailable(); fn != nil {
			avail, err := fn(ctx)
			if err != nil {
				return fmt.Errorf("check openwarnings contribution availability: %w", err)
			}
			d.OpenWarningsContributionEligible = avail
		}
	}
	d.ContentWarnings, d.ContentWarningStatus = mergeContentWarnings(
		d.ID, d.ContentWarnings, d.DismissedContentWarnings, ow, tax,
	)
	return nil
}

func openWarningsQueryForWork(d *WorkDetail) OpenWarningsQuery {
	var isbn13, isbn10 string
	for _, ed := range d.Editions {
		if isbn13 == "" && ed.ISBN13 != "" {
			isbn13 = ed.ISBN13
		}
		if isbn10 == "" && ed.ISBN10 != "" {
			isbn10 = ed.ISBN10
		}
		if isbn13 != "" && isbn10 != "" {
			break
		}
	}
	return OpenWarningsQuery{
		ISBN13:            isbn13,
		ISBN10:            isbn10,
		OpenLibraryWorkID: d.OpenLibraryWorkKey,
		Title:             d.Title,
		Author:            primaryAuthorName(d.Authors),
	}
}

func openWarningsQueryForCandidate(cand *CandidateBook, fallback OpenWarningsQuery) OpenWarningsQuery {
	if cand == nil {
		return fallback
	}
	author := ""
	if len(cand.Authors) > 0 {
		author = cand.Authors[0]
	}
	q := OpenWarningsQuery{
		ISBN13:            cand.ISBN13,
		ISBN10:            cand.ISBN10,
		OpenLibraryWorkID: cand.OpenLibraryWorkKey,
		Title:             cand.Title,
		Author:            author,
	}
	if q.ISBN13 == "" {
		q.ISBN13 = fallback.ISBN13
	}
	if q.ISBN10 == "" {
		q.ISBN10 = fallback.ISBN10
	}
	return q
}

func openWarningsQueryForOffline(w OfflineWork, olWorkKey string) OpenWarningsQuery {
	return OpenWarningsQuery{
		ISBN13:            w.primaryISBN13,
		ISBN10:            w.primaryISBN10,
		OpenLibraryWorkID: olWorkKey,
		Title:             w.Title,
		Author:            primaryAuthorName(w.Authors),
	}
}

func primaryAuthorName(authors []AuthorRef) string {
	if len(authors) > 0 {
		return authors[0].Name
	}
	return ""
}

func mergeContentWarnings(
	workID string,
	local []ContentWarning,
	dismissals []DismissedContentWarning,
	ow *OpenWarningsResult,
	tax *taxonomy.Taxonomy,
) ([]ContentWarning, string) {
	merged := make([]ContentWarning, 0, len(local))
	suppressedIDs, suppressedLabels := buildSuppressionSets(local, dismissals, tax)
	merged = append(merged, local...)
	if ow != nil {
		for _, rw := range ow.Warnings {
			if isDatasetWarningSuppressed(rw, suppressedIDs, suppressedLabels, tax) {
				continue
			}
			merged = append(merged, datasetWarningToContentWarning(workID, rw, tax))
		}
	}
	sortContentWarnings(merged)
	return merged, deriveContentWarningStatus(merged, ow)
}

func canonicalTaxonomyID(id string, tax *taxonomy.Taxonomy) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	if tw, ok := tax.ByID(id); ok {
		return resolveTaxonomyWarning(tw, tax).ID
	}
	return id
}

func buildSuppressionSets(
	local []ContentWarning,
	dismissals []DismissedContentWarning,
	tax *taxonomy.Taxonomy,
) (ids map[string]struct{}, labels map[string]struct{}) {
	ids = make(map[string]struct{}, len(local)+len(dismissals))
	labels = make(map[string]struct{}, len(local))
	for _, d := range dismissals {
		if id := canonicalTaxonomyID(d.WarningID, tax); id != "" {
			ids[id] = struct{}{}
		}
	}
	for _, cw := range local {
		if id := canonicalTaxonomyID(cw.WarningID, tax); id != "" {
			ids[id] = struct{}{}
		}
		if norm := normalizeContentWarningLabel(cw.Label); norm != "" {
			labels[norm] = struct{}{}
		}
		if tw, ok := tax.LookupWarning(cw.Label); ok {
			if id := resolveTaxonomyWarning(tw, tax).ID; id != "" {
				ids[id] = struct{}{}
			}
		}
	}
	return ids, labels
}

func isDatasetWarningSuppressed(
	rw OpenWarningsRolledUpWarning,
	suppressedIDs map[string]struct{},
	suppressedLabels map[string]struct{},
	tax *taxonomy.Taxonomy,
) bool {
	if id := canonicalTaxonomyID(rw.WarningID, tax); id != "" {
		if _, ok := suppressedIDs[id]; ok {
			return true
		}
	}
	if _, ok := suppressedLabels[normalizeContentWarningLabel(rw.Label)]; ok {
		return true
	}
	if tw, ok := tax.LookupWarning(rw.Label); ok {
		if _, found := suppressedIDs[resolveTaxonomyWarning(tw, tax).ID]; found {
			return true
		}
	}
	return false
}

func datasetWarningToContentWarning(workID string, rw OpenWarningsRolledUpWarning, tax *taxonomy.Taxonomy) ContentWarning {
	domain := rw.Domain
	if tw, ok := tax.ByID(rw.WarningID); ok && tw.DomainLabel != "" {
		domain = tw.DomainLabel
	} else if domainLabel := tax.LookupDomain(rw.Label); domainLabel != "" {
		domain = domainLabel
	}
	source := rw.SourceLabel
	if source == "" && len(rw.Sources) > 0 {
		source = rw.Sources[0]
	}
	if source == "" {
		source = "OpenWarnings"
	}
	var updatedAt int64
	if rw.LastUpdatedAt != "" {
		if t, err := time.Parse(time.RFC3339, rw.LastUpdatedAt); err == nil {
			updatedAt = t.UnixMilli()
		}
	}
	sources := slices.Clone(rw.Sources)
	if sources == nil {
		sources = []string{}
	}
	assertions := slices.Clone(rw.Assertions)
	if assertions == nil {
		assertions = []ContentWarningAssertion{}
	}
	return ContentWarning{
		ID:         "ow:" + rw.WarningID,
		WorkID:     workID,
		WarningID:  rw.WarningID,
		Label:      rw.Label,
		Domain:     domain,
		Severity:   rw.Severity,
		Note:       rw.Note,
		Source:     source,
		SourceURL:  rw.SourceURL,
		Origin:     ContentWarningOriginOpenWarnings,
		Spoiler:    rw.Spoiler,
		Sources:    sources,
		Assertions: assertions,
		CreatedAt:  updatedAt,
		UpdatedAt:  updatedAt,
	}
}

func deriveContentWarningStatus(warnings []ContentWarning, ow *OpenWarningsResult) string {
	if len(warnings) > 0 {
		return ContentWarningStatusHasWarnings
	}
	if ow != nil && ow.WarningStatus == ContentWarningStatusVerifiedNone {
		return ContentWarningStatusVerifiedNone
	}
	return ContentWarningStatusUnreviewed
}

func severityRank(severity string) int {
	switch severity {
	case "graphic":
		return 0
	case "moderate":
		return 1
	case "minor":
		return 2
	default:
		return 3
	}
}

func sortContentWarnings(warnings []ContentWarning) {
	slices.SortFunc(warnings, func(a, b ContentWarning) int {
		if c := cmp.Compare(severityRank(a.Severity), severityRank(b.Severity)); c != 0 {
			return c
		}
		if c := cmp.Compare(strings.ToLower(a.Label), strings.ToLower(b.Label)); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
}

func projectOfflineContentWarnings(warnings []ContentWarning) []OfflineContentWarning {
	out := make([]OfflineContentWarning, len(warnings))
	for i, w := range warnings {
		out[i] = OfflineContentWarning{
			WarningID: w.WarningID,
			Label:     w.Label,
			Domain:    w.Domain,
			Severity:  w.Severity,
			Spoiler:   w.Spoiler,
			Origin:    w.Origin,
		}
	}
	return out
}
