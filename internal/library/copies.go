package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"strings"

	"github.com/jduncan-rva/onshelf/internal/db"
)

// ProviderKindle marks a caller-owned Kindle ebook copy.
const ProviderKindle = "kindle"

type CopyInput struct {
	EditionID  string `json:"edition_id"`
	Format     string `json:"format"`
	Quantity   int    `json:"quantity"`
	LentTo     string `json:"lent_to"`
	Notes      string `json:"notes"`
	AcquiredAt string `json:"acquired_at"`
	Source     string `json:"source"`
	Provider   string `json:"provider"`    // "" or "kindle" (ebook only)
	KindleASIN string `json:"kindle_asin"` // binds a Kindle copy to an ebook edition
}

// CopyUpdate represents a partial manual-copy update. Nil text fields are unchanged.
type CopyUpdate struct {
	EditionID  string  `json:"edition_id"`
	Format     string  `json:"format"`
	Quantity   int     `json:"quantity"`
	LentTo     *string `json:"lent_to"`
	Notes      *string `json:"notes"`
	AcquiredAt *string `json:"acquired_at"`
	Source     string  `json:"source"`
	Provider   *string `json:"provider"`    // "" clears; "kindle" requires a final ebook format
	KindleASIN *string `json:"kindle_asin"` // "" unbinds the edition; otherwise rebinds a Kindle copy
}

// normalizeCopyProvider accepts "" or "kindle" (case-insensitive).
func normalizeCopyProvider(raw string) (string, error) {
	switch p := strings.ToLower(strings.TrimSpace(raw)); p {
	case "", ProviderKindle:
		return p, nil
	default:
		return "", fmt.Errorf("%w: invalid copy provider %q (expected kindle or empty)", ErrInvalidInput, raw)
	}
}

// validateCopyProvider enforces that a Kindle provider only marks caller-owned
// ebook copies and that a Kindle ASIN is only given for a Kindle copy.
func validateCopyProvider(userID, provider, format, kindleASIN string) error {
	if provider == ProviderKindle && userID == "" {
		return fmt.Errorf("%w: kindle copies require an owner", ErrInvalidInput)
	}
	if provider == ProviderKindle && format != "ebook" {
		return fmt.Errorf("%w: provider kindle requires format ebook, got %q", ErrInvalidInput, format)
	}
	if provider != ProviderKindle && strings.TrimSpace(kindleASIN) != "" {
		return fmt.Errorf("%w: kindle_asin requires provider kindle", ErrInvalidInput)
	}
	return nil
}

// kindleEditionTx returns the ebook edition of workID a Kindle copy binds to.
// With an ASIN it reuses the edition carrying it, stamps it on the given
// identifierless ebook edition, or creates a new ebook edition; an ASIN held by
// another work or a non-ebook edition is rejected. Without an ASIN it only
// checks that a given edition is an ebook edition of the work.
func (s *Store) kindleEditionTx(ctx context.Context, tx *sql.Tx, workID, editionID, rawASIN string, now int64) (string, error) {
	editionID = strings.TrimSpace(editionID)
	asin, ok := NormalizeASIN(rawASIN)
	if !ok && strings.TrimSpace(rawASIN) != "" {
		return "", fmt.Errorf("%w: invalid kindle ASIN %q", ErrInvalidInput, rawASIN)
	}
	if asin != "" {
		existing, err := asinEditionTx(ctx, tx, workID, asin)
		if err != nil {
			return "", err
		}
		if existing != "" && editionID != "" && editionID != existing {
			return "", fmt.Errorf("%w: ASIN %s belongs to edition %q, not %q", ErrInvalidInput, asin, existing, editionID)
		}
		if existing != "" {
			return existing, nil
		}
		if editionID == "" {
			return s.insertKindleEditionTx(ctx, tx, workID, asin, now)
		}
	}
	if editionID == "" {
		return "", nil
	}
	return editionID, s.stampKindleEditionTx(ctx, tx, workID, editionID, asin)
}

