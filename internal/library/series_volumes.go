package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const maxTrailingSeriesVolumes = 3

// attachMissingVolumes batch-loads enriched series_volumes for each series and
// keeps only interior gaps (in MissingPositions) plus up to three trailing
// volumes above the caller's highest visible integer position.
func (s *Store) attachMissingVolumes(ctx context.Context, series []SeriesDetail) error {
	if len(series) == 0 {
		return nil
	}
	byID := make(map[string]*SeriesDetail, len(series))
	ids := make([]string, len(series))
	for i := range series {
		ids[i] = series[i].ID
		byID[series[i].ID] = &series[i]
		series[i].MissingVolumes = make([]MissingSeriesVolume, 0)
	}
	volsBySeries := make(map[string][]MissingSeriesVolume)
	for start := 0; start < len(ids); start += summaryBatchSize {
		batch := ids[start:min(start+summaryBatchSize, len(ids))]
		in, args := idList(batch)
		err := s.eachRow(ctx, `
			SELECT series_id, position, title, authors_json, isbn10, isbn13,
			       COALESCE(cover_url, ''), first_published_year
			FROM series_volumes
			WHERE series_id IN (`+in+`)
			ORDER BY series_id ASC, position ASC
		`, args, func(rows *sql.Rows) error {
			var seriesID, authorsJSON, isbn10, isbn13 string
			var vol MissingSeriesVolume
			if err := rows.Scan(&seriesID, &vol.Position, &vol.Title, &authorsJSON, &isbn10, &isbn13, &vol.CoverURL, &vol.FirstPublishedYear); err != nil {
				return err
			}
			vol.Authors = decodeStringSlice(authorsJSON)
			vol.ISBN = isbn13
			if vol.ISBN == "" {
				vol.ISBN = isbn10
			}
			volsBySeries[seriesID] = append(volsBySeries[seriesID], vol)
			return nil
		})
		if err != nil {
			return fmt.Errorf("load series volumes: %w", err)
		}
	}
	for id, sd := range byID {
		sd.MissingVolumes = missingSeriesVolumes(sd.Entries, sd.MissingPositions, volsBySeries[id])
	}
	return nil
}

func missingSeriesVolumes(entries []SeriesEntry, missingPositions []int, volumes []MissingSeriesVolume) []MissingSeriesVolume {
	if len(volumes) == 0 {
		return make([]MissingSeriesVolume, 0)
	}
	missing := make(map[int]bool, len(missingPositions))
	for _, pos := range missingPositions {
		missing[pos] = true
	}
	var maxPosition int64
	for _, entry := range entries {
		if entry.Position == nil {
			continue
		}
		if pos, ok := wholePosition(*entry.Position); ok {
			maxPosition = max(maxPosition, pos)
		}
	}
	out := make([]MissingSeriesVolume, 0)
	trailing := 0
	for _, vol := range volumes {
		if missing[vol.Position] {
			vol.Trailing = false
			out = append(out, vol)
		} else if int64(vol.Position) > maxPosition && trailing < maxTrailingSeriesVolumes {
			vol.Trailing = true
			out = append(out, vol)
			trailing++
		}
	}
	return out
}

// WishlistSeriesVolume commits an enriched series_volumes row for a series
// visible to the caller as an unowned TBR work (preserving any existing
// non-none status and locked series memberships on matched works).
func (s *Store) WishlistSeriesVolume(ctx context.Context, userID, seriesID string, position int) (*WorkDetail, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, fmt.Errorf("%w: user_id is required", ErrInvalidInput)
	}
	if strings.TrimSpace(seriesID) == "" || position < 1 {
		return nil, ErrNotFound
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	in, bibliography, err := loadWishlistVolume(ctx, tx, userID, seriesID, position)
	if err != nil {
		return nil, err
	}
	res, err := s.commitWorkTx(ctx, tx, userID, in)
	if err != nil {
		return nil, err
	}
	if err := bibliography.preserveReady(ctx, tx, seriesID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetWork(ctx, userID, res.WorkID)
}

type wishlistBibliographyState struct {
	ready                        bool
	generation, attempts, nextAt int64
	lastError                    string
}

// The membership trigger requeues even when the new member came from the
// bibliography itself. Undo only that one bump to a previously ready series;
// the snapshot and catalog write share a transaction with no intervening refresh.
func (b wishlistBibliographyState) preserveReady(ctx context.Context, tx *sql.Tx, seriesID string) error {
	if !b.ready {
		return nil
	}
	_, err := tx.ExecContext(ctx, `
		UPDATE series SET bibliography_status = 'ready', bibliography_generation = ?,
		    bibliography_attempts = ?, bibliography_next_at = ?, bibliography_error = ?
		WHERE id = ? AND bibliography_status = 'pending' AND bibliography_generation = ?
	`, b.generation, b.attempts, b.nextAt, b.lastError, seriesID, b.generation+1)
	if err != nil {
		return fmt.Errorf("preserve ready series bibliography: %w", err)
	}
	return nil
}

func loadWishlistVolume(ctx context.Context, tx *sql.Tx, userID, seriesID string, position int) (CreateWorkInput, wishlistBibliographyState, error) {
	var bibliography wishlistBibliographyState
	var seriesName, title, authorsJSON, isbn10, isbn13, coverURL, hcID, olKey string
	var year *int
	err := tx.QueryRowContext(ctx, `
		SELECT se.name, sv.title, sv.authors_json, sv.isbn10, sv.isbn13,
		       COALESCE(sv.cover_url, ''), sv.first_published_year,
		       sv.hardcover_book_id, sv.openlibrary_work_key,
		       se.bibliography_status = 'ready', se.bibliography_generation,
		       se.bibliography_attempts, se.bibliography_next_at, se.bibliography_error
		FROM series se
		JOIN series_volumes sv ON sv.series_id = se.id
		WHERE se.id = ? AND sv.position = ?
		  AND EXISTS (
		      SELECT 1 FROM work_series ws
		      JOIN works w ON w.id = ws.work_id
		      WHERE ws.series_id = se.id AND `+visibleWork+`
		  )
	`, seriesID, position, userID, userID, userID, userID).Scan(
		&seriesName, &title, &authorsJSON, &isbn10, &isbn13, &coverURL, &year, &hcID, &olKey,
		&bibliography.ready, &bibliography.generation, &bibliography.attempts, &bibliography.nextAt, &bibliography.lastError,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return CreateWorkInput{}, bibliography, ErrNotFound
	}
	if err != nil {
		return CreateWorkInput{}, bibliography, fmt.Errorf("load series volume: %w", err)
	}
	isbn := isbn13
	if isbn == "" {
		isbn = isbn10
	}
	pos := float64(position)
	var hardcoverBookID *int
	if id, err := strconv.Atoi(strings.TrimSpace(hcID)); err == nil && id > 0 {
		hardcoverBookID = &id
	}
	return CreateWorkInput{
		Title:              title,
		Authors:            decodeStringSlice(authorsJSON),
		FirstPublishedYear: year,
		OpenLibraryWorkKey: strings.TrimSpace(olKey),
		HardcoverBookID:    hardcoverBookID,
		SeriesName:         seriesName,
		SeriesPosition:     &pos,
		ISBN:               isbn,
		CoverSourceURL:     coverURL,
		Owned:              false,
		Status:             "tbr",
		StatusIfUnset:      true,
		FillMissing:        true,
	}, bibliography, nil
}
