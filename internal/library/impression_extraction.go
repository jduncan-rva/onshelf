package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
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
	Generation int64
	Status     string
	Rating     *float64
	Format     string
	Genres     []string
	Reflection string
}

// ImpressionMoods and ImpressionFacets expose the canonical vocabularies for prompt schemas.
func ImpressionMoods() []string  { return slices.Clone(canonicalMoods) }
func ImpressionFacets() []string { return slices.Clone(canonicalFacets) }

// syncImpressionExtractionTx runs inside every user-state write. A manual
// impression or a reflection change that cannot be extracted drops the job so a
// stale result can never apply; a reflection change to a non-empty value with an
// unlocked impression enqueues when the household LLM is enabled.
func syncImpressionExtractionTx(ctx context.Context, tx *sql.Tx, cur *UserBook, prevReflection string, manualImpression bool, now int64) error {
	if !manualImpression && cur.Reflection == prevReflection {
		return loadExtraction(ctx, tx, cur)
	}
	if !manualImpression && strings.TrimSpace(cur.Reflection) != "" && !cur.ImpressionLocked {
		enabled, err := llmEnabledTx(ctx, tx)
		if err != nil {
			return err
		}
		if enabled {
			if err := enqueueExtractionTx(ctx, tx, cur.UserID, cur.WorkID, now); err != nil {
				return err
			}
			return loadExtraction(ctx, tx, cur)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM impression_extractions WHERE user_id = ? AND work_id = ?`, cur.UserID, cur.WorkID); err != nil {
		return fmt.Errorf("drop impression extraction: %w", err)
	}
	cur.ImpressionExtraction = nil
	return nil
}

func llmEnabledTx(ctx context.Context, tx *sql.Tx) (bool, error) {
	var enabled bool
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT enabled FROM household_llm_settings WHERE id = 1), 0)`).Scan(&enabled); err != nil {
		return false, fmt.Errorf("read llm enabled: %w", err)
	}
	return enabled, nil
}

func enqueueExtractionTx(ctx context.Context, tx *sql.Tx, userID, workID string, now int64) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO impression_extractions (user_id, work_id, status, error, generation, updated_at)
		VALUES (?, ?, 'pending', '', 1, ?)
		ON CONFLICT(user_id, work_id) DO UPDATE SET
			status = 'pending', error = '', generation = impression_extractions.generation + 1, updated_at = excluded.updated_at
	`, userID, workID, now)
	if err != nil {
		return fmt.Errorf("enqueue impression extraction: %w", err)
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
	if err := enqueueExtractionTx(ctx, tx, userID, workID, now); err != nil {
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
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO impression_extractions (user_id, work_id, status, error, generation, updated_at)
		SELECT user_id, work_id, 'pending', '', 1, ? FROM user_books
		WHERE user_id = ? AND trim(reflection, char(9,10,11,12,13,32)) <> '' AND impression_locked = 0 AND impression_json IS NULL
		ON CONFLICT(user_id, work_id) DO UPDATE SET
			status = 'pending', error = '', generation = impression_extractions.generation + 1, updated_at = excluded.updated_at
		WHERE impression_extractions.status <> 'pending'
	`, s.now().UnixMilli(), userID)
	if err != nil {
		return 0, fmt.Errorf("backfill impression extractions: %w", err)
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// ListPendingExtractions returns up to limit pending jobs, oldest first.
func (s *Store) ListPendingExtractions(ctx context.Context, limit int) ([]ExtractionJob, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT e.user_id, e.work_id, e.generation, b.status, b.rating, b.reflection, w.genres_json,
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
		if err := rows.Scan(&j.UserID, &j.WorkID, &j.Generation, &j.Status, &j.Rating, &j.Reflection, &genres, &j.Format); err != nil {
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
		if err := ValidateImpression(imp, status); err != nil {
			return ExtractionFailed, "model returned an invalid impression: " + strings.TrimPrefix(err.Error(), ErrInvalidInput.Error()+": "), nil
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

// finishExtraction records the outcome only if the job generation is still pending.
func (s *Store) finishExtraction(ctx context.Context, job ExtractionJob, outcome func(*sql.Tx) (string, string, error)) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var current int
	err = tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM impression_extractions WHERE user_id = ? AND work_id = ? AND generation = ? AND status = 'pending'`,
		job.UserID, job.WorkID, job.Generation).Scan(&current)
	if err != nil {
		return fmt.Errorf("check extraction generation: %w", err)
	}
	if current == 0 {
		return nil // superseded by a newer enqueue or a manual edit
	}
	status, msg, err := outcome(tx)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE impression_extractions SET status = ?, error = ?, updated_at = ? WHERE user_id = ? AND work_id = ? AND generation = ?`,
		status, msg, s.now().UnixMilli(), job.UserID, job.WorkID, job.Generation); err != nil {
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
