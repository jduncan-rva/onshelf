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

func insertCopyTx(ctx context.Context, tx *sql.Tx, userID, workID string, in CopyInput, now int64) (*Copy, error) {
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
	editionID := strings.TrimSpace(in.EditionID)
	var edNull sql.NullString
	if editionID != "" {
		var edWorkID string
		err := tx.QueryRowContext(ctx, `SELECT work_id FROM editions WHERE id = ?`, editionID).Scan(&edWorkID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: edition %q not found", ErrInvalidInput, editionID)
		}
		if err != nil {
			return nil, fmt.Errorf("lookup edition: %w", err)
		}
		if edWorkID != workID {
			return nil, fmt.Errorf("%w: edition %q does not belong to work %q", ErrInvalidInput, editionID, workID)
		}
		edNull = sql.NullString{String: editionID, Valid: true}
	}
	c := &Copy{
		ID:          db.NewID(),
		WorkID:      workID,
		EditionID:   editionID,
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
	_, err := tx.ExecContext(ctx, `
		INSERT INTO copies (id, work_id, edition_id, format, quantity, owner_user_id, lent_to, notes, acquired_at, source, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, c.ID, c.WorkID, edNull, c.Format, c.Quantity, c.OwnerUserID, c.LentTo, c.Notes, c.AcquiredAt, c.Source, now, now)
	if err != nil {
		return nil, fmt.Errorf("insert copy: %w", err)
	}
	return c, nil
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
	c, err := insertCopyTx(ctx, tx, userID, workID, in, s.now().UnixMilli())
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return c, nil
}

// EnsureHouseholdCopies atomically tops household copies for workID up to at
// least minQuantity without modifying existing copies.
func (s *Store) EnsureHouseholdCopies(ctx context.Context, userID, workID string, minQuantity int, in CopyInput) (*Copy, bool, error) {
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
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(quantity), 0) FROM copies WHERE work_id = ?`, workID).Scan(&have); err != nil {
		return nil, false, err
	}
	if have >= minQuantity {
		return nil, false, nil
	}
	in.Quantity = minQuantity - have
	c, err := insertCopyTx(ctx, tx, userID, workID, in, s.now().UnixMilli())
	if err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	return c, true, nil
}

func (s *Store) UpdateCopy(ctx context.Context, copyID string, in CopyInput) (*Copy, error) {
	var c Copy
	var edNull, ownerNull sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT id, work_id, edition_id, format, quantity, owner_user_id, lent_to, notes, acquired_at, source, created_at, updated_at
		FROM copies WHERE id = ?
	`, copyID).Scan(&c.ID, &c.WorkID, &edNull, &c.Format, &c.Quantity, &ownerNull, &c.LentTo, &c.Notes, &c.AcquiredAt, &c.Source, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if in.Format != "" {
		c.Format = NormalizeFormat(in.Format)
	}
	if in.Quantity > 0 {
		c.Quantity = in.Quantity
	}
	c.LentTo = strings.TrimSpace(in.LentTo)
	c.Notes = strings.TrimSpace(in.Notes)
	c.AcquiredAt = strings.TrimSpace(in.AcquiredAt)
	c.UpdatedAt = s.now().UnixMilli()
	if ownerNull.Valid {
		c.OwnerUserID = ownerNull.String
	}
	if edNull.Valid {
		c.EditionID = edNull.String
	}
	_, err = s.db.ExecContext(ctx, `
		UPDATE copies SET format = ?, quantity = ?, lent_to = ?, notes = ?, acquired_at = ?, updated_at = ?
		WHERE id = ?
	`, c.Format, c.Quantity, c.LentTo, c.Notes, c.AcquiredAt, c.UpdatedAt, c.ID)
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (s *Store) DeleteCopy(ctx context.Context, copyID string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM copies WHERE id = ?`, copyID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
