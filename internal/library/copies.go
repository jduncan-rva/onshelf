package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/jduncan-rva/onshelf/internal/db"
	"strings"
)

type CopyInput struct {
	EditionID  string `json:"edition_id"`
	Format     string `json:"format"`
	Quantity   int    `json:"quantity"`
	LentTo     string `json:"lent_to"`
	Notes      string `json:"notes"`
	AcquiredAt string `json:"acquired_at"`
	Source     string `json:"source"`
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

// insertCopyTx is the manual acquisition seam: adding a hardcover or paperback
// also puts the owner's missing or none status on TBR in the same transaction.
func (s *Store) insertCopyTx(ctx context.Context, tx *sql.Tx, userID, workID string, in CopyInput, now int64) (*Copy, error) {
	qty := in.Quantity
	if qty <= 0 {
		qty = 1
	}
	format := NormalizeFormat(in.Format)
	if format == "unknown" || format == "" {
		format = "paperback"
	}
	source := strings.TrimSpace(in.Source)
	if source == "" {
		source = "manual"
	}
	edNull, err := validateEditionTx(ctx, tx, workID, in.EditionID)
	if err != nil {
		return nil, err
	}
	c := &Copy{
		ID:          db.NewID(),
		WorkID:      workID,
		EditionID:   edNull.String,
		Format:      format,
		Quantity:    qty,
		OwnerUserID: userID,
		LentTo:      strings.TrimSpace(in.LentTo),
		Notes:       strings.TrimSpace(in.Notes),
		AcquiredAt:  strings.TrimSpace(in.AcquiredAt),
		Source:      source,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO copies (id, work_id, edition_id, format, quantity, owner_user_id, lent_to, notes, acquired_at, source, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, c.ID, c.WorkID, edNull, c.Format, c.Quantity, c.OwnerUserID, c.LentTo, c.Notes, c.AcquiredAt, c.Source, now, now)
	if err != nil {
		return nil, fmt.Errorf("insert copy: %w", err)
	}
	if userID != "" && (format == "hardcover" || format == "paperback") {
		if err := s.defaultPrintTBRTx(ctx, tx, userID, workID, now); err != nil {
			return nil, err
		}
	}
	return c, nil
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
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM works WHERE id = ?`, workID).Scan(&exists); err != nil {
		return nil, err
	}
	if exists == 0 {
		return nil, ErrNotFound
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

func (s *Store) UpdateCopy(ctx context.Context, userID, copyID string, in CopyUpdate) (*Copy, error) {
	var format string
	if strings.TrimSpace(in.Format) != "" {
		format = NormalizeFormat(in.Format)
	}
	updatedAt := s.now().UnixMilli()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := ensureManualCopyTx(ctx, tx, userID, copyID); err != nil {
		return nil, err
	}
	if format == "unknown" {
		return nil, fmt.Errorf("%w: unknown copy format", ErrInvalidInput)
	}
	var c Copy
	var edNull, ownerNull sql.NullString
	err = tx.QueryRowContext(ctx, `
		UPDATE copies
		SET format = COALESCE(NULLIF(?, ''), format),
			quantity = CASE WHEN ? > 0 THEN ? ELSE quantity END,
			lent_to = COALESCE(?, lent_to),
			notes = COALESCE(?, notes),
			acquired_at = COALESCE(?, acquired_at),
			updated_at = ?
		WHERE id = ? AND audiobookshelf_url = ''
		RETURNING id, work_id, edition_id, format, quantity, owner_user_id, lent_to, notes, acquired_at, source, audiobookshelf_url, created_at, updated_at
	`, format, in.Quantity, in.Quantity, trimmedCopyField(in.LentTo), trimmedCopyField(in.Notes), trimmedCopyField(in.AcquiredAt), updatedAt, copyID).
		Scan(&c.ID, &c.WorkID, &edNull, &c.Format, &c.Quantity, &ownerNull, &c.LentTo, &c.Notes, &c.AcquiredAt, &c.Source, &c.AudiobookshelfURL, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if ownerNull.Valid {
		c.OwnerUserID = ownerNull.String
	}
	if edNull.Valid {
		c.EditionID = edNull.String
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &c, nil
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
