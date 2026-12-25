package openwarnings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// LookupQuery identifies a book for read-time lookup against the installed OpenWarnings dataset.
type LookupQuery struct {
	ISBN13            string
	ISBN10            string
	OpenLibraryWorkID string
	Title             string
	Author            string
}

// LookupResult is a matched book record from the OpenWarnings dataset.
type LookupResult struct {
	WorkID        string            `json:"work_id"`
	MatchedBy     string            `json:"matched_by"`
	WarningStatus string            `json:"warning_status"`
	Warnings      []RolledUpWarning `json:"warnings"`
}

// RolledUpWarning is a rolled-up warning entry for a work with its per-source assertions.
type RolledUpWarning struct {
	WarningID     string      `json:"warning_id"`
	Label         string      `json:"label"`
	Domain        string      `json:"domain"`
	Severity      string      `json:"severity,omitempty"`
	Spoiler       bool        `json:"spoiler,omitempty"`
	Sources       []string    `json:"sources"`
	SourceLabel   string      `json:"source_label,omitempty"`
	SourceURL     string      `json:"source_url,omitempty"`
	Note          string      `json:"note,omitempty"`
	LastUpdatedAt string      `json:"last_updated_at,omitempty"`
	Assertions    []Assertion `json:"assertions"`
}

// Assertion is one source-attributed warning assertion for a work and warning ID.
type Assertion struct {
	SourceID        string `json:"source_id"`
	SourceLabel     string `json:"source_label"`
	Severity        string `json:"severity,omitempty"`
	Spoiler         bool   `json:"spoiler,omitempty"`
	Scope           string `json:"scope,omitempty"`
	SourceURL       string `json:"source_url,omitempty"`
	SourceRev       string `json:"source_rev,omitempty"`
	SourceUpdatedAt string `json:"source_updated_at,omitempty"`
	IngestedAt      string `json:"ingested_at,omitempty"`
	Note            string `json:"note,omitempty"`
}

const (
	matchIdentifierSQL = `
		SELECT w.id, w.warning_status
		FROM work_identifiers wi
		JOIN works w ON w.id = wi.work_id
		WHERE wi.namespace = ? AND wi.value = ? AND w.media_type = 'book'
		ORDER BY w.id ASC
		LIMIT 1`

	matchKeySQL = `
		SELECT id, warning_status
		FROM works
		WHERE media_type = 'book' AND match_key = ?
		ORDER BY id ASC
		LIMIT 1`

	loadWarningsSQL = `
		SELECT ww.warning_id,
		       COALESCE(NULLIF(t.label, ''), ww.warning_id) AS label,
		       COALESCE(t.domain, '') AS domain,
		       ww.severity,
		       ww.spoiler,
		       ww.sources_json,
		       ww.last_updated_at
		FROM work_warnings ww
		LEFT JOIN taxonomy t ON t.id = ww.warning_id
		LEFT JOIN domains d ON d.id = t.domain
		WHERE ww.work_id = ?
		ORDER BY CASE ww.severity
		    WHEN 'graphic' THEN 3
		    WHEN 'moderate' THEN 2
		    WHEN 'minor' THEN 1
		    ELSE 0
		END DESC, label COLLATE NOCASE ASC, ww.warning_id ASC`

	loadAssertionsSQL = `
		SELECT warning_id, source_id, severity, spoiler, scope,
		       source_url, source_rev, source_updated_at, ingested_at, note
		FROM work_assertions
		WHERE work_id = ?
		ORDER BY source_updated_at DESC, source_id ASC`
)

// NormalizeOpenLibraryWorkID strips whitespace and any leading "/works/" prefix.
func NormalizeOpenLibraryWorkID(raw string) string {
	return strings.TrimPrefix(strings.TrimSpace(raw), "/works/")
}

// MatchKey produces the OpenWarnings book match key ("<title>::<primary_creator>"),
// preserving Unicode letters and digits and stripping a single leading English article from title.
func MatchKey(title, primaryAuthor string) string {
	return normalizeMatchTitle(title) + "::" + normalizeMatchText(primaryAuthor)
}

