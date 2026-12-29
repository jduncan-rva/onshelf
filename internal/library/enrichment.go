package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Self-healing schedule: a failed lookup is retried after each failureBackoff delay
// and then given up (len(failureBackoff)+1 attempts total); a successful run that
// still lacks a cover or an unlocked description is revisited after each
// sparseRevisits delay. enrichment_next_at = 0 means unscheduled.
var (
	failureBackoff = []time.Duration{15 * time.Minute, time.Hour, 6 * time.Hour, 24 * time.Hour}
	sparseRevisits = []time.Duration{7 * 24 * time.Hour, 30 * 24 * time.Hour}
)

// nextFailureRetry advances the consecutive failure count and returns the next
// retry timestamp (Unix milliseconds) with retry=true, or nextAt=0 and
// retry=false once failureBackoff is exhausted.
func nextFailureRetry(attempts int, now time.Time) (nextAttempts int, nextAt int64, retry bool) {
	attempts++
	if attempts <= len(failureBackoff) {
		return attempts, now.Add(failureBackoff[attempts-1]).UnixMilli(), true
	}
	return attempts, 0, false
}

func (s *Store) GetCoverPath(ctx context.Context, userID, workID string) (string, error) {
	var file string
	err := s.db.QueryRowContext(ctx, `SELECT w.cover_path FROM works w WHERE w.id = ? AND `+checkVisibility(true),
		workID, userID, userID, userID, userID).Scan(&file)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("query cover for work %s: %w", workID, err)
	}
	clean := filepath.Base(file)
	if file == "" || clean == "." || clean == ".." || clean == string(filepath.Separator) {
		return "", ErrNotFound
	}
	full, err := resolveCoverPath(s.coversDir, clean)
	if err != nil {
		if errors.Is(err, ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return "", ErrNotFound
		}
		return "", fmt.Errorf("stat cover for work %s: %w", workID, err)
	}
	return full, nil
}

func resolveCoverPath(coversDir, clean string) (string, error) {
	rootReal, err := filepath.EvalSymlinks(coversDir)
	if err != nil {
		return "", err
	}
	targetReal, err := filepath.EvalSymlinks(filepath.Join(coversDir, clean))
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(rootReal, targetReal)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", ErrNotFound
	}
	info, err := os.Stat(targetReal)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", ErrNotFound
	}
	return targetReal, nil
}

// PendingWork holds the minimal work snapshot needed by the metadata enricher.
type PendingWork struct {
	ID             string
	Generation     int64
	EditionID      string // edition looked up and filled; "" when the work has no editions
	Title          string
	PrimaryAuthor  string
	ISBN13         string
	ISBN10         string
	ASIN           string // first valid normalized edition ASIN: lookup edition, then oldest
	CoverSourceURL string
	HasCover       bool
}

func (s *Store) ListPendingEnrichment(ctx context.Context, limit int) ([]PendingWork, error) {
	if limit <= 0 {
		limit = 20
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin pending enrichment snapshot: %w", err)
	}
	defer tx.Rollback()
	// Scheduled retries and revisits that are due become pending (queued now).
	if _, err := tx.ExecContext(ctx, `UPDATE works SET enrichment_status = 'pending', enrichment_error = '', enrichment_next_at = 0
		WHERE enrichment_next_at > 0 AND enrichment_next_at <= ? AND enrichment_status IN ('complete', 'failed')`,
		s.now().UnixMilli()); err != nil {
		return nil, fmt.Errorf("list pending enrichment: promote due rows: %w", err)
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT w.id, w.enrichment_generation, w.title, w.cover_path, w.cover_source_url
		FROM works w
		WHERE w.enrichment_status = 'pending'
		ORDER BY w.updated_at ASC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("list pending enrichment: %w", err)
	}
	defer rows.Close()
	var out []PendingWork
	for rows.Next() {
		var p PendingWork
		var coverPath string
		if err := rows.Scan(&p.ID, &p.Generation, &p.Title, &coverPath, &p.CoverSourceURL); err != nil {
			return nil, fmt.Errorf("list pending enrichment: %w", err)
		}
		p.HasCover = coverPath != ""
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list pending enrichment: %w", err)
	}
	for i := range out {
		if err := loadPendingIdentityTx(ctx, tx, &out[i]); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit pending enrichment snapshot: %w", err)
	}
	return out, nil
}

// loadPendingIdentityTx fills the primary author and lookup edition of p: the
// edition that triggered the latest requeue when it still belongs to the work
// and carries an ISBN, else the oldest ISBN edition, else the oldest edition.
func loadPendingIdentityTx(ctx context.Context, tx *sql.Tx, p *PendingWork) error {
	err := tx.QueryRowContext(ctx, `
		SELECT a.name FROM work_authors wa JOIN authors a ON a.id = wa.author_id
		WHERE wa.work_id = ? ORDER BY wa.position ASC LIMIT 1
	`, p.ID).Scan(&p.PrimaryAuthor)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("pending enrichment author for %s: %w", p.ID, err)
	}
	err = tx.QueryRowContext(ctx, `
		SELECT e.id, e.isbn13, e.isbn10 FROM editions e JOIN works w ON w.id = e.work_id
		WHERE e.work_id = ?
		ORDER BY (e.isbn13 != '' OR e.isbn10 != '') DESC, e.id = w.enrichment_edition_id DESC, e.created_at ASC, e.id ASC LIMIT 1
	`, p.ID).Scan(&p.EditionID, &p.ISBN13, &p.ISBN10)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("pending enrichment edition for %s: %w", p.ID, err)
	}
	return loadPendingASINTx(ctx, tx, p)
}

