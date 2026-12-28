package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"unicode/utf8"
)

const (
	maxIndexTags      = 12
	maxIndexTagLength = 40
)

// NormalizeIndexTags trims, collapses internal whitespace, lowercases, drops
// empty values and labels longer than 40 runes, deduplicates preserving order,
// and caps the result at 12 tags. Always returns a non-nil slice.
func NormalizeIndexTags(items []string) []string {
	out := make([]string, 0, min(len(items), maxIndexTags))
	seen := make(map[string]struct{}, len(items))
	for _, raw := range items {
		label := strings.ToLower(strings.Join(strings.Fields(raw), " "))
		if label == "" || utf8.RuneCountInString(label) > maxIndexTagLength {
			continue
		}
		if _, dup := seen[label]; dup {
			continue
		}
		seen[label] = struct{}{}
		out = append(out, label)
		if len(out) >= maxIndexTags {
			break
		}
	}
	return out
}

func encodeIndexTags(items []string) string {
	b, _ := json.Marshal(NormalizeIndexTags(items))
	return string(b)
}

// WorkIndexJob is one pending catalog tag indexing job carrying only shared
// catalog metadata (never personal reading state, ratings, or notes).
type WorkIndexJob struct {
	WorkID string
	// revision is index_tags_updated_at when the job was listed; every requeue
	// strictly advances it, so a result captured from older metadata is discarded.
	revision           int64
	Title              string
	Authors            []string
	Series             []string
	FirstPublishedYear *int
	Genres             []string
	Description        string
}

// WorkIndexPrompt is the JSON payload sent to the LLM for catalog tag indexing.
type WorkIndexPrompt struct {
	Title              string   `json:"title"`
	Authors            []string `json:"authors"`
	Series             []string `json:"series"`
	FirstPublishedYear *int     `json:"first_published_year,omitempty"`
	Genres             []string `json:"genres"`
	Description        string   `json:"description"`
}

// Prompt returns the catalog-only LLM payload for this indexing job.
func (j WorkIndexJob) Prompt() WorkIndexPrompt {
	authors := j.Authors
	if authors == nil {
		authors = []string{}
	}
	series := j.Series
	if series == nil {
		series = []string{}
	}
	genres := j.Genres
	if genres == nil {
		genres = []string{}
	}
	return WorkIndexPrompt{
		Title:              j.Title,
		Authors:            authors,
		Series:             series,
		FirstPublishedYear: j.FirstPublishedYear,
		Genres:             genres,
		Description:        j.Description,
	}
}

// queueTagIndexingSet marks a work pending with fresh counters and a strictly
// advanced revision; bind the current Unix-millisecond time once.
const queueTagIndexingSet = `index_tags_status = 'pending', index_tags_error = '',
	index_tags_attempts = 0, index_tags_next_at = 0, index_tags_updated_at = MAX(?, index_tags_updated_at + 1)`

// autoIndexable reports whether automatic tag indexing may target a work: it
// has a real title and no manual index_tags override.
func autoIndexable(title, overridesJSON string) bool {
	return strings.TrimSpace(title) != "" && !isISBNPlaceholderTitle(title) && !hasOverride(overridesJSON, "index_tags")
}

func (s *Store) editIndexTagsTx(ctx context.Context, tx *sql.Tx, workID string, overrides map[string]bool, indexTags *[]string) error {
	if indexTags == nil {
		return nil
	}
	overrides["index_tags"] = true
	_, err := tx.ExecContext(ctx, `
		UPDATE works
		SET index_tags_json = ?, index_tags_status = 'complete', index_tags_error = '',
		    index_tags_attempts = 0, index_tags_next_at = 0, index_tags_updated_at = ?
		WHERE id = ?
	`, encodeIndexTags(*indexTags), s.now().UnixMilli(), workID)
	return err
}

func (s *Store) maybeQueueWorkTagIndexingTx(ctx context.Context, tx *sql.Tx, workID string, refresh bool) error {
	_, err := s.queueEligibleWorkTagIndexingTx(ctx, tx, workID, refresh)
	return err
}

