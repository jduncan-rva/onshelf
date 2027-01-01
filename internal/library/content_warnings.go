package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/openwarnings/taxonomy"
)

const (
	maxContentWarningLabelRunes     = 80
	MaxContentWarningNoteRunes      = 500
	maxContentWarningSourceURLRunes = 2000
	contentWarningSourceManual      = "manual"
)

const contentWarningOrderSQL = `CASE severity
		WHEN 'graphic' THEN 0
		WHEN 'moderate' THEN 1
		WHEN 'minor' THEN 2
		ELSE 3
	END, LOWER(label) ASC, id ASC`

// ContentWarningInput holds the editable fields for creating, updating, or importing a content warning.
type ContentWarningInput struct {
	Label          string `json:"label"`
	Severity       string `json:"severity"`
	Note           string `json:"note"`
	SourceURL      string `json:"source_url"`
	OpenWarningsID string `json:"openwarnings_id,omitempty"`
}

// CanonicalContentWarning is one canonical OpenWarnings vocabulary entry.
type CanonicalContentWarning struct {
	ID          string   `json:"id"`
	Label       string   `json:"label"`
	Domain      string   `json:"domain"`
	DomainID    string   `json:"domain_id"`
	Parent      string   `json:"parent,omitempty"`
	ParentLabel string   `json:"parent_label,omitempty"`
	Aliases     []string `json:"aliases,omitempty"`
	MediaTypes  []string `json:"media_types,omitempty"`
	Deprecated  bool     `json:"deprecated,omitempty"`
	ReplacedBy  string   `json:"replaced_by,omitempty"`
}

// ContentWarningVocabulary pairs the active canonical OpenWarnings vocabulary
// with labels used on works visible to the caller.
type ContentWarningVocabulary struct {
	TaxonomyVersion string                    `json:"taxonomy_version,omitempty"`
	Canonical       []CanonicalContentWarning `json:"canonical"`
	Household       []LabelCount              `json:"household"`
}

func toCanonicalContentWarning(w taxonomy.Warning) CanonicalContentWarning {
	return CanonicalContentWarning{
		ID:          w.ID,
		Label:       w.Label,
		Domain:      w.DomainLabel,
		DomainID:    w.Domain,
		Parent:      w.Parent,
		ParentLabel: w.ParentLabel,
		Aliases:     slices.Clone(w.Aliases),
		MediaTypes:  slices.Clone(w.MediaTypes),
		Deprecated:  w.Deprecated,
		ReplacedBy:  w.ReplacedBy,
	}
}

type normalizedContentWarning struct {
	label           string
	normalizedLabel string
	domain          string
	severity        string
	note            string
	sourceURL       string
	openWarningsID  string
}

func normalizeContentWarningLabel(raw string) string {
	return strings.ToLower(strings.Join(strings.Fields(raw), " "))
}

func normalizeContentWarningInput(in ContentWarningInput, tax *taxonomy.Taxonomy) (normalizedContentWarning, error) {
	label := strings.Join(strings.Fields(in.Label), " ")
	if label == "" {
		return normalizedContentWarning{}, fmt.Errorf("%w: content warning label is required", ErrInvalidInput)
	}
	if utf8.RuneCountInString(label) > maxContentWarningLabelRunes {
		return normalizedContentWarning{}, fmt.Errorf("%w: content warning label must be at most %d characters", ErrInvalidInput, maxContentWarningLabelRunes)
	}
	severity := strings.ToLower(strings.TrimSpace(in.Severity))
	switch severity {
	case "", "minor", "moderate", "graphic":
	default:
		return normalizedContentWarning{}, fmt.Errorf("%w: invalid severity %q (expected empty, minor, moderate, or graphic)", ErrInvalidInput, in.Severity)
	}
	note := strings.TrimSpace(in.Note)
	if utf8.RuneCountInString(note) > MaxContentWarningNoteRunes {
		return normalizedContentWarning{}, fmt.Errorf("%w: content warning note must be at most %d characters", ErrInvalidInput, MaxContentWarningNoteRunes)
	}
	sourceURL := strings.TrimSpace(in.SourceURL)
	if sourceURL != "" {
		if err := validateContentWarningSourceURL(sourceURL); err != nil {
			return normalizedContentWarning{}, err
		}
	}
	openWarningsID := strings.TrimSpace(in.OpenWarningsID)
	domain := tax.LookupDomain(label)
	if domain == "" && openWarningsID != "" {
		if tw, ok := tax.ByID(openWarningsID); ok {
			domain = tw.DomainLabel
		}
	}
	norm := strings.ToLower(label)
	return normalizedContentWarning{
		label:           label,
		normalizedLabel: norm,
		domain:          domain,
		severity:        severity,
		note:            note,
		sourceURL:       sourceURL,
		openWarningsID:  openWarningsID,
	}, nil
}

