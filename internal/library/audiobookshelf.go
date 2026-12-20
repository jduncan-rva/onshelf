package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/jduncan-rva/onshelf/internal/db"
	"strings"
)

type AudiobookRunInput struct {
	Title, Author, ISBN, ASIN, SourceKey, StartedAt, FinishedAt, Status string
	DurationSeconds                                                     *int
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
	err = tx.QueryRowContext(ctx, `SELECT work_id, id, edition_id, status FROM read_runs
		WHERE user_id = ? AND source = 'audiobookshelf' AND source_key = ?`,
		userID, in.SourceKey).Scan(&workID, &runID, &editionID, &previousStatus)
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
	status := "reading"
	if in.Status == "finished" {
		status = "read"
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO user_books (user_id, work_id, status, date_added, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(user_id, work_id) DO UPDATE SET
			status = CASE WHEN user_books.status = 'read' THEN 'read' ELSE excluded.status END,
			updated_at = excluded.updated_at
	`, userID, workID, status, now.Format("2006-01-02"), now.UnixMilli())
	if err != nil {
		return fmt.Errorf("upsert audiobook reader status: %w", err)
	}
	if previousStatus != in.Status {
		if err := syncUpNext(ctx, tx, userID, workID, in.Status); err != nil {
			return err
		}
	}
	return tx.Commit()
}