// queueEligibleWorkTagIndexingTx queues an unlocked work for automatic tag indexing
// while an LLM provider is enabled. Without refresh only never-indexed works are
// queued; refresh requeues regardless of prior tags or status so new catalog
// metadata replaces automatic tags and supersedes any in-flight job.
func (s *Store) queueEligibleWorkTagIndexingTx(ctx context.Context, tx *sql.Tx, workID string, refresh bool) (bool, error) {
	enabled, err := s.llmEnabledTx(ctx, tx)
	if err != nil || !enabled {
		return false, err
	}
	var title, tagsJSON, status, overridesJSON string
	err = tx.QueryRowContext(ctx, `
		SELECT title, index_tags_json, index_tags_status, metadata_overrides_json
		FROM works WHERE id = ?
	`, workID).Scan(&title, &tagsJSON, &status, &overridesJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("load work for tag indexing: %w", err)
	}
	unindexed := status == "" && len(decodeStringSlice(tagsJSON)) == 0
	if !(unindexed || refresh) || !autoIndexable(title, overridesJSON) {
		return false, nil
	}
	if err := s.queueTagIndexingIDsTx(ctx, tx, []string{workID}); err != nil {
		return false, fmt.Errorf("queue work tag indexing: %w", err)
	}
	return true, nil
}

func hasOverride(overridesJSON, key string) bool {
	for _, k := range decodeStringSlice(overridesJSON) {
		if k == key {
			return true
		}
	}
	return false
}

// RequestWorkTagIndexing verifies visibility, clears any manual index_tags
// override, and marks the work pending for LLM tag indexing.
func (s *Store) RequestWorkTagIndexing(ctx context.Context, userID, workID string) (*WorkDetail, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var overridesJSON string
	err = tx.QueryRowContext(ctx, `SELECT w.metadata_overrides_json FROM works w WHERE w.id = ? AND `+visibleWork,
		workID, userID, userID, userID, userID).Scan(&overridesJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load work for tag indexing: %w", err)
	}

	keys := decodeStringSlice(overridesJSON)
	filtered := make([]string, 0, len(keys))
	for _, k := range keys {
		if k != "index_tags" {
			filtered = append(filtered, k)
		}
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE works
		SET metadata_overrides_json = ?, `+queueTagIndexingSet+`
		WHERE id = ?
	`, encodeStringSlice(filtered), s.now().UnixMilli(), workID); err != nil {
		return nil, fmt.Errorf("queue work tag indexing: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetWork(ctx, userID, workID)
}

// BackfillWorkTagIndexing queues visible works that have no index tags yet,
// are not already pending, and do not have a manual index_tags override.
func (s *Store) BackfillWorkTagIndexing(ctx context.Context, userID string) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, `
		SELECT w.id, w.title, w.metadata_overrides_json
		FROM works w
		WHERE `+visibleWork+`
		  AND w.index_tags_json = '[]'
		  AND w.index_tags_status <> 'pending'
	`, userID, userID, userID, userID)
	if err != nil {
		return 0, fmt.Errorf("list tag backfill candidates: %w", err)
	}
	ids, err := collectAutoIndexableIDs(rows, 0)
	if err != nil {
		return 0, err
	}
	if err := s.queueTagIndexingIDsTx(ctx, tx, ids); err != nil {
		return 0, err
	}
	return len(ids), tx.Commit()
}

// collectAutoIndexableIDs drains rows of (id, title, overrides) and closes them,
// returning ids that pass autoIndexable, capped at limit when limit > 0.
func collectAutoIndexableIDs(rows *sql.Rows, limit int) ([]string, error) {
	defer rows.Close()
	var ids []string
	for rows.Next() && (limit <= 0 || len(ids) < limit) {
		var id, title, overridesJSON string
		if err := rows.Scan(&id, &title, &overridesJSON); err != nil {
			return nil, err
		}
		if autoIndexable(title, overridesJSON) {
			ids = append(ids, id)
		}
	}
	return ids, rows.Err()
}

// queueTagIndexingIDsTx marks each work pending with the shared transition.
func (s *Store) queueTagIndexingIDsTx(ctx context.Context, tx *sql.Tx, ids []string) error {
	now := s.now().UnixMilli()
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `UPDATE works SET `+queueTagIndexingSet+` WHERE id = ?`, now, id); err != nil {
			return fmt.Errorf("queue tag indexing for %s: %w", id, err)
		}
	}
	return nil
}

// ListPendingWorkTagIndexing promotes due retries, optionally promotes a batch
// of unindexed unlocked works when no explicit pending work remains, and
// returns up to limit works waiting for LLM tag indexing.
func (s *Store) ListPendingWorkTagIndexing(ctx context.Context, limit int, autoBackfill bool) ([]WorkIndexJob, error) {
	if limit <= 0 {
		limit = 5
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin pending work tag indexing: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		UPDATE works
		SET index_tags_status = 'pending', index_tags_error = '', index_tags_next_at = 0
		WHERE index_tags_status = 'failed' AND index_tags_next_at > 0 AND index_tags_next_at <= ?
	`, s.now().UnixMilli()); err != nil {
		return nil, fmt.Errorf("promote due work tag retries: %w", err)
	}
	if autoBackfill {
		if err := s.autoBackfillTagIndexingTx(ctx, tx, limit); err != nil {
			return nil, err
		}
	}
	jobs, err := listPendingTagJobsTx(ctx, tx, limit)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit pending work tag indexing: %w", err)
	}
	if err := s.hydrateTagJobs(ctx, jobs); err != nil {
		return nil, err
	}
	return jobs, nil
}