func normalizeMatchText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsSpace(r) {
			b.WriteRune(r)
		} else {
			b.WriteByte(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func normalizeMatchTitle(title string) string {
	t := normalizeMatchText(title)
	for _, prefix := range []string{"the ", "an ", "a "} {
		if strings.HasPrefix(t, prefix) && len(t) > len(prefix) {
			return strings.TrimSpace(t[len(prefix):])
		}
	}
	return t
}

func normalizeISBN(raw string) string {
	s := strings.ReplaceAll(strings.TrimSpace(raw), "-", "")
	s = strings.ReplaceAll(s, " ", "")
	return strings.ToUpper(s)
}

func normalizeSeverity(raw string) string {
	if raw == "unknown" {
		return ""
	}
	return raw
}

func mapSourceLabel(sourceID string) string {
	switch sourceID {
	case "btw":
		return "BookTriggerWarnings"
	case "community":
		return "OpenWarnings Community"
	default:
		return sourceID
	}
}

// LookupBook queries the installed read-only OpenWarnings dataset using the 4-step book cascade:
// isbn13 -> isbn10 -> openlibrary_work -> (media_type='book', match_key).
// It returns (nil, nil) when no dataset is installed or no book matches.
func (s *Service) LookupBook(ctx context.Context, q LookupQuery) (*LookupResult, error) {
	var res *LookupResult
	err := s.WithReadDB(ctx, func(conn *sql.DB) error {
		var err error
		res, err = lookupBook(ctx, conn, q)
		return err
	})
	if errors.Is(err, ErrNotInstalled) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return res, nil
}

// LookupBooksBatch looks up multiple books under a single read lock so concurrent dataset swaps
// never split a batch across release versions. The returned slice is index-aligned with queries
// (nil marks a miss). Empty input or ErrNotInstalled returns (nil, nil).
func (s *Service) LookupBooksBatch(ctx context.Context, queries []LookupQuery) ([]*LookupResult, error) {
	if len(queries) == 0 {
		return nil, nil
	}
	results := make([]*LookupResult, len(queries))
	err := s.WithReadDB(ctx, func(conn *sql.DB) error {
		for i, q := range queries {
			if err := ctx.Err(); err != nil {
				return err
			}
			res, err := lookupBook(ctx, conn, q)
			if err != nil {
				return err
			}
			results[i] = res
		}
		return nil
	})
	if errors.Is(err, ErrNotInstalled) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return results, nil
}

func lookupBook(ctx context.Context, conn *sql.DB, q LookupQuery) (*LookupResult, error) {
	workID, status, matchedBy, err := matchBook(ctx, conn, q)
	if err != nil || workID == "" {
		return nil, err
	}
	warnings, err := loadRolledUpWarnings(ctx, conn, workID)
	if err != nil {
		return nil, err
	}
	return &LookupResult{
		WorkID:        workID,
		MatchedBy:     matchedBy,
		WarningStatus: status,
		Warnings:      warnings,
	}, nil
}

func matchBook(ctx context.Context, conn *sql.DB, q LookupQuery) (workID, status, matchedBy string, err error) {
	steps := []struct {
		namespace string
		value     string
	}{
		{namespace: "isbn13", value: normalizeISBN(q.ISBN13)},
		{namespace: "isbn10", value: normalizeISBN(q.ISBN10)},
		{namespace: "openlibrary_work", value: NormalizeOpenLibraryWorkID(q.OpenLibraryWorkID)},
	}
	for _, step := range steps {
		if step.value == "" {
			continue
		}
		workID, status, err = queryWork(ctx, conn, matchIdentifierSQL, step.namespace, step.value)
		if err != nil || workID != "" {
			return workID, status, step.namespace, err
		}
	}
	normTitle := normalizeMatchTitle(q.Title)
	if normTitle == "" {
		return "", "", "", nil
	}
	key := normTitle + "::" + normalizeMatchText(q.Author)
	workID, status, err = queryWork(ctx, conn, matchKeySQL, key)
	if err != nil || workID == "" {
		return "", "", "", err
	}
	return workID, status, "match_key", nil
}

func queryWork(ctx context.Context, conn *sql.DB, query string, args ...any) (workID, status string, err error) {
	err = conn.QueryRowContext(ctx, query, args...).Scan(&workID, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("openwarnings: match work: %w", err)
	}
	return workID, status, nil
}

func loadRolledUpWarnings(ctx context.Context, conn *sql.DB, workID string) ([]RolledUpWarning, error) {
	warnings, err := queryWarnings(ctx, conn, workID)
	if err != nil {
		return nil, err
	}
	if len(warnings) == 0 {
		return warnings, nil
	}
	byWarning, err := queryAssertions(ctx, conn, workID)
	if err != nil {
		return nil, err
	}
	for i := range warnings {
		assertions := byWarning[warnings[i].WarningID]
		if len(assertions) == 0 {
			warnings[i].Assertions = []Assertion{}
			continue
		}
		warnings[i].Assertions = assertions
		warnings[i].SourceLabel = assertions[0].SourceLabel
		warnings[i].SourceURL = assertions[0].SourceURL
		warnings[i].Note = assertions[0].Note
	}
	return warnings, nil
}

func queryWarnings(ctx context.Context, conn *sql.DB, workID string) ([]RolledUpWarning, error) {
	rows, err := conn.QueryContext(ctx, loadWarningsSQL, workID)
	if err != nil {
		return nil, fmt.Errorf("openwarnings: query warnings for %s: %w", workID, err)
	}
	defer rows.Close()

	warnings := make([]RolledUpWarning, 0)
	for rows.Next() {
		var w RolledUpWarning
		var spoiler int
		var sourcesJSON string
		if err := rows.Scan(&w.WarningID, &w.Label, &w.Domain, &w.Severity, &spoiler, &sourcesJSON, &w.LastUpdatedAt); err != nil {
			return nil, fmt.Errorf("openwarnings: scan warning for %s: %w", workID, err)
		}
		w.Severity = normalizeSeverity(w.Severity)
		w.Spoiler = spoiler != 0
		sources, err := decodeSources(sourcesJSON)
		if err != nil {
			return nil, fmt.Errorf("openwarnings: decode sources for %s/%s: %w", workID, w.WarningID, err)
		}
		w.Sources = sources
		warnings = append(warnings, w)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("openwarnings: iterate warnings for %s: %w", workID, err)
	}
	return warnings, nil
}

func decodeSources(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return []string{}, nil
	}
	var sources []string
	if err := json.Unmarshal([]byte(raw), &sources); err != nil {
		return nil, err
	}
	if sources == nil {
		return []string{}, nil
	}
	return sources, nil
}

func queryAssertions(ctx context.Context, conn *sql.DB, workID string) (map[string][]Assertion, error) {
	rows, err := conn.QueryContext(ctx, loadAssertionsSQL, workID)
	if err != nil {
		return nil, fmt.Errorf("openwarnings: query assertions for %s: %w", workID, err)
	}
	defer rows.Close()

	byWarning := make(map[string][]Assertion)
	for rows.Next() {
		var warningID string
		var a Assertion
		var spoiler int
		if err := rows.Scan(&warningID, &a.SourceID, &a.Severity, &spoiler, &a.Scope,
			&a.SourceURL, &a.SourceRev, &a.SourceUpdatedAt, &a.IngestedAt, &a.Note); err != nil {
			return nil, fmt.Errorf("openwarnings: scan assertion for %s: %w", workID, err)
		}
		a.SourceLabel = mapSourceLabel(a.SourceID)
		a.Severity = normalizeSeverity(a.Severity)
		a.Spoiler = spoiler != 0
		byWarning[warningID] = append(byWarning[warningID], a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("openwarnings: iterate assertions for %s: %w", workID, err)
	}
	return byWarning, nil
}
