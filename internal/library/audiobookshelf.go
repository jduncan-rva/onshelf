package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jduncan-rva/onshelf/internal/db"
)

// AudiobookSeriesInput describes a single series membership reported by Audiobookshelf.
type AudiobookSeriesInput struct {
	Name          string
	Position      *float64
	PositionLabel string
}

type AudiobookRunInput struct {
	Title, Author, ISBN, ASIN, SourceKey, StartedAt, FinishedAt, Status string
	DurationSeconds                                                     *int
	Series                                                              []AudiobookSeriesInput
}

type AudiobookRunSnapshot struct {
	Status          string
	StartedAt       string
	FinishedAt      string
	DurationSeconds *int
}

func (s *Store) ListAudiobookRunSnapshots(ctx context.Context, userID string) (map[string]AudiobookRunSnapshot, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT source_key, status, started_at, finished_at, duration_seconds
		FROM read_runs
		WHERE user_id = ? AND source = 'audiobookshelf' AND source_key != ''
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("list audiobook run snapshots: %w", err)
	}
	out := make(map[string]AudiobookRunSnapshot)
	for rows.Next() {
		var key string
		var snap AudiobookRunSnapshot
		var dur sql.NullInt64
		if err := rows.Scan(&key, &snap.Status, &snap.StartedAt, &snap.FinishedAt, &dur); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan audiobook run snapshot: %w", err)
		}
		if dur.Valid {
			v := int(dur.Int64)
			snap.DurationSeconds = &v
		}
		out[key] = snap
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate audiobook run snapshots: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close audiobook run snapshots: %w", err)
	}
	return out, nil
}

// audiobookRunLookupSQL repeats the idx_read_runs_source_key predicate so SQLite can use the partial unique index.
const audiobookRunLookupSQL = `SELECT work_id, id, edition_id, status FROM read_runs
		WHERE user_id = ? AND source = 'audiobookshelf' AND source_key = ? AND source_key != ''`

func (s *Store) UpdateAudiobookRunProgress(ctx context.Context, userID string, in AudiobookRunInput) (bool, error) {
	if strings.TrimSpace(in.SourceKey) == "" {
		return false, fmt.Errorf("%w: source key is required", ErrInvalidInput)
	}
	if in.Status != "reading" && in.Status != "finished" {
		return false, fmt.Errorf("%w: invalid audiobook status", ErrInvalidInput)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	var workID, runID, previousStatus string
	var editionID sql.NullString
	err = tx.QueryRowContext(ctx, audiobookRunLookupSQL, userID, in.SourceKey).Scan(&workID, &runID, &editionID, &previousStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("lookup audiobook run: %w", err)
	}
	_, err = tx.ExecContext(ctx, `
		UPDATE read_runs
		SET status = ?, started_at = ?, finished_at = ?, duration_seconds = ?
		WHERE id = ? AND user_id = ?
	`, in.Status, in.StartedAt, in.FinishedAt, in.DurationSeconds, runID, userID)
	if err != nil {
		return false, fmt.Errorf("update audiobook run: %w", err)
	}
	if err := syncAudiobookReaderStateTx(ctx, tx, userID, workID, previousStatus, in.Status, s.now().UTC()); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) UpsertAudiobookRun(ctx context.Context, userID string, in AudiobookRunInput) error {
	if strings.TrimSpace(in.SourceKey) == "" || strings.TrimSpace(in.Title) == "" {
		return fmt.Errorf("%w: source key and title are required", ErrInvalidInput)
	}
	if in.Status != "reading" && in.Status != "finished" {
		return fmt.Errorf("%w: invalid audiobook status", ErrInvalidInput)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	now := s.now().UTC()
	var workID, runID, previousStatus string
	var editionID sql.NullString
	err = tx.QueryRowContext(ctx, audiobookRunLookupSQL, userID, in.SourceKey).Scan(&workID, &runID, &editionID, &previousStatus)
	if errors.Is(err, sql.ErrNoRows) {
		var ed string
		workID, ed, _, err = s.matchOrCreateWorkTx(ctx, tx, CreateWorkInput{
			Title: in.Title, Authors: []string{in.Author}, ISBN: in.ISBN, ASIN: in.ASIN, Format: "audiobook",
		}, "pending", now.UnixMilli())
		editionID = sql.NullString{String: ed, Valid: ed != ""}
		runID = db.NewID()
	}
	if err != nil {
		return fmt.Errorf("match audiobook: %w", err)
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO read_runs (id, user_id, work_id, edition_id, format, status, started_at, finished_at, duration_seconds, source, source_key, created_at)
		VALUES (?, ?, ?, ?, 'audiobook', ?, ?, ?, ?, 'audiobookshelf', ?, ?)
		ON CONFLICT(user_id, source, source_key) WHERE source_key != '' DO UPDATE SET
			status = excluded.status, started_at = excluded.started_at, finished_at = excluded.finished_at,
			duration_seconds = excluded.duration_seconds
	`, runID, userID, workID, editionID, in.Status, in.StartedAt, in.FinishedAt, in.DurationSeconds, in.SourceKey, now.UnixMilli())
	if err != nil {
		return fmt.Errorf("upsert audiobook run: %w", err)
	}
	if err := syncAudiobookReaderStateTx(ctx, tx, userID, workID, previousStatus, in.Status, now); err != nil {
		return err
	}
	if _, err := s.backfillWorkSeriesTx(ctx, tx, workID, in.Series, now.UnixMilli()); err != nil {
		return err
	}
	return tx.Commit()
}

func syncAudiobookReaderStateTx(ctx context.Context, tx *sql.Tx, userID, workID, previousStatus, nextStatus string, now time.Time) error {
	status := "reading"
	if nextStatus == "finished" {
		status = "read"
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO user_books (user_id, work_id, status, date_added, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(user_id, work_id) DO UPDATE SET
			status = CASE WHEN user_books.status = 'read' THEN 'read' ELSE excluded.status END,
			updated_at = excluded.updated_at
	`, userID, workID, status, now.Format("2006-01-02"), now.UnixMilli())
	if err != nil {
		return fmt.Errorf("upsert audiobook reader status: %w", err)
	}
	if previousStatus != nextStatus {
		if err := syncUpNext(ctx, tx, userID, workID, nextStatus); err != nil {
			return err
		}
	}
	return nil
}