// autoBackfillTagIndexingTx promotes up to limit oldest unindexed works, only
// when nothing is already pending.
func (s *Store) autoBackfillTagIndexingTx(ctx context.Context, tx *sql.Tx, limit int) error {
	var pendingCount int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM works WHERE index_tags_status = 'pending'`).Scan(&pendingCount); err != nil {
		return fmt.Errorf("count pending work tag indexing: %w", err)
	}
	if pendingCount > 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT id, title, metadata_overrides_json
		FROM works
		WHERE index_tags_status = '' AND index_tags_json = '[]'
		ORDER BY created_at ASC, id ASC
	`)
	if err != nil {
		return fmt.Errorf("list auto-backfill tag candidates: %w", err)
	}
	ids, err := collectAutoIndexableIDs(rows, limit)
	if err != nil {
		return err
	}
	return s.queueTagIndexingIDsTx(ctx, tx, ids)
}

// listPendingTagJobsTx reads pending works (oldest revision first) with their
// scalar catalog fields; authors and series are hydrated separately.
func listPendingTagJobsTx(ctx context.Context, tx *sql.Tx, limit int) ([]WorkIndexJob, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT w.id, w.index_tags_updated_at, w.title, w.first_published_year, w.genres_json, w.description
		FROM works w
		WHERE w.index_tags_status = 'pending'
		ORDER BY w.index_tags_updated_at ASC, w.id ASC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("list pending work tag indexing: %w", err)
	}
	defer rows.Close()
	var jobs []WorkIndexJob
	for rows.Next() {
		var j WorkIndexJob
		var genres string
		if err := rows.Scan(&j.WorkID, &j.revision, &j.Title, &j.FirstPublishedYear, &genres, &j.Description); err != nil {
			return nil, err
		}
		j.Genres = decodeStringSlice(genres)
		j.Authors = []string{}
		j.Series = []string{}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

// hydrateTagJobs fills catalog-only authors (by position) and series (by name).
func (s *Store) hydrateTagJobs(ctx context.Context, jobs []WorkIndexJob) error {
	if len(jobs) == 0 {
		return nil
	}
	ids := make([]string, len(jobs))
	byID := make(map[string]*WorkIndexJob, len(jobs))
	for i := range jobs {
		ids[i] = jobs[i].WorkID
		byID[jobs[i].WorkID] = &jobs[i]
	}
	in, args := idList(ids)
	if err := s.eachRow(ctx, `
		SELECT wa.work_id, a.name FROM work_authors wa
		JOIN authors a ON a.id = wa.author_id
		WHERE wa.work_id IN (`+in+`) ORDER BY wa.work_id, wa.position ASC
	`, args, func(r *sql.Rows) error {
		var wid, name string
		if err := r.Scan(&wid, &name); err != nil {
			return err
		}
		byID[wid].Authors = append(byID[wid].Authors, name)
		return nil
	}); err != nil {
		return err
	}
	return s.eachRow(ctx, `
		SELECT ws.work_id, se.name FROM work_series ws
		JOIN series se ON se.id = ws.series_id
		WHERE ws.work_id IN (`+in+`) ORDER BY ws.work_id, se.name ASC
	`, args, func(r *sql.Rows) error {
		var wid, name string
		if err := r.Scan(&wid, &name); err != nil {
			return err
		}
		byID[wid].Series = append(byID[wid].Series, name)
		return nil
	})
}

// ApplyWorkIndexTags persists LLM-generated index tags and rebuilds FTS unless
// the work was removed, is no longer pending, was requeued since the job was
// listed (stale metadata), or gained a manual override. It reports whether the
// tags were committed; a guarded no-op returns (false, nil).
func (s *Store) ApplyWorkIndexTags(ctx context.Context, job WorkIndexJob, tags []string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	var status, overridesJSON string
	var revision int64
	err = tx.QueryRowContext(ctx, `SELECT index_tags_status, index_tags_updated_at, metadata_overrides_json FROM works WHERE id = ?`, job.WorkID).
		Scan(&status, &revision, &overridesJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check work tag indexing target: %w", err)
	}
	if status != "pending" || revision != job.revision || hasOverride(overridesJSON, "index_tags") {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE works
		SET index_tags_json = ?, index_tags_status = 'complete', index_tags_error = '',
		    index_tags_attempts = 0, index_tags_next_at = 0, index_tags_updated_at = ?
		WHERE id = ? AND index_tags_status = 'pending' AND index_tags_updated_at = ?
	`, encodeIndexTags(tags), s.now().UnixMilli(), job.WorkID, job.revision); err != nil {
		return false, fmt.Errorf("apply work index tags: %w", err)
	}
	if err := s.rebuildFTSTx(ctx, tx, job.WorkID); err != nil {
		return false, fmt.Errorf("rebuild fts for work index tags: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// FailWorkIndexTags records a redacted failure and schedules exponential retry
// backoff while the work is still pending at the job's revision.
func (s *Store) FailWorkIndexTags(ctx context.Context, job WorkIndexJob, msg string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var attempts int
	err = tx.QueryRowContext(ctx, `
		SELECT index_tags_attempts FROM works WHERE id = ? AND index_tags_status = 'pending' AND index_tags_updated_at = ?
	`, job.WorkID, job.revision).Scan(&attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load work tag indexing attempts for %s: %w", job.WorkID, err)
	}

	now := s.now()
	attempts, next, retry := nextFailureRetry(attempts, now)
	if !retry {
		log.Printf("tag indexing: giving up on work %s after %d failed attempts: %s", job.WorkID, attempts, msg)
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE works
		SET index_tags_status = 'failed', index_tags_error = ?,
		    index_tags_attempts = ?, index_tags_next_at = ?, index_tags_updated_at = ?
		WHERE id = ? AND index_tags_status = 'pending' AND index_tags_updated_at = ?
	`, msg, attempts, next, now.UnixMilli(), job.WorkID, job.revision); err != nil {
		return fmt.Errorf("record work tag indexing failure: %w", err)
	}
	return tx.Commit()
}

// projectDisabledTagIndexing presents a stored pending tag-index job as failed
// while LLM features are disabled. The stored row is left untouched so
// re-enabling still auto-indexes the work.
func (s *Store) projectDisabledTagIndexing(ctx context.Context, d *WorkDetail) error {
	if d.IndexTagsStatus != "pending" {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("begin llm enabled read: %w", err)
	}
	defer tx.Rollback()
	enabled, err := s.llmEnabledTx(ctx, tx)
	if err != nil {
		return err
	}
	if !enabled {
		d.IndexTagsStatus, d.IndexTagsError = "failed", ExtractionDisabledError
	}
	return nil
}
