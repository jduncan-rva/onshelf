package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"strings"
)

// maxSeriesBibliographyError bounds the stored (already credential-redacted) lookup error.
const maxSeriesBibliographyError = 500

// SeriesAnchor is a known catalog member of a series, used to ground the lookup.
// Anchors span every household work regardless of visibility; they never leave the server.
type SeriesAnchor struct {
	Title    string
	Authors  []string
	Position *float64
}

// PendingSeries is a series whose bibliography is due for lookup.
type PendingSeries struct {
	ID         string
	Name       string
	Anchors    []SeriesAnchor
	Generation int64 // requeue counter at listing time; Apply is a no-op once it changes
}

// SeriesVolume is one resolver-verified main-line volume of a series.
// Position must be a positive whole number; it is float64 so the store can reject
// fractional resolver output instead of silently truncating it.
type SeriesVolume struct {
	Position           float64
	Title              string
	Authors            []string
	ISBN10             string
	ISBN13             string
	CoverURL           string
	FirstPublishedYear *int
	Source             string
	HardcoverBookID    string
	OpenLibraryWorkKey string
}

// ListPendingSeriesEnrichment promotes failed series whose retry is due and returns up to
// limit pending series that have at least one member work, with their catalog anchors.
func (s *Store) ListPendingSeriesEnrichment(ctx context.Context, limit int) ([]PendingSeries, error) {
	if limit <= 0 {
		limit = 10
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin pending series enrichment: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		UPDATE series SET bibliography_status = 'pending', bibliography_next_at = 0
		WHERE bibliography_status = 'failed' AND bibliography_next_at > 0 AND bibliography_next_at <= ?
	`, s.now().UnixMilli()); err != nil {
		return nil, fmt.Errorf("promote due series enrichment: %w", err)
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT id, name, bibliography_generation FROM series se
		WHERE bibliography_status = 'pending'
		  AND EXISTS (SELECT 1 FROM work_series ws WHERE ws.series_id = se.id)
		ORDER BY created_at ASC, id ASC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("list pending series enrichment: %w", err)
	}
	var out []PendingSeries
	for rows.Next() {
		var p PendingSeries
		if err := rows.Scan(&p.ID, &p.Name, &p.Generation); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan pending series enrichment: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close pending series enrichment: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate pending series enrichment: %w", err)
	}
	for i := range out {
		if out[i].Anchors, err = seriesAnchorsTx(ctx, tx, out[i].ID); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit pending series enrichment: %w", err)
	}
	return out, nil
}

func seriesAnchorsTx(ctx context.Context, tx *sql.Tx, seriesID string) ([]SeriesAnchor, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT w.title, ws.position,
		       COALESCE((SELECT json_group_array(name) FROM (
		           SELECT a.name FROM work_authors wa JOIN authors a ON a.id = wa.author_id
		           WHERE wa.work_id = w.id ORDER BY wa.position, a.name)), '[]')
		FROM work_series ws JOIN works w ON w.id = ws.work_id
		WHERE ws.series_id = ?
		ORDER BY ws.position IS NULL, ws.position, w.sort_title, w.id
	`, seriesID)
	if err != nil {
		return nil, fmt.Errorf("list anchors for series %s: %w", seriesID, err)
	}
	defer rows.Close()
	var out []SeriesAnchor
	for rows.Next() {
		var a SeriesAnchor
		var pos sql.NullFloat64
		var authors string
		if err := rows.Scan(&a.Title, &pos, &authors); err != nil {
			return nil, fmt.Errorf("scan anchor for series %s: %w", seriesID, err)
		}
		if pos.Valid {
			a.Position = &pos.Float64
		}
		if err := json.Unmarshal([]byte(authors), &a.Authors); err != nil {
			return nil, fmt.Errorf("decode anchor authors for series %s: %w", seriesID, err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate anchors for series %s: %w", seriesID, err)
	}
	return out, nil
}

// QueueSeriesEnrichment marks a series pending for a manual refresh and resets its retry counters.
func (s *Store) QueueSeriesEnrichment(ctx context.Context, seriesID string) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE series SET bibliography_status = 'pending', bibliography_attempts = 0,
		    bibliography_next_at = 0, bibliography_error = '',
		    bibliography_generation = bibliography_generation + 1
		WHERE id = ?
	`, seriesID)
	if err != nil {
		return fmt.Errorf("queue series enrichment for %s: %w", seriesID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("queue series enrichment for %s: %w", seriesID, err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ApplySeriesEnrichment records one lookup outcome for pending. On success it atomically replaces
// the series' volumes with the valid entries of volumes (status ready, or empty when none remain);
// volumes with non-positive or fractional positions, blank titles or duplicate positions are
// dropped, and cover URLs that are not https or fail CheckCoverURL are nulled. On lookupErr it
// keeps prior volumes, records the (caller-redacted) error and schedules bounded exponential
// backoff, giving up once failureBackoff is exhausted. It returns false without writing when the
// series was requeued or deleted since it was listed. It never touches works or work_series.
func (s *Store) ApplySeriesEnrichment(ctx context.Context, pending PendingSeries, volumes []SeriesVolume, lookupErr error) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin series enrichment for %s: %w", pending.ID, err)
	}
	defer tx.Rollback()
	var attempts int
	err = tx.QueryRowContext(ctx, `
		SELECT bibliography_attempts FROM series
		WHERE id = ? AND bibliography_status = 'pending' AND bibliography_generation = ?
	`, pending.ID, pending.Generation).Scan(&attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("claim series enrichment for %s: %w", pending.ID, err)
	}
	now := s.now()
	if lookupErr != nil {
		msg := lookupErr.Error()
		if len(msg) > maxSeriesBibliographyError {
			msg = msg[:maxSeriesBibliographyError]
		}
		attempts++
		var next int64
		if attempts <= len(failureBackoff) {
			next = now.Add(failureBackoff[attempts-1]).UnixMilli()
		} else {
			log.Printf("enrichment: giving up on series %s after %d failed attempts: %s", pending.ID, attempts, msg)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE series SET bibliography_status = 'failed', bibliography_attempts = ?,
			    bibliography_next_at = ?, bibliography_error = ?
			WHERE id = ?
		`, attempts, next, msg, pending.ID); err != nil {
			return false, fmt.Errorf("record series enrichment failure for %s: %w", pending.ID, err)
		}
	} else if err := replaceSeriesVolumesTx(ctx, tx, pending.ID, volumes, now.UnixMilli()); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit series enrichment for %s: %w", pending.ID, err)
	}
	return true, nil
}

