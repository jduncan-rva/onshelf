package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// ConfirmedCopy is one caller-confirmed print copy row for LeaveTBR.
type ConfirmedCopy struct {
	ID       string `json:"id"`
	Format   string `json:"format"`
	Quantity int    `json:"quantity"`
}

const (
	errLeaveTBRStatus = conflictError("work is no longer on your TBR")
	errLeaveTBRCopies = conflictError("your hardcover/paperback copies changed; reload and confirm again")
)

// LeaveTBR atomically takes the caller's TBR work off TBR: it deletes exactly
// the confirmed caller-owned manual hardcover/paperback copies and clears the
// status to none. Digital, Audiobookshelf-managed, ownerless and other users'
// copies are never touched. When nothing personal remains (no caller-owned
// copies, runs, rating, reflection, impression, overflow or tags) the empty
// personal row and the caller's Up Next entry are removed too. A non-TBR status
// or a confirmed set differing from current print inventory is a conflict with
// no mutation. Returns whether the work remains visible in the caller's Shelf.
func (s *Store) LeaveTBR(ctx context.Context, userID, workID string, confirmed []ConfirmedCopy) (bool, error) {
	if confirmed == nil {
		return false, fmt.Errorf("%w: copies array is required (empty when no print copies)", ErrInvalidInput)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.leaveTBRTx(ctx, tx, userID, workID, confirmed); err != nil {
		return false, err
	}
	visible := true
	if err := requireVisibleWork(ctx, tx, userID, workID); errors.Is(err, ErrNotFound) {
		visible = false
	} else if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return visible, nil
}

// leaveTBRTx validates and applies LeaveTBR inside tx.
func (s *Store) leaveTBRTx(ctx context.Context, tx *sql.Tx, userID, workID string, confirmed []ConfirmedCopy) error {
	if err := requireVisibleWork(ctx, tx, userID, workID); err != nil {
		return err
	}
	var status string
	err := tx.QueryRowContext(ctx, `SELECT status FROM user_books WHERE user_id = ? AND work_id = ?`, userID, workID).Scan(&status)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("load status: %w", err)
	}
	if status != "tbr" {
		return errLeaveTBRStatus
	}
	if err := matchConfirmedPrintTx(ctx, tx, userID, workID, confirmed); err != nil {
		return err
	}
	now := s.now().UnixMilli()
	if _, err := tx.ExecContext(ctx, `DELETE FROM copies WHERE work_id = ? AND owner_user_id = ? AND audiobookshelf_url = '' AND format IN ('hardcover', 'paperback')`, workID, userID); err != nil {
		return fmt.Errorf("delete print copies: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE user_books SET status = 'none', updated_at = ? WHERE user_id = ? AND work_id = ?`, now, userID, workID); err != nil {
		return fmt.Errorf("clear tbr: %w", err)
	}
	return removeEmptyEntryTx(ctx, tx, userID, workID)
}

// removeEmptyEntryTx deletes the caller's personal row when nothing personal
// remains, then removes the work from the caller's queue and compacts it.
func removeEmptyEntryTx(ctx context.Context, tx *sql.Tx, userID, workID string) error {
	res, err := tx.ExecContext(ctx, `
		DELETE FROM user_books AS ub
		WHERE ub.user_id = ? AND ub.work_id = ? AND ub.rating IS NULL AND ub.reflection = ''
			AND ub.impression_json IS NULL AND ub.impression_overflow_json IS NULL AND json_array_length(ub.tags_json) = 0
			AND NOT EXISTS (SELECT 1 FROM read_runs rr WHERE rr.user_id = ub.user_id AND rr.work_id = ub.work_id)
			AND NOT EXISTS (SELECT 1 FROM copies c WHERE c.work_id = ub.work_id AND `+ownedCopy+`)`, userID, workID, userID)
	if err != nil {
		return fmt.Errorf("remove empty personal entry: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM user_up_next WHERE user_id = ? AND work_id = ?`, userID, workID); err != nil {
		return fmt.Errorf("remove up next entry: %w", err)
	}
	return compactQueue(ctx, tx, userID)
}

// matchConfirmedPrintTx requires confirmed to list exactly the caller's
// current manual print copies with unchanged format and quantity.
func matchConfirmedPrintTx(ctx context.Context, tx *sql.Tx, userID, workID string, confirmed []ConfirmedCopy) error {
	want := make(map[string]ConfirmedCopy, len(confirmed))
	for _, c := range confirmed {
		c.ID = strings.TrimSpace(c.ID)
		if c.ID == "" {
			return fmt.Errorf("%w: confirmed copy id is required", ErrInvalidInput)
		}
		if _, dup := want[c.ID]; dup {
			return fmt.Errorf("%w: duplicate confirmed copy %q", ErrInvalidInput, c.ID)
		}
		want[c.ID] = c
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, format, quantity FROM copies WHERE work_id = ? AND owner_user_id = ? AND audiobookshelf_url = '' AND format IN ('hardcover', 'paperback')`, workID, userID)
	if err != nil {
		return fmt.Errorf("load print copies: %w", err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var c ConfirmedCopy
		if err := rows.Scan(&c.ID, &c.Format, &c.Quantity); err != nil {
			return err
		}
		if want[c.ID] != c {
			return errLeaveTBRCopies
		}
		n++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if n != len(want) {
		return errLeaveTBRCopies
	}
	return nil
}
