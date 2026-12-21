package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func (s *Store) GetCoverPath(ctx context.Context, workID string) (string, error) {
	var file string
	err := s.db.QueryRowContext(ctx, `SELECT cover_path FROM works WHERE id = ?`, workID).Scan(&file)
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
	ID                 string
	Generation         int64
	Title              string
	PrimaryAuthor      string
	ISBN13             string
	ISBN10             string
	OpenLibraryWorkKey string
	CoverSourceURL     string
	HasCover           bool
	Overrides          []string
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
	rows, err := tx.QueryContext(ctx, `
		SELECT w.id, w.enrichment_generation, w.title, w.openlibrary_work_key, w.cover_path, w.cover_source_url, w.metadata_overrides_json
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
		var coverPath, overridesJSON string
		if err := rows.Scan(&p.ID, &p.Generation, &p.Title, &p.OpenLibraryWorkKey, &coverPath, &p.CoverSourceURL, &overridesJSON); err != nil {
			return nil, fmt.Errorf("list pending enrichment: %w", err)
		}
		p.HasCover = coverPath != ""
		p.Overrides = decodeStringSlice(overridesJSON)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list pending enrichment: %w", err)
	}
	for i := range out {
		err := tx.QueryRowContext(ctx, `
			SELECT a.name FROM work_authors wa JOIN authors a ON a.id = wa.author_id
			WHERE wa.work_id = ? ORDER BY wa.position ASC LIMIT 1
		`, out[i].ID).Scan(&out[i].PrimaryAuthor)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("pending enrichment author for %s: %w", out[i].ID, err)
		}
		err = tx.QueryRowContext(ctx, `
			SELECT isbn13, isbn10 FROM editions WHERE work_id = ? AND (isbn13 != '' OR isbn10 != '') LIMIT 1
		`, out[i].ID).Scan(&out[i].ISBN13, &out[i].ISBN10)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("pending enrichment edition for %s: %w", out[i].ID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit pending enrichment snapshot: %w", err)
	}
	return out, nil
}

// QueueEnrichment sets a work back to pending so the worker refreshes upstream metadata.
func (s *Store) QueueEnrichment(ctx context.Context, workID string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE works SET enrichment_status = 'pending', enrichment_error = '', enrichment_generation = enrichment_generation + 1, updated_at = ? WHERE id = ?`, s.now().UnixMilli(), workID)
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
	return nil
}

// ApplyEnrichment merges fetched metadata into a work without overwriting locked manual overrides.
// It returns true only if the matching pending generation was committed.
func (s *Store) ApplyEnrichment(ctx context.Context, pending PendingWork, cand *CandidateBook, coverFile string, enrichErr string) (bool, error) {
	workID := pending.ID
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	// Claim the matching pending generation before changing any catalog data.
	status := "complete"
	if enrichErr != "" {
		status = "failed"
	}
	res, err := tx.ExecContext(ctx, `UPDATE works SET enrichment_status = ?, enrichment_error = ?, updated_at = ?
		WHERE id = ? AND enrichment_status = 'pending' AND enrichment_generation = ?`,
		status, enrichErr, s.now().UnixMilli(), workID, pending.Generation)
	if err != nil {
		return false, fmt.Errorf("claim enrichment result for %s: %w", workID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 0 {
		var exists int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM works WHERE id = ?`, workID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return false, ErrNotFound
		}
		if err != nil {
			return false, fmt.Errorf("check enrichment target %s: %w", workID, err)
		}
		return false, nil
	}
	if cand != nil || coverFile != "" {
		if err := s.applyCatalogEnrichmentTx(ctx, tx, workID, cand, coverFile); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) applyCatalogEnrichmentTx(ctx context.Context, tx *sql.Tx, workID string, cand *CandidateBook, coverFile string) error {

	work, err := loadCatalogTx(ctx, tx, workID)
	if err != nil {
		return err
	}
	if cand != nil {
		work.fillFields(cand)
		if err := s.fillRelationshipsTx(ctx, tx, workID, work.overrides, cand); err != nil {
			return err
		}
		if err := fillEditionTx(ctx, tx, workID, work.overrides, cand); err != nil {
			return err
		}
	}
	if coverFile != "" {
		work.cover = filepath.Base(coverFile)
	}
	_, err = tx.ExecContext(ctx, `
		UPDATE works SET description = ?, first_published_year = ?, openlibrary_work_key = ?, hardcover_book_id = ?,
			cover_path = ?
		WHERE id = ?
	`, work.description, work.year, work.olKey, work.hcID, work.cover, workID)
	if err != nil {
		return err
	}
	return s.rebuildFTSTx(ctx, tx, workID)
}