// stampKindleEditionTx requires editionID to be an ebook edition of workID and,
// when asin is set, writes it onto that identifierless edition.
func (s *Store) stampKindleEditionTx(ctx context.Context, tx *sql.Tx, workID, editionID, asin string) error {
	var edWorkID, format, current string
	err := tx.QueryRowContext(ctx, `SELECT work_id, format, asin FROM editions WHERE id = ?`, editionID).Scan(&edWorkID, &format, &current)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: edition %q not found", ErrInvalidInput, editionID)
	}
	if err != nil {
		return fmt.Errorf("lookup edition: %w", err)
	}
	if edWorkID != workID || format != "ebook" {
		return fmt.Errorf("%w: kindle copies require an ebook edition of this work", ErrInvalidInput)
	}
	if asin == "" {
		return nil
	}
	if current != "" {
		return fmt.Errorf("%w: edition %q already has ASIN %s", ErrInvalidInput, editionID, current)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE editions SET asin = ? WHERE id = ?`, asin, editionID); err != nil {
		return fmt.Errorf("set edition asin: %w", err)
	}
	return s.rebuildFTSTx(ctx, tx, workID)
}

// asinEditionTx returns the edition already carrying asin, or "" when none
// does; an ASIN held by another work or a non-ebook edition is invalid input.
func asinEditionTx(ctx context.Context, tx *sql.Tx, workID, asin string) (string, error) {
	var id, edWorkID, format string
	err := tx.QueryRowContext(ctx, `SELECT id, work_id, format FROM editions WHERE asin = ?`, asin).Scan(&id, &edWorkID, &format)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("lookup asin edition: %w", err)
	}
	if edWorkID != workID {
		return "", fmt.Errorf("%w: ASIN %s already belongs to another work", ErrInvalidInput, asin)
	}
	if format != "ebook" {
		return "", fmt.Errorf("%w: ASIN %s already belongs to a %s edition", ErrInvalidInput, asin, format)
	}
	return id, nil
}

func (s *Store) insertKindleEditionTx(ctx context.Context, tx *sql.Tx, workID, asin string, now int64) (string, error) {
	id := db.NewID()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO editions (id, work_id, asin, format, title, created_at)
		SELECT ?, id, ?, 'ebook', title, ? FROM works WHERE id = ?
	`, id, asin, now, workID); err != nil {
		return "", fmt.Errorf("insert kindle edition: %w", err)
	}
	return id, s.rebuildFTSTx(ctx, tx, workID)
}

func trimmedCopyField(value *string) any {
	if value == nil {
		return nil
	}
	return strings.TrimSpace(*value)
}

func validateEditionTx(ctx context.Context, tx *sql.Tx, workID, editionID string) (sql.NullString, error) {
	editionID = strings.TrimSpace(editionID)
	if editionID == "" {
		return sql.NullString{}, nil
	}
	var edWorkID string
	err := tx.QueryRowContext(ctx, `SELECT work_id FROM editions WHERE id = ?`, editionID).Scan(&edWorkID)
	if errors.Is(err, sql.ErrNoRows) {
		return sql.NullString{}, fmt.Errorf("%w: edition %q not found", ErrInvalidInput, editionID)
	}
	if err != nil {
		return sql.NullString{}, fmt.Errorf("lookup edition: %w", err)
	}
	if edWorkID != workID {
		return sql.NullString{}, fmt.Errorf("%w: edition %q does not belong to work %q", ErrInvalidInput, editionID, workID)
	}
	return sql.NullString{String: editionID, Valid: true}, nil
}

// ownedPrintCopy narrows ownedCopy (alias c, bind the caller ID) to print formats.
const ownedPrintCopy = ownedCopy + ` AND c.format IN ('hardcover', 'paperback')`

// normalizeCopyInput defaults quantity, format (ebook for Kindle, else
// paperback) and source, and validates the provider for a new copy.
func normalizeCopyInput(userID string, in CopyInput) (CopyInput, error) {
	provider, err := normalizeCopyProvider(in.Provider)
	if err != nil {
		return in, err
	}
	in.Provider = provider
	in.Quantity = max(in.Quantity, 1)
	in.Format = NormalizeFormat(in.Format)
	if in.Format == "unknown" && provider == ProviderKindle {
		in.Format = "ebook"
	} else if in.Format == "unknown" {
		in.Format = "paperback"
	}
	if in.Source = strings.TrimSpace(in.Source); in.Source == "" {
		in.Source = "manual"
	}
	return in, validateCopyProvider(userID, provider, in.Format, in.KindleASIN)
}

