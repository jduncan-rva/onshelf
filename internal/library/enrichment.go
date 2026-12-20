package library

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
)

func (s *Store) GetCoverPath(ctx context.Context, workID string) (string, error) {
	var file string
	err := s.db.QueryRowContext(ctx, `SELECT cover_path FROM works WHERE id = ?`, workID).Scan(&file)
	if errors.Is(err, sql.ErrNoRows) || file == "" {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	clean := filepath.Base(file)
	full := filepath.Join(s.coversDir, clean)
	if _, err := os.Stat(full); err != nil {
		return "", ErrNotFound
	}
	return full, nil
}

// PendingWork holds the minimal work snapshot needed by the metadata enricher.
type PendingWork struct {
	ID                 string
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
	rows, err := s.db.QueryContext(ctx, `
		SELECT w.id, w.title, w.openlibrary_work_key, w.cover_path, w.cover_source_url, w.metadata_overrides_json
		FROM works w
		WHERE w.enrichment_status = 'pending'
		ORDER BY w.updated_at ASC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingWork
	for rows.Next() {
		var p PendingWork
		var coverPath, overridesJSON string
		if err := rows.Scan(&p.ID, &p.Title, &p.OpenLibraryWorkKey, &coverPath, &p.CoverSourceURL, &overridesJSON); err != nil {
			return nil, err
		}
		p.HasCover = coverPath != ""
		p.Overrides = decodeStringSlice(overridesJSON)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		_ = s.db.QueryRowContext(ctx, `
			SELECT a.name FROM work_authors wa JOIN authors a ON a.id = wa.author_id
			WHERE wa.work_id = ? ORDER BY wa.position ASC LIMIT 1
		`, out[i].ID).Scan(&out[i].PrimaryAuthor)
		_ = s.db.QueryRowContext(ctx, `
			SELECT isbn13, isbn10 FROM editions WHERE work_id = ? AND (isbn13 != '' OR isbn10 != '') LIMIT 1
		`, out[i].ID).Scan(&out[i].ISBN13, &out[i].ISBN10)
	}
	return out, nil
}

// QueueEnrichment sets a work back to pending so the worker refreshes upstream metadata.
func (s *Store) QueueEnrichment(ctx context.Context, workID string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE works SET enrichment_status = 'pending', enrichment_error = '', updated_at = ? WHERE id = ?`, s.now().UnixMilli(), workID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ApplyEnrichment merges fetched metadata into a work without overwriting locked manual overrides.
func (s *Store) ApplyEnrichment(ctx context.Context, workID string, cand *CandidateBook, coverFile string, enrichErr string) error {
	if enrichErr != "" && cand == nil && coverFile == "" {
		_, err := s.db.ExecContext(ctx, `UPDATE works SET enrichment_status = 'failed', enrichment_error = ?, updated_at = ? WHERE id = ?`, enrichErr, s.now().UnixMilli(), workID)
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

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
			cover_path = ?, enrichment_status = 'complete', enrichment_error = '', updated_at = ?
		WHERE id = ?
	`, work.description, work.year, work.olKey, work.hcID, work.cover, s.now().UnixMilli(), workID)
	if err != nil {
		return err
	}
	if err := s.rebuildFTSTx(ctx, tx, workID); err != nil {
		return err
	}
	return tx.Commit()
}