func validateContentWarningSourceURL(raw string) error {
	if utf8.RuneCountInString(raw) > maxContentWarningSourceURLRunes {
		return fmt.Errorf("%w: source_url must be at most %d characters", ErrInvalidInput, maxContentWarningSourceURLRunes)
	}
	for _, r := range raw {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return fmt.Errorf("%w: source_url must not contain whitespace or control characters", ErrInvalidInput)
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%w: invalid source_url: %v", ErrInvalidInput, err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Hostname() == "" {
		return fmt.Errorf("%w: source_url must be an http or https URL with a host", ErrInvalidInput)
	}
	return nil
}

func isUniqueConstraintErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint")
}

func contentWarningUniqueErr(err error, label, openWarningsID string) error {
	if openWarningsID != "" && strings.Contains(err.Error(), "openwarnings_id") {
		return fmt.Errorf("%w: an override for OpenWarnings warning %q already exists on this work", ErrInvalidInput, openWarningsID)
	}
	return fmt.Errorf("%w: content warning %q already exists on this work", ErrInvalidInput, label)
}

func (s *Store) loadContentWarnings(ctx context.Context, workID string) ([]ContentWarning, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, work_id, openwarnings_id, label, domain, severity, note, source, source_url, created_at, updated_at
		FROM work_content_warnings
		WHERE work_id = ?
		ORDER BY `+contentWarningOrderSQL, workID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ContentWarning, 0)
	for rows.Next() {
		var cw ContentWarning
		if err := rows.Scan(&cw.ID, &cw.WorkID, &cw.WarningID, &cw.Label, &cw.Domain, &cw.Severity, &cw.Note, &cw.Source, &cw.SourceURL, &cw.CreatedAt, &cw.UpdatedAt); err != nil {
			return nil, err
		}
		cw.Origin = ContentWarningOriginLocal
		out = append(out, cw)
	}
	return out, rows.Err()
}

func (s *Store) loadContentWarningDismissals(ctx context.Context, workID string) ([]DismissedContentWarning, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT warning_id, label, created_at
		FROM work_content_warning_dismissals
		WHERE work_id = ?
		ORDER BY created_at DESC, warning_id ASC`, workID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]DismissedContentWarning, 0)
	for rows.Next() {
		var d DismissedContentWarning
		if err := rows.Scan(&d.WarningID, &d.Label, &d.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// loadPersistedWarningSnapshot reads both sides of warning overrides in the caller's transaction.
func loadPersistedWarningSnapshot(ctx context.Context, tx *sql.Tx, userID string) (map[string][]ContentWarning, map[string][]DismissedContentWarning, error) {
	warnings := make(map[string][]ContentWarning)
	dismissals := make(map[string][]DismissedContentWarning)
	err := eachTxRow(ctx, tx, `
  SELECT id, work_id, openwarnings_id, label, domain, severity, note, source, source_url, created_at, updated_at
  FROM work_content_warnings WHERE work_id IN (`+visibleWorkIDs+`)
  ORDER BY work_id, `+contentWarningOrderSQL, visibleArgs(userID), func(rows *sql.Rows) error {
		var cw ContentWarning
		if err := rows.Scan(&cw.ID, &cw.WorkID, &cw.WarningID, &cw.Label, &cw.Domain, &cw.Severity, &cw.Note, &cw.Source, &cw.SourceURL, &cw.CreatedAt, &cw.UpdatedAt); err != nil {
			return err
		}
		cw.Origin = ContentWarningOriginLocal
		warnings[cw.WorkID] = append(warnings[cw.WorkID], cw)
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("load persisted content warnings: %w", err)
	}
	err = eachTxRow(ctx, tx, `
  SELECT work_id, warning_id, label, created_at FROM work_content_warning_dismissals
  WHERE work_id IN (`+visibleWorkIDs+`)
  ORDER BY work_id, created_at DESC, warning_id ASC`, visibleArgs(userID), func(rows *sql.Rows) error {
		var id string
		var d DismissedContentWarning
		if err := rows.Scan(&id, &d.WarningID, &d.Label, &d.CreatedAt); err != nil {
			return err
		}
		dismissals[id] = append(dismissals[id], d)
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("load persisted content warning dismissals: %w", err)
	}
	return warnings, dismissals, nil
}

func clearContentWarningDismissalTx(ctx context.Context, tx *sql.Tx, workID, warningID string) error {
	if warningID == "" {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM work_content_warning_dismissals WHERE work_id = ? AND warning_id = ?`, workID, warningID); err != nil {
		return fmt.Errorf("clear dismissed content warning: %w", err)
	}
	return nil
}

// AddContentWarning attaches a manual content warning to a work visible to userID.
// When OpenWarningsID is set, any matching dismissal on the work is cleared atomically.
func (s *Store) AddContentWarning(ctx context.Context, userID, workID string, in ContentWarningInput) (*ContentWarning, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin add content warning: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := requireVisibleWork(ctx, tx, userID, workID); err != nil {
		return nil, err
	}
	norm, err := normalizeContentWarningInput(in, s.activeTaxonomy())
	if err != nil {
		return nil, err
	}
	now := s.now().UnixMilli()
	cw := ContentWarning{
		ID:        db.NewID(),
		WorkID:    workID,
		WarningID: norm.openWarningsID,
		Label:     norm.label,
		Domain:    norm.domain,
		Severity:  norm.severity,
		Note:      norm.note,
		Source:    contentWarningSourceManual,
		SourceURL: norm.sourceURL,
		Origin:    ContentWarningOriginLocal,
		CreatedAt: now,
		UpdatedAt: now,
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO work_content_warnings (id, work_id, openwarnings_id, label, normalized_label, domain, severity, note, source, source_url, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, cw.ID, cw.WorkID, cw.WarningID, cw.Label, norm.normalizedLabel, cw.Domain, cw.Severity, cw.Note, cw.Source, cw.SourceURL, cw.CreatedAt, cw.UpdatedAt)
	if isUniqueConstraintErr(err) {
		return nil, contentWarningUniqueErr(err, cw.Label, cw.WarningID)
	}
	if err != nil {
		return nil, fmt.Errorf("insert content warning: %w", err)
	}
	if err := clearContentWarningDismissalTx(ctx, tx, cw.WorkID, cw.WarningID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit add content warning: %w", err)
	}
	return &cw, nil
}

// UpdateContentWarning replaces the editable fields of a warning on a work visible to userID
// and marks the warning source as manual. An empty OpenWarningsID preserves the existing link;
// when linked to an OpenWarningsID, any matching dismissal on the work is cleared atomically.
func (s *Store) UpdateContentWarning(ctx context.Context, userID, warningID string, in ContentWarningInput) (*ContentWarning, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin update content warning: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var cw ContentWarning
	err = tx.QueryRowContext(ctx, `
		SELECT cw.id, cw.work_id, cw.openwarnings_id, cw.created_at
		FROM work_content_warnings cw
		JOIN works w ON w.id = cw.work_id
		WHERE cw.id = ? AND `+visibleWork,
		warningID, userID, userID, userID, userID,
	).Scan(&cw.ID, &cw.WorkID, &cw.WarningID, &cw.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("lookup content warning: %w", err)
	}
	effectiveIn := in
	if strings.TrimSpace(effectiveIn.OpenWarningsID) == "" {
		effectiveIn.OpenWarningsID = cw.WarningID
	}
	norm, err := normalizeContentWarningInput(effectiveIn, s.activeTaxonomy())
	if err != nil {
		return nil, err
	}
	now := s.now().UnixMilli()
	cw.WarningID = norm.openWarningsID
	cw.Label = norm.label
	cw.Domain = norm.domain
	cw.Severity = norm.severity
	cw.Note = norm.note
	cw.Source = contentWarningSourceManual
	cw.SourceURL = norm.sourceURL
	cw.Origin = ContentWarningOriginLocal
	cw.UpdatedAt = now

	res, err := tx.ExecContext(ctx, `
		UPDATE work_content_warnings
		SET openwarnings_id = ?, label = ?, normalized_label = ?, domain = ?, severity = ?, note = ?, source = ?, source_url = ?, updated_at = ?
		WHERE id = ?
	`, cw.WarningID, cw.Label, norm.normalizedLabel, cw.Domain, cw.Severity, cw.Note, cw.Source, cw.SourceURL, cw.UpdatedAt, cw.ID)
	if isUniqueConstraintErr(err) {
		return nil, contentWarningUniqueErr(err, cw.Label, cw.WarningID)
	}
	if err != nil {
		return nil, fmt.Errorf("update content warning: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("update content warning rows affected: %w", err)
	}
	if n == 0 {
		return nil, ErrNotFound
	}
	if err := clearContentWarningDismissalTx(ctx, tx, cw.WorkID, cw.WarningID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit update content warning: %w", err)
	}
	return &cw, nil
}

// DeleteContentWarning removes a content warning on a work visible to userID.
// If the row carries a non-empty openwarnings_id, a dismissal is recorded in the same transaction.
func (s *Store) DeleteContentWarning(ctx context.Context, userID, warningID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete content warning: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var workID, label, openWarningsID string
	err = tx.QueryRowContext(ctx, `
		SELECT cw.work_id, cw.label, cw.openwarnings_id
		FROM work_content_warnings cw
		JOIN works w ON w.id = cw.work_id
		WHERE cw.id = ? AND `+visibleWork,
		warningID, userID, userID, userID, userID,
	).Scan(&workID, &label, &openWarningsID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("lookup content warning: %w", err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM work_content_warnings WHERE id = ?`, warningID)
	if err != nil {
		return fmt.Errorf("delete content warning: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete content warning rows affected: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	if wid := strings.TrimSpace(openWarningsID); wid != "" {
		now := s.now().UnixMilli()
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO work_content_warning_dismissals (work_id, warning_id, label, created_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(work_id, warning_id) DO UPDATE SET
				label = CASE WHEN excluded.label != '' THEN excluded.label ELSE work_content_warning_dismissals.label END,
				created_at = excluded.created_at
		`, workID, wid, strings.TrimSpace(label), now); err != nil {
			return fmt.Errorf("record content warning dismissal: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit delete content warning: %w", err)
	}
	return nil
}

// DismissContentWarning idempotently suppresses an OpenWarnings warning ID on a work visible to userID.
func (s *Store) DismissContentWarning(ctx context.Context, userID, workID, warningID, label string) (*DismissedContentWarning, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin dismiss content warning: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := requireVisibleWork(ctx, tx, userID, workID); err != nil {
		return nil, err
	}
	wid := strings.TrimSpace(warningID)
	if wid == "" {
		return nil, fmt.Errorf("%w: warning_id is required", ErrInvalidInput)
	}
	cleanLabel := strings.Join(strings.Fields(label), " ")
	if utf8.RuneCountInString(cleanLabel) > maxContentWarningLabelRunes {
		return nil, fmt.Errorf("%w: content warning label must be at most %d characters", ErrInvalidInput, maxContentWarningLabelRunes)
	}
	if cleanLabel == "" {
		if tw, ok := s.activeTaxonomy().ByID(wid); ok {
			cleanLabel = tw.Label
		}
	}
	now := s.now().UnixMilli()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO work_content_warning_dismissals (work_id, warning_id, label, created_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(work_id, warning_id) DO NOTHING
	`, workID, wid, cleanLabel, now); err != nil {
		return nil, fmt.Errorf("dismiss content warning: %w", err)
	}
	var out DismissedContentWarning
	if err := tx.QueryRowContext(ctx, `
		SELECT warning_id, label, created_at
		FROM work_content_warning_dismissals
		WHERE work_id = ? AND warning_id = ?
	`, workID, wid).Scan(&out.WarningID, &out.Label, &out.CreatedAt); err != nil {
		return nil, fmt.Errorf("load dismissed content warning: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit dismiss content warning: %w", err)
	}
	return &out, nil
}

// RestoreContentWarning removes a local dismissal for an OpenWarnings warning ID on a work visible to userID.
func (s *Store) RestoreContentWarning(ctx context.Context, userID, workID, warningID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin restore content warning: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := requireVisibleWork(ctx, tx, userID, workID); err != nil {
		return err
	}
	wid := strings.TrimSpace(warningID)
	if wid == "" {
		return fmt.Errorf("%w: warning_id is required", ErrInvalidInput)
	}
	res, err := tx.ExecContext(ctx, `
		DELETE FROM work_content_warning_dismissals
		WHERE work_id = ? AND warning_id = ?
	`, workID, wid)
	if err != nil {
		return fmt.Errorf("restore content warning: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit restore content warning: %w", err)
	}
	return nil
}

// ContentWarningVocabulary returns the active canonical OpenWarnings vocabulary
// and counts of warning labels present on works visible to userID.
func (s *Store) ContentWarningVocabulary(ctx context.Context, userID string) (*ContentWarningVocabulary, error) {
	return s.SearchContentWarningVocabulary(ctx, userID, "")
}

// SearchContentWarningVocabulary returns the active canonical OpenWarnings
// vocabulary and caller-visible household warning counts filtered by query.
// A blank query returns all entries. Canonical entries match case-insensitively
// against label, aliases, domain, domain_id, or id; household labels match
// case-insensitively against label.
func (s *Store) SearchContentWarningVocabulary(ctx context.Context, userID, query string) (*ContentWarningVocabulary, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT MIN(cw.label), COUNT(*) AS n
		FROM work_content_warnings cw
		JOIN works w ON w.id = cw.work_id
		WHERE `+visibleWork+`
		GROUP BY cw.normalized_label
		ORDER BY n DESC, LOWER(MIN(cw.label)) ASC
	`, userID, userID, userID, userID)
	if err != nil {
		return nil, fmt.Errorf("list content warning vocabulary: %w", err)
	}
	defer rows.Close()
	normQuery := normalizeContentWarningLabel(query)
	household := make([]LabelCount, 0)
	for rows.Next() {
		var lc LabelCount
		if err := rows.Scan(&lc.Label, &lc.Count); err != nil {
			return nil, err
		}
		if normQuery != "" && !strings.Contains(normalizeContentWarningLabel(lc.Label), normQuery) {
			continue
		}
		household = append(household, lc)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	tax := s.activeTaxonomy()
	warnings := tax.Search(query)
	canonical := make([]CanonicalContentWarning, 0, len(warnings))
	for _, w := range warnings {
		canonical = append(canonical, toCanonicalContentWarning(w))
	}
	return &ContentWarningVocabulary{
		TaxonomyVersion: tax.Version,
		Canonical:       canonical,
		Household:       household,
	}, nil
}

// ImportContentWarnings inserts warnings whose normalized label is not already
// present on workID. Existing rows (manual or previously imported) are never modified.
func (s *Store) ImportContentWarnings(ctx context.Context, userID, workID string, items []ContentWarningInput, source string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin import content warnings: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := requireVisibleWork(ctx, tx, userID, workID); err != nil {
		return err
	}
	src := strings.TrimSpace(source)
	if src == "" {
		return fmt.Errorf("%w: content warning source is required", ErrInvalidInput)
	}
	if len(items) == 0 {
		return nil
	}
	tax := s.activeTaxonomy()
	normalized := make([]normalizedContentWarning, 0, len(items))
	for _, in := range items {
		norm, err := normalizeContentWarningInput(in, tax)
		if err != nil {
			return err
		}
		normalized = append(normalized, norm)
	}

	now := s.now().UnixMilli()
	for _, norm := range normalized {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO work_content_warnings (id, work_id, label, normalized_label, domain, severity, note, source, source_url, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(work_id, normalized_label) DO NOTHING
		`, db.NewID(), workID, norm.label, norm.normalizedLabel, norm.domain, norm.severity, norm.note, src, norm.sourceURL, now, now); err != nil {
			return fmt.Errorf("import content warning %q: %w", norm.label, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit import content warnings: %w", err)
	}
	return nil
}