func replaceSeriesVolumesTx(ctx context.Context, tx *sql.Tx, seriesID string, volumes []SeriesVolume, now int64) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM series_volumes WHERE series_id = ?`, seriesID); err != nil {
		return fmt.Errorf("clear volumes for series %s: %w", seriesID, err)
	}
	seen := map[int64]bool{}
	source := ""
	for _, v := range volumes {
		pos, ok := wholePosition(v.Position)
		title := strings.TrimSpace(v.Title)
		if !ok || title == "" || seen[pos] {
			log.Printf("enrichment: dropping invalid volume for series %s at position %v: %q", seriesID, v.Position, title)
			continue
		}
		seen[pos] = true
		authors := v.Authors
		if authors == nil {
			authors = []string{}
		}
		authorsJSON, err := json.Marshal(authors)
		if err != nil {
			return fmt.Errorf("encode volume authors for series %s: %w", seriesID, err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO series_volumes (series_id, position, title, authors_json, isbn10, isbn13,
			    cover_url, first_published_year, source, hardcover_book_id, openlibrary_work_key)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, seriesID, pos, title, string(authorsJSON), v.ISBN10, v.ISBN13, safeVolumeCover(v.CoverURL),
			v.FirstPublishedYear, v.Source, v.HardcoverBookID, v.OpenLibraryWorkKey); err != nil {
			return fmt.Errorf("insert volume %d for series %s: %w", pos, seriesID, err)
		}
		if source == "" {
			source = v.Source
		}
	}
	status := "ready"
	if len(seen) == 0 {
		status = "empty"
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE series SET bibliography_status = ?, bibliography_attempts = 0, bibliography_next_at = 0,
		    bibliography_error = '', bibliography_checked_at = ?, bibliography_source = ?
		WHERE id = ?
	`, status, now, source, seriesID); err != nil {
		return fmt.Errorf("record series enrichment for %s: %w", seriesID, err)
	}
	return nil
}

func wholePosition(p float64) (int64, bool) {
	if p < 1 || p != math.Trunc(p) || p > math.MaxInt32 {
		return 0, false
	}
	return int64(p), true
}

// safeVolumeCover returns raw when it is an https URL accepted by CheckCoverURL, else nil.
func safeVolumeCover(raw string) any {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	u, err := CheckCoverURL(raw, PublicCoverAddr)
	if err != nil || u.Scheme != "https" {
		return nil
	}
	return raw
}
