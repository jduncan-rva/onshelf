package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/db"
)

// Extraction statuses recorded per (user, work).
const (
	ExtractionPending   = "pending"
	ExtractionSucceeded = "succeeded"
	ExtractionFailed    = "failed"
	ExtractionSkipped   = "skipped"
)

// ImpressionExtraction is the caller's redacted LLM extraction state for one book.
type ImpressionExtraction struct {
	Status    string `json:"status"`
	Error     string `json:"error"`
	UpdatedAt int64  `json:"updated_at"`
}

// ExtractionJob is one pending extraction with only the personal inputs the
// LLM may see. It deliberately carries no title, author, or description.
type ExtractionJob struct {
	UserID     string
	WorkID     string
	JobID      string
	Status     string
	Rating     *float64
	Format     string
	Genres     []string
	Reflection string
}

// ImpressionMoods and ImpressionFacets expose the canonical vocabularies for prompt schemas.
func ImpressionMoods() []string  { return slices.Clone(canonicalMoods) }
func ImpressionFacets() []string { return slices.Clone(canonicalFacets) }

// ExtractionDisabledError is the redacted status error recorded while the household LLM is disabled.
const ExtractionDisabledError = "household LLM extraction is disabled"

// syncImpressionExtractionTx runs inside every user-state write. A reflection
// change to a non-empty value with an unlocked impression queues a fresh job
// (or records a disabled failure, still eligible for backfill). A manual
// impression or any other reflection change drops the job so a stale result
// can never apply. Unchanged reflections leave the job untouched.
func syncImpressionExtractionTx(ctx context.Context, tx *sql.Tx, cur *UserBook, prevReflection string, manualImpression bool, now int64) error {
	if !manualImpression && cur.Reflection == prevReflection {
		return loadExtraction(ctx, tx, cur)
	}
	if manualImpression || strings.TrimSpace(cur.Reflection) == "" || cur.ImpressionLocked {
		if _, err := tx.ExecContext(ctx, `DELETE FROM impression_extractions WHERE user_id = ? AND work_id = ?`, cur.UserID, cur.WorkID); err != nil {
			return fmt.Errorf("drop impression extraction: %w", err)
		}
		cur.ImpressionExtraction = nil
		return nil
	}
	enabled, err := llmEnabledTx(ctx, tx)
	if err != nil {
		return err
	}
	status, msg := ExtractionPending, ""
	if !enabled {
		status, msg = ExtractionFailed, ExtractionDisabledError
	}
	if err := putExtractionTx(ctx, tx, cur.UserID, cur.WorkID, status, msg, now); err != nil {
		return err
	}
	return loadExtraction(ctx, tx, cur)
}

func llmEnabledTx(ctx context.Context, tx *sql.Tx) (bool, error) {
	var enabled bool
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT enabled FROM household_llm_settings WHERE id = 1), 0)`).Scan(&enabled); err != nil {
		return false, fmt.Errorf("read llm enabled: %w", err)
	}
	return enabled, nil
}

// putExtractionTx (re)creates the job with a never-reused job_id.
func putExtractionTx(ctx context.Context, tx *sql.Tx, userID, workID, status, msg string, now int64) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO impression_extractions (user_id, work_id, status, error, job_id, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id, work_id) DO UPDATE SET
			status = excluded.status, error = excluded.error, job_id = excluded.job_id, updated_at = excluded.updated_at
	`, userID, workID, status, msg, db.NewID(), now)
	if err != nil {
		return fmt.Errorf("queue impression extraction: %w", err)
	}
	return nil
}

type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func loadExtraction(ctx context.Context, q queryRower, b *UserBook) error {
	var e ImpressionExtraction
	err := q.QueryRowContext(ctx, `SELECT status, error, updated_at FROM impression_extractions WHERE user_id = ? AND work_id = ?`, b.UserID, b.WorkID).
		Scan(&e.Status, &e.Error, &e.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		b.ImpressionExtraction = nil
		return nil
	}
	if err != nil {
		return fmt.Errorf("load impression extraction: %w", err)
	}
	b.ImpressionExtraction = &e
	return nil
}

// RequestImpressionExtraction re-extracts one of the caller's books: it clears
// the impression lock and queues a job. The caller must check the LLM is enabled.
func (s *Store) RequestImpressionExtraction(ctx context.Context, userID, workID string) (*UserBook, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var reflection string
	err = tx.QueryRowContext(ctx, `SELECT reflection FROM user_books WHERE user_id = ? AND work_id = ?`, userID, workID).Scan(&reflection)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(reflection) == "" {
		return nil, fmt.Errorf("%w: add a reflection before extracting an impression", ErrInvalidInput)
	}
	now := s.now().UnixMilli()
	if _, err := tx.ExecContext(ctx, `UPDATE user_books SET impression_locked = 0, updated_at = ? WHERE user_id = ? AND work_id = ?`, now, userID, workID); err != nil {
		return nil, fmt.Errorf("unlock impression: %w", err)
	}
	if err := putExtractionTx(ctx, tx, userID, workID, ExtractionPending, "", now); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	b, err := s.loadUserBook(ctx, userID, workID)
	return &b, err
}