// insertCopyTx is the manual acquisition seam: adding a hardcover, paperback
// or Kindle copy also puts the owner's missing or none status on TBR in the
// same transaction.
func (s *Store) insertCopyTx(ctx context.Context, tx *sql.Tx, userID, workID string, in CopyInput, now int64) (*Copy, error) {
	in, err := normalizeCopyInput(userID, in)
	if err != nil {
		return nil, err
	}
	if in.Provider == ProviderKindle {
		if in.EditionID, err = s.kindleEditionTx(ctx, tx, workID, in.EditionID, in.KindleASIN, now); err != nil {
			return nil, err
		}
	}
	edNull, err := validateEditionTx(ctx, tx, workID, in.EditionID)
	if err != nil {
		return nil, err
	}
	id := db.NewID()
	_, err = tx.ExecContext(ctx, `
		INSERT INTO copies (id, work_id, edition_id, format, quantity, owner_user_id, lent_to, notes, acquired_at, source, provider, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, id, workID, edNull, in.Format, in.Quantity, userID, strings.TrimSpace(in.LentTo), strings.TrimSpace(in.Notes),
		strings.TrimSpace(in.AcquiredAt), in.Source, in.Provider, now, now)
	if err != nil {
		return nil, fmt.Errorf("insert copy: %w", err)
	}
	if userID != "" && (in.Format == "hardcover" || in.Format == "paperback" || in.Provider == ProviderKindle) {
		if err := s.defaultPrintTBRTx(ctx, tx, userID, workID, now); err != nil {
			return nil, err
		}
	}
	return loadCopyTx(ctx, tx, id)
}

// defaultPrintTBRTx sets a missing or none status to TBR, preserving every
// other personal field and any active status.
func (s *Store) defaultPrintTBRTx(ctx context.Context, tx *sql.Tx, userID, workID string, now int64) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO user_books (user_id, work_id, status, date_added, updated_at)
		VALUES (?, ?, 'tbr', ?, ?)
		ON CONFLICT(user_id, work_id) DO UPDATE SET status = 'tbr', updated_at = excluded.updated_at
		WHERE user_books.status = 'none'
	`, userID, workID, s.now().Format("2006-01-02"), now)
	if err != nil {
		return fmt.Errorf("default print acquisition to tbr: %w", err)
	}
	return nil
}

func (s *Store) AddCopy(ctx context.Context, userID, workID string, in CopyInput) (*Copy, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := requireAttachableWork(ctx, tx, userID, workID); err != nil {
		return nil, err
	}
	c, err := s.insertCopyTx(ctx, tx, userID, workID, in, s.now().UnixMilli())
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return c, nil
}

// EnsureOwnedCopies atomically tops caller-owned copies for workID up to at
// least minQuantity without modifying existing copies.
func (s *Store) EnsureOwnedCopies(ctx context.Context, userID, workID string, minQuantity int, in CopyInput) (*Copy, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback() }()
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM works WHERE id = ?`, workID).Scan(&exists); err != nil {
		return nil, false, err
	}
	if exists == 0 {
		return nil, false, ErrNotFound
	}
	var have int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(quantity), 0) FROM copies c WHERE work_id = ? AND `+ownedCopy, workID, userID).Scan(&have); err != nil {
		return nil, false, err
	}
	if have >= minQuantity {
		return nil, false, nil
	}
	in.Quantity = minQuantity - have
	c, err := s.insertCopyTx(ctx, tx, userID, workID, in, s.now().UnixMilli())
	if err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	return c, true, nil
}

type conflictError string

func (e conflictError) Error() string { return string(e) }
func (e conflictError) Unwrap() error { return ErrConflict }

const errManagedCopyConflict = conflictError("audiobookshelf-managed copies cannot be modified or deleted manually")

func ensureManualCopyTx(ctx context.Context, tx *sql.Tx, userID, copyID string) error {
	var absURL string
	err := tx.QueryRowContext(ctx, `SELECT audiobookshelf_url FROM copies c WHERE id = ? AND `+ownedCopy, copyID, userID).Scan(&absURL)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if absURL != "" {
		return errManagedCopyConflict
	}
	return nil
}

