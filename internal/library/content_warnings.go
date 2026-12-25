package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jduncan-rva/onshelf/internal/db"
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
	Label     string `json:"label"`
	Severity  string `json:"severity"`
	Note      string `json:"note"`
	SourceURL string `json:"source_url"`
}

// CanonicalContentWarning is one curated starter vocabulary entry.
type CanonicalContentWarning struct {
	Label  string `json:"label"`
	Domain string `json:"domain"`
}

// ContentWarningVocabulary pairs the curated starter labels with labels used on works visible to the caller.
type ContentWarningVocabulary struct {
	Canonical []CanonicalContentWarning `json:"canonical"`
	Household []LabelCount              `json:"household"`
}

var canonicalContentWarnings = []CanonicalContentWarning{
	// Animals
	{Label: "Animal abuse", Domain: "Animals"},
	{Label: "Animal death", Domain: "Animals"},
	{Label: "Animal cruelty", Domain: "Animals"},

	// Violence & Gore
	{Label: "Violence", Domain: "Violence & Gore"},
	{Label: "Graphic violence", Domain: "Violence & Gore"},
	{Label: "Gore", Domain: "Violence & Gore"},
	{Label: "Blood", Domain: "Violence & Gore"},
	{Label: "Murder", Domain: "Violence & Gore"},
	{Label: "Torture", Domain: "Violence & Gore"},
	{Label: "Gun violence", Domain: "Violence & Gore"},
	{Label: "Police brutality", Domain: "Violence & Gore"},
	{Label: "Kidnapping", Domain: "Violence & Gore"},
	{Label: "Death penalty", Domain: "Violence & Gore"},

	// Sexual Violence
	{Label: "Sexual assault", Domain: "Sexual Violence"},
	{Label: "Rape", Domain: "Sexual Violence"},
	{Label: "Sexual violence", Domain: "Sexual Violence"},
	{Label: "Sexual harassment", Domain: "Sexual Violence"},
	{Label: "Incest", Domain: "Sexual Violence"},
	{Label: "Pedophilia", Domain: "Sexual Violence"},

	// Abuse & Relationships
	{Label: "Physical abuse", Domain: "Abuse & Relationships"},
	{Label: "Emotional abuse", Domain: "Abuse & Relationships"},
	{Label: "Domestic abuse", Domain: "Abuse & Relationships"},
	{Label: "Child abuse", Domain: "Abuse & Relationships"},
	{Label: "Sexual abuse", Domain: "Abuse & Relationships"},
	{Label: "Gaslighting", Domain: "Abuse & Relationships"},
	{Label: "Toxic relationship", Domain: "Abuse & Relationships"},
	{Label: "Infidelity", Domain: "Abuse & Relationships"},
	{Label: "Stalking", Domain: "Abuse & Relationships"},
	{Label: "Bullying", Domain: "Abuse & Relationships"},
	{Label: "Neglect", Domain: "Abuse & Relationships"},

	// Mental Health & Suicide
	{Label: "Suicide", Domain: "Mental Health & Suicide"},
	{Label: "Suicidal ideation", Domain: "Mental Health & Suicide"},
	{Label: "Self-harm", Domain: "Mental Health & Suicide"},
	{Label: "Eating disorder", Domain: "Mental Health & Suicide"},
	{Label: "Depression", Domain: "Mental Health & Suicide"},
	{Label: "Anxiety", Domain: "Mental Health & Suicide"},
	{Label: "Panic attack", Domain: "Mental Health & Suicide"},
	{Label: "PTSD", Domain: "Mental Health & Suicide"},
	{Label: "Psychosis", Domain: "Mental Health & Suicide"},
	{Label: "Mental illness", Domain: "Mental Health & Suicide"},
	{Label: "Confinement", Domain: "Mental Health & Suicide"},

	// Death & Grief
	{Label: "Death", Domain: "Death & Grief"},
	{Label: "Death of a parent", Domain: "Death & Grief"},
	{Label: "Death of a child", Domain: "Death & Grief"},
	{Label: "Death of a loved one", Domain: "Death & Grief"},
	{Label: "Grief", Domain: "Death & Grief"},
	{Label: "Terminal illness", Domain: "Death & Grief"},
	{Label: "Funeral", Domain: "Death & Grief"},

	// Substance Use
	{Label: "Alcohol", Domain: "Substance Use"},
	{Label: "Alcoholism", Domain: "Substance Use"},
	{Label: "Drug use", Domain: "Substance Use"},
	{Label: "Drug abuse", Domain: "Substance Use"},
	{Label: "Addiction", Domain: "Substance Use"},
	{Label: "Overdose", Domain: "Substance Use"},
	{Label: "Smoking", Domain: "Substance Use"},

	// Medical & Bodily Harm
	{Label: "Medical content", Domain: "Medical & Bodily Harm"},
	{Label: "Hospitalization", Domain: "Medical & Bodily Harm"},
	{Label: "Chronic illness", Domain: "Medical & Bodily Harm"},
	{Label: "Cancer", Domain: "Medical & Bodily Harm"},
	{Label: "Injury", Domain: "Medical & Bodily Harm"},
	{Label: "Vomiting", Domain: "Medical & Bodily Harm"},
	{Label: "Cannibalism", Domain: "Medical & Bodily Harm"},
	{Label: "Dementia", Domain: "Medical & Bodily Harm"},
	{Label: "Body horror", Domain: "Medical & Bodily Harm"},

	// Pregnancy & Childbirth
	{Label: "Pregnancy", Domain: "Pregnancy & Childbirth"},
	{Label: "Childbirth", Domain: "Pregnancy & Childbirth"},
	{Label: "Miscarriage", Domain: "Pregnancy & Childbirth"},
	{Label: "Stillbirth", Domain: "Pregnancy & Childbirth"},
	{Label: "Abortion", Domain: "Pregnancy & Childbirth"},
	{Label: "Infertility", Domain: "Pregnancy & Childbirth"},
	{Label: "Postpartum depression", Domain: "Pregnancy & Childbirth"},

	// Discrimination
	{Label: "Racism", Domain: "Discrimination"},
	{Label: "Sexism", Domain: "Discrimination"},
	{Label: "Misogyny", Domain: "Discrimination"},
	{Label: "Homophobia", Domain: "Discrimination"},
	{Label: "Transphobia", Domain: "Discrimination"},
	{Label: "Ableism", Domain: "Discrimination"},
	{Label: "Antisemitism", Domain: "Discrimination"},
	{Label: "Islamophobia", Domain: "Discrimination"},
	{Label: "Classism", Domain: "Discrimination"},
	{Label: "Hate crime", Domain: "Discrimination"},
	{Label: "Slurs", Domain: "Discrimination"},
	{Label: "Religious bigotry", Domain: "Discrimination"},

	// War & Genocide
	{Label: "War", Domain: "War & Genocide"},
	{Label: "Genocide", Domain: "War & Genocide"},
	{Label: "Slavery", Domain: "War & Genocide"},
	{Label: "Colonialism", Domain: "War & Genocide"},
	{Label: "Terrorism", Domain: "War & Genocide"},
	{Label: "Refugees", Domain: "War & Genocide"},
	{Label: "Famine", Domain: "War & Genocide"},

	// Disasters & Phobias
	{Label: "Natural disaster", Domain: "Disasters & Phobias"},
	{Label: "Fire", Domain: "Disasters & Phobias"},
	{Label: "Drowning", Domain: "Disasters & Phobias"},
	{Label: "Car accident", Domain: "Disasters & Phobias"},
	{Label: "Plane crash", Domain: "Disasters & Phobias"},
	{Label: "Spiders", Domain: "Disasters & Phobias"},
	{Label: "Snakes", Domain: "Disasters & Phobias"},
	{Label: "Insects", Domain: "Disasters & Phobias"},
	{Label: "Claustrophobia", Domain: "Disasters & Phobias"},
	{Label: "Heights", Domain: "Disasters & Phobias"},
}