// loadPendingASINTx sets p.ASIN to the first edition ASIN that normalizes,
// checking the lookup edition first and then the others oldest first.
func loadPendingASINTx(ctx context.Context, tx *sql.Tx, p *PendingWork) error {
	rows, err := tx.QueryContext(ctx, `SELECT asin FROM editions WHERE work_id = ? AND asin != ''
		ORDER BY id = ? DESC, created_at ASC, id ASC`, p.ID, p.EditionID)
	if err != nil {
		return fmt.Errorf("pending enrichment ASIN for %s: %w", p.ID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return fmt.Errorf("pending enrichment ASIN for %s: %w", p.ID, err)
		}
		if asin, ok := NormalizeASIN(raw); ok {
			p.ASIN = asin
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("pending enrichment ASIN for %s: %w", p.ID, err)
	}
	return nil
}

// QueueHardcoverSeriesBackfill requeues, once per work, every completed work
// with no series and no series override lock so a Hardcover-enabled enricher
// can look its series up. Attempts and error reset; revisits are kept so
// standalone books do not restart sparse revisits. It returns the count.
func (s *Store) QueueHardcoverSeriesBackfill(ctx context.Context) (int, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE works SET hardcover_series_checked = 1,
		enrichment_status = 'pending', enrichment_error = '', enrichment_attempts = 0, enrichment_next_at = 0,
		enrichment_generation = enrichment_generation + 1, updated_at = ?
		WHERE enrichment_status = 'complete' AND hardcover_series_checked = 0
		AND NOT EXISTS (SELECT 1 FROM work_series ws WHERE ws.work_id = works.id)
		AND NOT EXISTS (SELECT 1 FROM json_each(works.metadata_overrides_json) WHERE value = 'series')`,
		s.now().UnixMilli())
	if err != nil {
		return 0, fmt.Errorf("queue hardcover series backfill: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("queue hardcover series backfill: %w", err)
	}
	return int(n), nil
}

// QueueEnrichment sets a work back to pending so the worker refreshes upstream
// metadata, resetting exhausted retry and revisit caps.
func (s *Store) QueueEnrichment(ctx context.Context, userID, workID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := requireAttachableWork(ctx, tx, userID, workID); err != nil {
		return err
	}
	if err := s.requeueEnrichmentTx(ctx, tx, workID, ""); err != nil {
		return err
	}
	return tx.Commit()
}

// requeueEnrichmentTx makes a work due now with fresh counters and a new
// generation so any in-flight result for the old identity is discarded. A
// non-empty editionID becomes the lookup target; empty keeps the current one.
func (s *Store) requeueEnrichmentTx(ctx context.Context, tx *sql.Tx, workID, editionID string) error {
	res, err := tx.ExecContext(ctx, `UPDATE works SET enrichment_status = 'pending', enrichment_error = '',
		enrichment_attempts = 0, enrichment_revisits = 0, enrichment_next_at = 0,
		enrichment_generation = enrichment_generation + 1,
		enrichment_edition_id = CASE WHEN ? != '' THEN ? ELSE enrichment_edition_id END,
		updated_at = ? WHERE id = ?`, editionID, editionID, s.now().UnixMilli(), workID)
	if err != nil {
		return fmt.Errorf("requeue enrichment for %s: %w", workID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ApplyEnrichment merges fetched metadata into a work without overwriting locked manual overrides.
// It reports whether the matching pending generation committed.
func (s *Store) ApplyEnrichment(ctx context.Context, pending PendingWork, cand *CandidateBook, coverFile string, enrichErr string) (committed bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	now := s.now()
	claim, claimed, err := claimEnrichmentTx(ctx, tx, pending, enrichErr, now)
	if err != nil || !claimed {
		return false, err
	}
	if err := s.applyEnrichmentResultTx(ctx, tx, pending, claim, cand, coverFile, enrichErr, now); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// enrichmentClaim holds the retry and revisit counters of a claimed pending generation.
type enrichmentClaim struct {
	attempts, revisits int
}

// claimEnrichmentTx records the outcome on the matching pending generation before any
// catalog data changes. It returns claimed=false with a nil error for a stale or
// non-pending generation, and ErrNotFound when the work no longer exists.
func claimEnrichmentTx(ctx context.Context, tx *sql.Tx, pending PendingWork, enrichErr string, now time.Time) (enrichmentClaim, bool, error) {
	status := "complete"
	if enrichErr != "" {
		status = "failed"
	}
	var claim enrichmentClaim
	err := tx.QueryRowContext(ctx, `UPDATE works SET enrichment_status = ?, enrichment_error = ?, updated_at = ?
		WHERE id = ? AND enrichment_status = 'pending' AND enrichment_generation = ?
		RETURNING enrichment_attempts, enrichment_revisits`,
		status, enrichErr, now.UnixMilli(), pending.ID, pending.Generation).Scan(&claim.attempts, &claim.revisits)
	if err == nil {
		return claim, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return enrichmentClaim{}, false, fmt.Errorf("claim enrichment result for %s: %w", pending.ID, err)
	}
	var exists int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM works WHERE id = ?`, pending.ID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return enrichmentClaim{}, false, ErrNotFound
	}
	if err != nil {
		return enrichmentClaim{}, false, fmt.Errorf("check enrichment target %s: %w", pending.ID, err)
	}
	return enrichmentClaim{}, false, nil
}