// BackfillImpressionExtractions queues the caller's non-empty, unlocked
// reflections that have no impression and no pending job; it returns how many were queued.
func (s *Store) BackfillImpressionExtractions(ctx context.Context, userID string) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `
		SELECT b.work_id FROM user_books b
		LEFT JOIN impression_extractions e ON e.user_id = b.user_id AND e.work_id = b.work_id
		WHERE b.user_id = ? AND trim(b.reflection, char(9,10,11,12,13,32)) <> '' AND b.impression_locked = 0
		  AND b.impression_json IS NULL AND COALESCE(e.status, '') <> 'pending'
	`, userID)
	if err != nil {
		return 0, fmt.Errorf("list backfill candidates: %w", err)
	}
	var workIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		workIDs = append(workIDs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	now := s.now().UnixMilli()
	for _, id := range workIDs {
		if err := putExtractionTx(ctx, tx, userID, id, ExtractionPending, "", now); err != nil {
			return 0, err
		}
	}
	return len(workIDs), tx.Commit()
}

// ListPendingExtractions returns up to limit pending jobs, oldest first.
func (s *Store) ListPendingExtractions(ctx context.Context, limit int) ([]ExtractionJob, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT e.user_id, e.work_id, e.job_id, b.status, b.rating, b.reflection, w.genres_json,
		       COALESCE((SELECT r.format FROM read_runs r WHERE r.user_id = e.user_id AND r.work_id = e.work_id AND r.format <> ''
		                 ORDER BY COALESCE(NULLIF(r.finished_at, ''), NULLIF(r.started_at, ''), '0000') DESC, r.created_at DESC LIMIT 1), '')
		FROM impression_extractions e
		JOIN user_books b ON b.user_id = e.user_id AND b.work_id = e.work_id
		JOIN works w ON w.id = e.work_id
		WHERE e.status = 'pending'
		ORDER BY e.updated_at ASC, e.user_id, e.work_id
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("list pending extractions: %w", err)
	}
	defer rows.Close()
	var out []ExtractionJob
	for rows.Next() {
		var j ExtractionJob
		var genres string
		if err := rows.Scan(&j.UserID, &j.WorkID, &j.JobID, &j.Status, &j.Rating, &j.Reflection, &genres, &j.Format); err != nil {
			return nil, err
		}
		j.Genres = decodeStringSlice(genres)
		out = append(out, j)
	}
	return out, rows.Err()
}

// FailExtraction records a redacted failure unless the job was superseded.
func (s *Store) FailExtraction(ctx context.Context, job ExtractionJob, msg string) error {
	return s.finishExtraction(ctx, job, func(tx *sql.Tx) (string, string, error) {
		return ExtractionFailed, msg, nil
	})
}

// ApplyExtraction validates an LLM impression against the current status and
// writes it unlocked, only while the job is current, the impression is still
// unlocked, and the reflection is unchanged since enqueue. An invalid result
// is rejected and recorded as failed.
func (s *Store) ApplyExtraction(ctx context.Context, job ExtractionJob, imp *Impression) error {
	return s.finishExtraction(ctx, job, func(tx *sql.Tx) (string, string, error) {
		var status, reflection string
		var locked bool
		err := tx.QueryRowContext(ctx, `SELECT status, reflection, impression_locked FROM user_books WHERE user_id = ? AND work_id = ?`, job.UserID, job.WorkID).
			Scan(&status, &reflection, &locked)
		if err != nil {
			return "", "", fmt.Errorf("load user book for extraction: %w", err)
		}
		if locked || reflection != job.Reflection {
			return ExtractionSkipped, "impression or reflection changed before extraction finished", nil
		}
		if imp == nil {
			return ExtractionFailed, "model returned no impression", nil
		}
		if ValidateImpression(imp, status) != nil {
			// Validation messages can echo model output, so record a fixed message.
			return ExtractionFailed, "model returned an invalid impression", nil
		}
		raw, _, err := encodeImpression(UserBook{Impression: imp})
		if err != nil {
			return "", "", err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE user_books SET impression_json = ?, impression_locked = 0, updated_at = ? WHERE user_id = ? AND work_id = ? AND impression_locked = 0 AND reflection = ?`,
			raw, s.now().UnixMilli(), job.UserID, job.WorkID, job.Reflection); err != nil {
			return "", "", fmt.Errorf("apply extracted impression: %w", err)
		}
		return ExtractionSucceeded, "", nil
	})
}

// finishExtraction records the outcome only if this exact job is still pending.
func (s *Store) finishExtraction(ctx context.Context, job ExtractionJob, outcome func(*sql.Tx) (string, string, error)) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var current int
	err = tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM impression_extractions WHERE user_id = ? AND work_id = ? AND job_id = ? AND status = 'pending'`,
		job.UserID, job.WorkID, job.JobID).Scan(&current)
	if err != nil {
		return fmt.Errorf("check extraction job: %w", err)
	}
	if current == 0 {
		return nil // superseded by a newer enqueue or a manual edit
	}
	status, msg, err := outcome(tx)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE impression_extractions SET status = ?, error = ?, updated_at = ? WHERE user_id = ? AND work_id = ? AND job_id = ?`,
		status, msg, s.now().UnixMilli(), job.UserID, job.WorkID, job.JobID); err != nil {
		return fmt.Errorf("record extraction outcome: %w", err)
	}
	return tx.Commit()
}

// ExtractionPrompt is the only data sent to the LLM for one book.
type ExtractionPrompt struct {
	Disposition string   `json:"disposition"`
	Rating      *float64 `json:"rating"`
	Format      string   `json:"format"`
	Genres      []string `json:"genres"`
	Reflection  string   `json:"reflection"`
}

// Prompt returns the job's LLM payload: no title, author, or description.
func (j ExtractionJob) Prompt() ExtractionPrompt {
	genres := j.Genres
	if genres == nil {
		genres = []string{}
	}
	return ExtractionPrompt{Disposition: j.Status, Rating: j.Rating, Format: j.Format, Genres: genres, Reflection: j.Reflection}
}
