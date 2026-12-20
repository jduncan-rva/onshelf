package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
)

func (s *Store) GetUpNext(ctx context.Context, userID string) ([]WorkSummary, int, error) {
	return s.listWorks(ctx, userID, ListFilter{Filter: "up_next", Limit: -1})
}

func (s *Store) AddToUpNext(ctx context.Context, userID, workID string, position *int) error {
	if strings.TrimSpace(workID) == "" || (position != nil && *position < 1) {
		return fmt.Errorf("%w: work_id and positive position required", ErrInvalidInput)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := requireVisibleWork(ctx, tx, userID, workID); err != nil {
		return err
	}
	ids, err := queueIDs(ctx, tx, userID)
	if err != nil {
		return err
	}
	idx := slices.Index(ids, workID)
	if idx >= 0 && position == nil {
		return tx.Commit()
	}
	if idx < 0 {
		if _, err := tx.ExecContext(ctx, `INSERT INTO user_up_next(user_id,work_id,position,added_at) VALUES (?,?,?,?)`, userID, workID, len(ids)+1, s.now().UnixMilli()); err != nil {
			return err
		}
	} else {
		ids = slices.Delete(ids, idx, idx+1)
	}
	pos := len(ids)
	if position != nil {
		pos = min(pos, *position-1)
	}
	ids = slices.Insert(ids, pos, workID)
	if err := renumberQueue(ctx, tx, userID, ids); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) RemoveFromUpNext(ctx context.Context, userID, workID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := removeQueuedWork(ctx, tx, userID, workID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ReorderUpNext(ctx context.Context, userID string, workIDs []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ids, err := queueIDs(ctx, tx, userID)
	if err != nil {
		return err
	}
	sorted := slices.Clone(workIDs)
	slices.Sort(sorted)
	slices.Sort(ids)
	if workIDs == nil || !slices.Equal(ids, sorted) {
		return fmt.Errorf("%w: work_ids must contain every queued work exactly once", ErrInvalidInput)
	}
	if err := renumberQueue(ctx, tx, userID, workIDs); err != nil {
		return err
	}
	return tx.Commit()
}

func queueIDs(ctx context.Context, tx *sql.Tx, userID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT work_id FROM user_up_next WHERE user_id = ? ORDER BY position`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Move existing positions out of the target range before assigning 1..N.
func renumberQueue(ctx context.Context, tx *sql.Tx, userID string, ids []string) error {
	var maxPos int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(position),0) FROM user_up_next WHERE user_id = ?`, userID).Scan(&maxPos); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE user_up_next SET position = position + ? WHERE user_id = ?`, maxPos, userID); err != nil {
		return err
	}
	for i, id := range ids {
		if _, err := tx.ExecContext(ctx, `UPDATE user_up_next SET position = ? WHERE user_id = ? AND work_id = ?`, i+1, userID, id); err != nil {
			return err
		}
	}
	return nil
}

func compactQueue(ctx context.Context, tx *sql.Tx, userID string) error {
	ids, err := queueIDs(ctx, tx, userID)
	if err != nil {
		return err
	}
	return renumberQueue(ctx, tx, userID, ids)
}

func removeQueuedWork(ctx context.Context, tx *sql.Tx, userID, workID string) error {
	res, err := tx.ExecContext(ctx, `DELETE FROM user_up_next WHERE user_id = ? AND work_id = ?`, userID, workID)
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
	return compactQueue(ctx, tx, userID)
}

func syncUpNext(ctx context.Context, tx *sql.Tx, userID, workID, status string) error {
	switch status {
	case "reading", "read", "finished", "dnf":
		err := removeQueuedWork(ctx, tx, userID, workID)
		if !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return nil
}

func syncUserStateQueue(ctx context.Context, tx *sql.Tx, userID, workID string, status *string) error {
	if status == nil {
		return nil
	}
	return syncUpNext(ctx, tx, userID, workID, *status)
}

func finishWorkDeletion(ctx context.Context, tx *sql.Tx, userID, workID string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM works_fts WHERE work_id = ?`, workID); err != nil {
		return err
	}
	return compactQueue(ctx, tx, userID)
}

func (s *Store) syncWorkQueueTx(ctx context.Context, tx *sql.Tx, userID, workID string, status *string) error {
	if err := syncUserStateQueue(ctx, tx, userID, workID, status); err != nil {
		return err
	}
	return s.rebuildFTSTx(ctx, tx, workID)
}

func (s *Store) insertReadRun(ctx context.Context, r *ReadRun, edNull sql.NullString) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `
 INSERT INTO read_runs (id, user_id, work_id, edition_id, format, status, started_at, finished_at, pages_read, duration_seconds, source, source_key, created_at)
 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
 `, r.ID, r.UserID, r.WorkID, edNull, r.Format, r.Status, r.StartedAt, r.FinishedAt, nullableInt(r.PagesRead), nullableInt(r.DurationSeconds), r.Source, r.SourceKey, r.CreatedAt)
	if err != nil {
		return err
	}
	if r.Source == "manual" && (r.Status == "finished" || r.Status == "reading") {
		status := r.Status
		if status == "finished" {
			status = "read"
		}
		if _, err := s.upsertUserStateTx(ctx, tx, r.UserID, r.WorkID, UserStateInput{Status: &status}); err != nil {
			return err
		}
	} else if err := syncUpNext(ctx, tx, r.UserID, r.WorkID, r.Status); err != nil {
		return err
	}
	return tx.Commit()
}

func saveReadRun(ctx context.Context, tx *sql.Tx, r *ReadRun, previousStatus string) error {
	_, err := tx.ExecContext(ctx, `
 UPDATE read_runs SET format = ?, status = ?, started_at = ?, finished_at = ?, pages_read = ?, duration_seconds = ?
 WHERE id = ? AND user_id = ?
 `, r.Format, r.Status, r.StartedAt, r.FinishedAt, nullableInt(r.PagesRead), nullableInt(r.DurationSeconds), r.ID, r.UserID)
	if err != nil {
		return err
	}
	if previousStatus != r.Status {
		if err := syncUpNext(ctx, tx, r.UserID, r.WorkID, r.Status); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func nullableInt(value *int) sql.NullInt64 {
	if value == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: int64(*value), Valid: true}
}