// applyEnrichmentResultTx applies a claimed run's catalog data, schedule, and tag-queue handoff.
func (s *Store) applyEnrichmentResultTx(ctx context.Context, tx *sql.Tx, pending PendingWork, claim enrichmentClaim, cand *CandidateBook, coverFile, enrichErr string, now time.Time) error {
	workID := pending.ID
	hasData := cand != nil || coverFile != ""
	var changed bool
	if hasData {
		var err error
		changed, err = s.applyCatalogEnrichmentTx(ctx, tx, workID, pending.EditionID, cand, coverFile)
		if err != nil {
			return err
		}
	}
	if err := scheduleNextEnrichmentTx(ctx, tx, workID, now, claim.attempts, claim.revisits, enrichErr); err != nil {
		return err
	}
	if enrichErr == "" {
		return s.maybeQueueWorkTagIndexingTx(ctx, tx, workID, cand != nil)
	}
	if !hasData {
		return nil
	}
	// An unchanged partial result may queue a newly eligible, unindexed work,
	// but must not supersede any existing tag indexing job.
	return s.queueEligibleWorkTagIndexingTx(ctx, tx, workID, changed)
}

// scheduleNextEnrichmentTx records the retry/revisit schedule after a claimed run.
func scheduleNextEnrichmentTx(ctx context.Context, tx *sql.Tx, workID string, now time.Time, attempts, revisits int, enrichErr string) error {
	var next int64
	if enrichErr != "" {
		var retry bool
		attempts, next, retry = nextFailureRetry(attempts, now)
		if !retry {
			log.Printf("enrichment: giving up on work %s after %d failed attempts: %s", workID, attempts, enrichErr)
		}
	} else {
		attempts = 0
		work, err := loadCatalogTx(ctx, tx, workID)
		if err != nil {
			return fmt.Errorf("load enriched work %s: %w", workID, err)
		}
		sparse := work.cover == "" || (work.description == "" && !work.overrides["description"])
		if sparse && revisits < len(sparseRevisits) {
			next = now.Add(sparseRevisits[revisits]).UnixMilli()
			revisits++
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE works SET enrichment_attempts = ?, enrichment_revisits = ?, enrichment_next_at = ? WHERE id = ?`,
		attempts, revisits, next, workID)
	if err != nil {
		return fmt.Errorf("schedule enrichment for %s: %w", workID, err)
	}
	return nil
}

func (s *Store) applyCatalogEnrichmentTx(ctx context.Context, tx *sql.Tx, workID, editionID string, cand *CandidateBook, coverFile string) (bool, error) {
	work, err := loadCatalogTx(ctx, tx, workID)
	if err != nil {
		return false, err
	}
	var titleChanged, relationshipsChanged, editionChanged bool
	if cand != nil {
		titleChanged = work.fillFields(cand)
		relationshipsChanged, err = s.fillRelationshipsTx(ctx, tx, workID, work.overrides, cand)
		if err != nil {
			return false, err
		}
		editionChanged, err = fillEditionTx(ctx, tx, workID, editionID, work.overrides, cand)
		if err != nil {
			return false, err
		}
	}
	if coverFile != "" {
		work.cover = filepath.Base(coverFile)
	}
	fieldsChanged, err := updateEnrichedWorkTx(ctx, tx, workID, work)
	if err != nil {
		return false, err
	}
	if titleChanged {
		if err := s.recomputeNormalizedKeyTx(ctx, tx, workID); err != nil {
			return false, err
		}
	}
	return fieldsChanged || relationshipsChanged || editionChanged, s.rebuildFTSTx(ctx, tx, workID)
}

func updateEnrichedWorkTx(ctx context.Context, tx *sql.Tx, workID string, work catalogWork) (bool, error) {
	return rowsChanged(tx.ExecContext(ctx, `
		UPDATE works SET title = ?1, sort_title = ?2, description = ?3, first_published_year = ?4,
			openlibrary_work_key = ?5, hardcover_book_id = ?6, cover_path = ?7
		WHERE id = ?8 AND (title, sort_title, description, first_published_year, openlibrary_work_key, hardcover_book_id, cover_path)
			IS NOT (?1, ?2, ?3, ?4, ?5, ?6, ?7)
	`, work.title, SortTitle(work.title), work.description, work.year, work.olKey, work.hcID, work.cover, workID))
}