var contentWarningDomainByNorm = func() map[string]string {
	m := make(map[string]string, len(canonicalContentWarnings))
	for _, entry := range canonicalContentWarnings {
		m[normalizeContentWarningLabel(entry.Label)] = entry.Domain
	}
	return m
}()

type normalizedContentWarning struct {
	label           string
	normalizedLabel string
	domain          string
	severity        string
	note            string
	sourceURL       string
}

func normalizeContentWarningLabel(raw string) string {
	return strings.ToLower(strings.Join(strings.Fields(raw), " "))
}

func normalizeContentWarningInput(in ContentWarningInput) (normalizedContentWarning, error) {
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
	norm := strings.ToLower(label)
	return normalizedContentWarning{
		label:           label,
		normalizedLabel: norm,
		domain:          contentWarningDomainByNorm[norm],
		severity:        severity,
		note:            note,
		sourceURL:       sourceURL,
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

func (s *Store) loadContentWarnings(ctx context.Context, workID string) ([]ContentWarning, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, work_id, label, domain, severity, note, source, source_url, created_at, updated_at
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
		if err := rows.Scan(&cw.ID, &cw.WorkID, &cw.Label, &cw.Domain, &cw.Severity, &cw.Note, &cw.Source, &cw.SourceURL, &cw.CreatedAt, &cw.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, cw)
	}
	return out, rows.Err()
}

// AddContentWarning attaches a manual content warning to a work visible to userID.
func (s *Store) AddContentWarning(ctx context.Context, userID, workID string, in ContentWarningInput) (*ContentWarning, error) {
	if err := requireVisibleWork(ctx, s.db, userID, workID); err != nil {
		return nil, err
	}
	norm, err := normalizeContentWarningInput(in)
	if err != nil {
		return nil, err
	}
	now := s.now().UnixMilli()
	cw := ContentWarning{
		ID:        db.NewID(),
		WorkID:    workID,
		Label:     norm.label,
		Domain:    norm.domain,
		Severity:  norm.severity,
		Note:      norm.note,
		Source:    contentWarningSourceManual,
		SourceURL: norm.sourceURL,
		CreatedAt: now,
		UpdatedAt: now,
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO work_content_warnings (id, work_id, label, normalized_label, domain, severity, note, source, source_url, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, cw.ID, cw.WorkID, cw.Label, norm.normalizedLabel, cw.Domain, cw.Severity, cw.Note, cw.Source, cw.SourceURL, cw.CreatedAt, cw.UpdatedAt)
	if isUniqueConstraintErr(err) {
		return nil, fmt.Errorf("%w: content warning %q already exists on this work", ErrInvalidInput, cw.Label)
	}
	if err != nil {
		return nil, fmt.Errorf("insert content warning: %w", err)
	}
	return &cw, nil
}

// UpdateContentWarning replaces the editable fields of a warning on a work visible to userID
// and marks the warning source as manual.
func (s *Store) UpdateContentWarning(ctx context.Context, userID, warningID string, in ContentWarningInput) (*ContentWarning, error) {
	var cw ContentWarning
	err := s.db.QueryRowContext(ctx, `
		SELECT cw.id, cw.work_id, cw.created_at
		FROM work_content_warnings cw
		JOIN works w ON w.id = cw.work_id
		WHERE cw.id = ? AND `+visibleWork,
		warningID, userID, userID, userID, userID,
	).Scan(&cw.ID, &cw.WorkID, &cw.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("lookup content warning: %w", err)
	}
	norm, err := normalizeContentWarningInput(in)
	if err != nil {
		return nil, err
	}
	now := s.now().UnixMilli()
	cw.Label = norm.label
	cw.Domain = norm.domain
	cw.Severity = norm.severity
	cw.Note = norm.note
	cw.Source = contentWarningSourceManual
	cw.SourceURL = norm.sourceURL
	cw.UpdatedAt = now

	_, err = s.db.ExecContext(ctx, `
		UPDATE work_content_warnings
		SET label = ?, normalized_label = ?, domain = ?, severity = ?, note = ?, source = ?, source_url = ?, updated_at = ?
		WHERE id = ?
	`, cw.Label, norm.normalizedLabel, cw.Domain, cw.Severity, cw.Note, cw.Source, cw.SourceURL, cw.UpdatedAt, cw.ID)
	if isUniqueConstraintErr(err) {
		return nil, fmt.Errorf("%w: content warning %q already exists on this work", ErrInvalidInput, cw.Label)
	}
	if err != nil {
		return nil, fmt.Errorf("update content warning: %w", err)
	}
	return &cw, nil
}

// DeleteContentWarning removes a content warning on a work visible to userID.
func (s *Store) DeleteContentWarning(ctx context.Context, userID, warningID string) error {
	res, err := s.db.ExecContext(ctx, `
		DELETE FROM work_content_warnings
		WHERE id = ?
		  AND EXISTS (SELECT 1 FROM works w WHERE w.id = work_content_warnings.work_id AND `+visibleWork+`)
	`, warningID, userID, userID, userID, userID)
	if err != nil {
		return fmt.Errorf("delete content warning: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ContentWarningVocabulary returns the curated starter vocabulary and counts of
// warning labels present on works visible to userID.
func (s *Store) ContentWarningVocabulary(ctx context.Context, userID string) (*ContentWarningVocabulary, error) {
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
	household := make([]LabelCount, 0)
	for rows.Next() {
		var lc LabelCount
		if err := rows.Scan(&lc.Label, &lc.Count); err != nil {
			return nil, err
		}
		household = append(household, lc)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	canonical := make([]CanonicalContentWarning, len(canonicalContentWarnings))
	copy(canonical, canonicalContentWarnings)
	return &ContentWarningVocabulary{
		Canonical: canonical,
		Household: household,
	}, nil
}

// ImportContentWarnings inserts warnings whose normalized label is not already
// present on workID. Existing rows (manual or previously imported) are never modified.
func (s *Store) ImportContentWarnings(ctx context.Context, userID, workID string, items []ContentWarningInput, source string) error {
	if err := requireVisibleWork(ctx, s.db, userID, workID); err != nil {
		return err
	}
	src := strings.TrimSpace(source)
	if src == "" {
		return fmt.Errorf("%w: content warning source is required", ErrInvalidInput)
	}
	if len(items) == 0 {
		return nil
	}
	normalized := make([]normalizedContentWarning, 0, len(items))
	for _, in := range items {
		norm, err := normalizeContentWarningInput(in)
		if err != nil {
			return err
		}
		normalized = append(normalized, norm)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin import content warnings: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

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