func loadCopyTx(ctx context.Context, tx *sql.Tx, copyID string) (*Copy, error) {
	var c Copy
	err := scanCopy(tx.QueryRowContext(ctx, `SELECT `+copyColumns+` FROM copies c WHERE c.id = ?`, copyID), &c)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load copy: %w", err)
	}
	return &c, nil
}

// copyUpdateEditionTx resolves the edition binding after an update: a given
// kindle_asin rebinds (or "" unbinds) a Kindle copy, and a copy that stays or
// becomes Kindle keeps its edition only when it is an ebook edition of its
// work; a stale non-ebook edition is unbound.
func (s *Store) copyUpdateEditionTx(ctx context.Context, tx *sql.Tx, cur *Copy, provider string, kindleASIN *string, now int64) (sql.NullString, error) {
	editionID := cur.EditionID
	switch {
	case kindleASIN != nil && strings.TrimSpace(*kindleASIN) == "":
		editionID = ""
	case kindleASIN != nil:
		var err error
		if editionID, err = s.kindleEditionTx(ctx, tx, cur.WorkID, "", *kindleASIN, now); err != nil {
			return sql.NullString{}, err
		}
	case provider == ProviderKindle && editionID != "":
		var ebook bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM editions WHERE id = ? AND work_id = ? AND format = 'ebook')`,
			editionID, cur.WorkID).Scan(&ebook)
		if err != nil {
			return sql.NullString{}, fmt.Errorf("lookup copy edition: %w", err)
		}
		if !ebook {
			editionID = ""
		}
	}
	return sql.NullString{String: editionID, Valid: editionID != ""}, nil
}

// updatedCopyKind returns the validated format and provider after applying in to cur.
func updatedCopyKind(userID string, cur *Copy, in CopyUpdate) (format, provider string, err error) {
	format, provider = cur.Format, cur.Provider
	if strings.TrimSpace(in.Format) != "" {
		format = NormalizeFormat(in.Format)
	}
	if format == "unknown" {
		return "", "", fmt.Errorf("%w: unknown copy format", ErrInvalidInput)
	}
	if in.Provider != nil {
		if provider, err = normalizeCopyProvider(*in.Provider); err != nil {
			return "", "", err
		}
	}
	asin := ""
	if in.KindleASIN != nil {
		asin = *in.KindleASIN
	}
	return format, provider, validateCopyProvider(userID, provider, format, asin)
}

func (s *Store) UpdateCopy(ctx context.Context, userID, copyID string, in CopyUpdate) (*Copy, error) {
	updatedAt := s.now().UnixMilli()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := ensureManualCopyTx(ctx, tx, userID, copyID); err != nil {
		return nil, err
	}
	cur, err := loadCopyTx(ctx, tx, copyID)
	if err != nil {
		return nil, err
	}
	format, provider, err := updatedCopyKind(userID, cur, in)
	if err != nil {
		return nil, err
	}
	edNull, err := s.copyUpdateEditionTx(ctx, tx, cur, provider, in.KindleASIN, updatedAt)
	if err != nil {
		return nil, err
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE copies
		SET format = ?,
			provider = ?,
			edition_id = ?,
			quantity = CASE WHEN ? > 0 THEN ? ELSE quantity END,
			lent_to = COALESCE(?, lent_to),
			notes = COALESCE(?, notes),
			acquired_at = COALESCE(?, acquired_at),
			updated_at = ?
		WHERE id = ? AND audiobookshelf_url = ''
	`, format, provider, edNull, in.Quantity, in.Quantity, trimmedCopyField(in.LentTo), trimmedCopyField(in.Notes), trimmedCopyField(in.AcquiredAt), updatedAt, copyID)
	if err != nil {
		return nil, fmt.Errorf("update copy: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		if err == nil {
			err = ErrNotFound
		}
		return nil, err
	}
	c, err := loadCopyTx(ctx, tx, copyID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return c, nil
}

func (s *Store) DeleteCopy(ctx context.Context, userID, copyID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := ensureManualCopyTx(ctx, tx, userID, copyID); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM copies WHERE id = ? AND audiobookshelf_url = ''`, copyID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}
