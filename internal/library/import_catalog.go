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
// one when the input carries edition data. editionAdded reports a new edition
// row; seriesAdded reports a series seeded onto a matched work via FillMissing.
func (s *Store) resolveEditionTx(ctx context.Context, tx *sql.Tx, workID string, match workMatch, in CreateWorkInput, id editionIdentity, title string, now int64) (editionID string, editionAdded, seriesAdded bool, err error) {
	identified := id.isbn10 != "" || id.isbn13 != "" || id.asin != ""
	editionID = match.editionID
	pages := in.PageCount
	if match.workID != "" && in.FillMissing {
		var pageLocked bool
		if editionID, seriesAdded, pageLocked, err = s.seedMatchedCatalogTx(ctx, tx, match, in, identified); err != nil {
			return "", false, false, err
		}
		if pageLocked {
			pages = nil
		}
	}
	if editionID != "" || !wantsNewEdition(in, identified) {
		return editionID, false, seriesAdded, nil
	}
	editionID = db.NewID()
	_, err = tx.ExecContext(ctx, `
		INSERT INTO editions (id, work_id, isbn10, isbn13, asin, format, title, publisher, published_year, page_count, language, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, editionID, workID, id.isbn10, id.isbn13, id.asin, NormalizeFormat(in.Format), title, strings.TrimSpace(in.Publisher), editionYear(in), pages, strings.TrimSpace(in.Language), now)
	if err != nil {
		return "", false, false, fmt.Errorf("insert edition: %w", err)
	}
	return editionID, true, seriesAdded, nil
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

// seedMatchedCatalogTx fills empty, unlocked catalog fields (including series
// when none exist and `series` is unlocked) on an existing work and returns the
// edition to attach to, whether a series row was seeded, and whether
// page_count is manually locked. An empty edition ID means a new edition may
// be needed; identifierless matches reuse the oldest edition of the same
// audiobook/non-audiobook class so retries do not add duplicates.
func (s *Store) seedMatchedCatalogTx(ctx context.Context, tx *sql.Tx, match workMatch, in CreateWorkInput, identified bool) (string, bool, bool, error) {
	work, err := loadCatalogTx(ctx, tx, match.workID)
	if err != nil {
		return "", false, false, fmt.Errorf("load matched work: %w", err)
	}
	pageLocked := work.overrides["page_count"]
	seriesAdded, err := s.seedMatchedSeriesTx(ctx, tx, match.workID, work.overrides, in.SeriesName, in.SeriesPosition)
	if err != nil {
		return "", false, false, err
	}
	if !work.overrides["first_published_year"] && !work.year.Valid && in.FirstPublishedYear != nil {
		if _, err := tx.ExecContext(ctx, `UPDATE works SET first_published_year = ?, updated_at = ? WHERE id = ?`,
			*in.FirstPublishedYear, s.now().UnixMilli(), match.workID); err != nil {
			return "", false, false, fmt.Errorf("seed work year: %w", err)
		}
	}
	editionID := match.editionID
	format := NormalizeFormat(in.Format)
	if editionID == "" && !identified {
		if editionID, err = matchedEditionIDTx(ctx, tx, match.workID, format); err != nil {
			return "", false, false, err
		}
	}
	if editionID == "" {
		return "", seriesAdded, pageLocked, nil
	}
	var pages *int
	if !pageLocked {
		pages = in.PageCount
	}
	_, err = tx.ExecContext(ctx, `UPDATE editions SET
		format = CASE WHEN format IN ('', 'unknown') THEN ? ELSE format END,
		page_count = COALESCE(page_count, ?),
		publisher = CASE WHEN publisher = '' THEN ? ELSE publisher END,
		published_year = COALESCE(published_year, ?)
		WHERE id = ?`,
		format, pages, strings.TrimSpace(in.Publisher), editionYear(in), editionID)
	if err != nil {
		return "", false, false, fmt.Errorf("seed edition: %w", err)
	}
	return editionID, seriesAdded, pageLocked, nil
}

func matchedEditionIDTx(ctx context.Context, tx *sql.Tx, workID, format string) (string, error) {
	op := "!="
	if format == "audiobook" {
		op = "="
	}
	query := `SELECT id FROM editions WHERE work_id = ? AND format ` + op + ` 'audiobook' ORDER BY created_at ASC, id ASC LIMIT 1`
	var editionID string
	err := tx.QueryRowContext(ctx, query, workID).Scan(&editionID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("load matched edition: %w", err)
	}
	return editionID, nil
}

func (s *Store) seedMatchedSeriesTx(ctx context.Context, tx *sql.Tx, workID string, overrides map[string]bool, name string, pos *float64) (bool, error) {
	if overrides["series"] || NormalizeText(name) == "" {
		return false, nil
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_series WHERE work_id = ?`, workID).Scan(&count); err != nil {
		return false, fmt.Errorf("count work series: %w", err)
	}
	if count != 0 {
		return false, nil
	}
	if err := s.attachSeriesTx(ctx, tx, workID, name, pos); err != nil {
		return false, fmt.Errorf("seed work series: %w", err)
	}
	return true, nil
}
