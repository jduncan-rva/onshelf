package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/db"
)

type editionIdentity struct{ isbn10, isbn13, asin string }

// resolveEditionTx returns the edition for a matched or created work, inserting
// one when the input carries edition data; added reports a new edition row.
func (s *Store) resolveEditionTx(ctx context.Context, tx *sql.Tx, workID string, match workMatch, in CreateWorkInput, id editionIdentity, title string, now int64) (string, bool, error) {
	identified := id.isbn10 != "" || id.isbn13 != "" || id.asin != ""
	editionID := match.editionID
	if match.workID != "" && in.FillMissing {
		var err error
		if editionID, err = s.seedMatchedCatalogTx(ctx, tx, match, in, identified); err != nil {
			return "", false, err
		}
	}
	if editionID != "" || !wantsNewEdition(in, identified) {
		return editionID, false, nil
	}
	editionID = db.NewID()
	_, err := tx.ExecContext(ctx, `
		INSERT INTO editions (id, work_id, isbn10, isbn13, asin, format, title, publisher, published_year, page_count, language, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, editionID, workID, id.isbn10, id.isbn13, id.asin, NormalizeFormat(in.Format), title, strings.TrimSpace(in.Publisher), editionYear(in), in.PageCount, strings.TrimSpace(in.Language), now)
	if err != nil {
		return "", false, fmt.Errorf("insert edition: %w", err)
	}
	return editionID, true, nil
}

// wantsNewEdition reports whether creation input carries edition data. Importers
// (FillMissing) also create identifierless editions for format/year-only rows.
func wantsNewEdition(in CreateWorkInput, identified bool) bool {
	if identified || in.PageCount != nil || strings.TrimSpace(in.Publisher) != "" {
		return true
	}
	return in.FillMissing && (in.EditionPublishedYear != nil || NormalizeFormat(in.Format) != "unknown")
}

func editionYear(in CreateWorkInput) *int {
	if in.EditionPublishedYear != nil {
		return in.EditionPublishedYear
	}
	return in.FirstPublishedYear
}

// seedMatchedCatalogTx fills empty, unlocked catalog fields on an existing work
// and returns the edition to attach to: the identifier-matched edition, or the
// oldest edition when the input has no identifier (so retries reuse it rather
// than adding identifierless editions). Empty means a new edition may be needed.
func (s *Store) seedMatchedCatalogTx(ctx context.Context, tx *sql.Tx, match workMatch, in CreateWorkInput, identified bool) (string, error) {
	work, err := loadCatalogTx(ctx, tx, match.workID)
	if err != nil {
		return "", fmt.Errorf("load matched work: %w", err)
	}
	if !work.overrides["first_published_year"] && !work.year.Valid && in.FirstPublishedYear != nil {
		if _, err := tx.ExecContext(ctx, `UPDATE works SET first_published_year = ?, updated_at = ? WHERE id = ?`,
			*in.FirstPublishedYear, s.now().UnixMilli(), match.workID); err != nil {
			return "", fmt.Errorf("seed work year: %w", err)
		}
	}
	editionID := match.editionID
	if editionID == "" && !identified {
		err := tx.QueryRowContext(ctx, `SELECT id FROM editions WHERE work_id = ? ORDER BY created_at ASC, id ASC LIMIT 1`, match.workID).Scan(&editionID)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		if err != nil {
			return "", fmt.Errorf("load matched edition: %w", err)
		}
	}
	if editionID == "" {
		return "", nil
	}
	var pages *int
	if !work.overrides["page_count"] {
		pages = in.PageCount
	}
	_, err = tx.ExecContext(ctx, `UPDATE editions SET
		format = CASE WHEN format IN ('', 'unknown') THEN ? ELSE format END,
		page_count = COALESCE(page_count, ?),
		publisher = CASE WHEN publisher = '' THEN ? ELSE publisher END,
		published_year = COALESCE(published_year, ?)
		WHERE id = ?`,
		NormalizeFormat(in.Format), pages, strings.TrimSpace(in.Publisher), editionYear(in), editionID)
	if err != nil {
		return "", fmt.Errorf("seed edition: %w", err)
	}
	return editionID, nil
}
