package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/db"
)

type catalogWork struct {
	title, description, olKey, cover string
	year, hcID                       sql.NullInt64
	overrides                        map[string]bool
}

func loadCatalogTx(ctx context.Context, tx *sql.Tx, workID string) (catalogWork, error) {
	var work catalogWork
	var raw string
	err := tx.QueryRowContext(ctx, `
		SELECT title, description, first_published_year, openlibrary_work_key, hardcover_book_id, cover_path, metadata_overrides_json
		FROM works WHERE id = ?
	`, workID).Scan(&work.title, &work.description, &work.year, &work.olKey, &work.hcID, &work.cover, &raw)
	if err != nil {
		return work, err
	}
	var keys []string
	if err := json.Unmarshal([]byte(raw), &keys); err != nil {
		return work, fmt.Errorf("decode overrides: %w", err)
	}
	work.overrides = make(map[string]bool, len(keys))
	for _, key := range keys {
		work.overrides[key] = true
	}
	return work, nil
}

func (s *Store) saveOverridesTx(ctx context.Context, tx *sql.Tx, workID string, overrides map[string]bool) error {
	keys := make([]string, 0, len(overrides))
	for key := range overrides {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	_, err := tx.ExecContext(ctx, `UPDATE works SET metadata_overrides_json = ?, updated_at = ?, enrichment_generation = enrichment_generation + CASE WHEN enrichment_status = 'pending' THEN 1 ELSE 0 END WHERE id = ?`, encodeStringSlice(keys), s.now().UnixMilli(), workID)
	return err
}

func (s *Store) replaceAuthorsTx(ctx context.Context, tx *sql.Tx, workID string, authors []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM work_authors WHERE work_id = ?`, workID); err != nil {
		return err
	}
	for idx, name := range authors {
		aid, err := s.upsertAuthorTx(ctx, tx, name)
		if err != nil {
			return err
		}
		if aid == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO work_authors (work_id, author_id, role, position)
			VALUES (?, ?, 'author', ?) ON CONFLICT(work_id, author_id, role) DO NOTHING`, workID, aid, idx); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) attachSeriesTx(ctx context.Context, tx *sql.Tx, workID, name string, position *float64) error {
	_, err := s.attachSeriesWithLabelTx(ctx, tx, workID, name, position, "")
	return err
}

func (s *Store) attachSeriesWithLabelTx(ctx context.Context, tx *sql.Tx, workID, name string, position *float64, positionLabel string) (bool, error) {
	sid, err := s.upsertSeriesTx(ctx, tx, name)
	if err != nil || sid == "" {
		return false, err
	}
	label := strings.TrimSpace(positionLabel)
	if label == "" {
		label = formatPositionLabel(position)
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO work_series (work_id, series_id, position, position_label)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(work_id, series_id) DO UPDATE SET
			position = COALESCE(excluded.position, work_series.position),
			position_label = CASE WHEN excluded.position_label != '' THEN excluded.position_label ELSE work_series.position_label END
	`, workID, sid, position, label)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func hasNamedSeries(series []AudiobookSeriesInput) bool {
	for _, entry := range series {
		if NormalizeText(entry.Name) != "" {
			return true
		}
	}
	return false
}

func workSeriesLockedTx(ctx context.Context, tx *sql.Tx, workID string) (bool, error) {
	var rawOverrides string
	if err := tx.QueryRowContext(ctx, `SELECT metadata_overrides_json FROM works WHERE id = ?`, workID).Scan(&rawOverrides); err != nil {
		return false, fmt.Errorf("load work overrides: %w", err)
	}
	var overrides []string
	if err := json.Unmarshal([]byte(rawOverrides), &overrides); err != nil {
		return false, fmt.Errorf("decode overrides: %w", err)
	}
	return slices.Contains(overrides, "series"), nil
}

func (s *Store) backfillWorkSeriesTx(ctx context.Context, tx *sql.Tx, workID string, series []AudiobookSeriesInput, now int64) (bool, error) {
	if !hasNamedSeries(series) {
		return false, nil
	}
	locked, err := workSeriesLockedTx(ctx, tx, workID)
	if err != nil || locked {
		return false, err
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_series WHERE work_id = ?`, workID).Scan(&count); err != nil {
		return false, fmt.Errorf("count work series for backfill: %w", err)
	}
	if count > 0 {
		return false, nil
	}
	inserted := false
	for _, entry := range series {
		ok, err := s.attachSeriesWithLabelTx(ctx, tx, workID, entry.Name, entry.Position, entry.PositionLabel)
		if err != nil {
			return false, fmt.Errorf("backfill work series: %w", err)
		}
		inserted = inserted || ok
	}
	if !inserted {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE works SET updated_at = ? WHERE id = ?`, now, workID); err != nil {
		return false, fmt.Errorf("update work timestamp after series backfill: %w", err)
	}
	if err := s.rebuildFTSTx(ctx, tx, workID); err != nil {
		return false, fmt.Errorf("rebuild catalog fts after series backfill: %w", err)
	}
	return true, nil
}

func (s *Store) recomputeNormalizedKeyTx(ctx context.Context, tx *sql.Tx, workID string) error {
	var title, primaryAuthor string
	err := tx.QueryRowContext(ctx, `
		SELECT w.title, COALESCE((SELECT a.name FROM work_authors wa JOIN authors a ON a.id = wa.author_id
			WHERE wa.work_id = w.id ORDER BY wa.position LIMIT 1), '')
		FROM works w WHERE w.id = ?
	`, workID).Scan(&title, &primaryAuthor)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE works SET normalized_key = ? WHERE id = ?`, WorkNormalizedKey(title, primaryAuthor), workID)
	return err
}

func (s *Store) editWorkFieldsTx(ctx context.Context, tx *sql.Tx, workID string, work *catalogWork, in UpdateWorkInput) error {
	if in.Title != nil {
		work.title = strings.TrimSpace(*in.Title)
		if work.title == "" {
			return fmt.Errorf("%w: title cannot be empty", ErrInvalidInput)
		}
		work.overrides["title"] = true
		if _, err := tx.ExecContext(ctx, `UPDATE works SET title = ?, sort_title = ? WHERE id = ?`, work.title, SortTitle(work.title), workID); err != nil {
			return err
		}
	}
	if in.Description != nil {
		work.overrides["description"] = true
		if _, err := tx.ExecContext(ctx, `UPDATE works SET description = ? WHERE id = ?`, strings.TrimSpace(*in.Description), workID); err != nil {
			return err
		}
	}
	if in.FirstPublishedYear != nil {
		work.overrides["first_published_year"] = true
		if _, err := tx.ExecContext(ctx, `UPDATE works SET first_published_year = ? WHERE id = ?`, *in.FirstPublishedYear, workID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) editRelationshipsTx(ctx context.Context, tx *sql.Tx, workID string, overrides map[string]bool, in UpdateWorkInput) error {
	if in.SetAuthors {
		overrides["authors"] = true
		if err := s.replaceAuthorsTx(ctx, tx, workID, in.Authors); err != nil {
			return err
		}
	}
	if in.Title != nil || in.SetAuthors {
		if err := s.recomputeNormalizedKeyTx(ctx, tx, workID); err != nil {
			return err
		}
	}
	if err := s.editSeriesTx(ctx, tx, workID, overrides, in); err != nil {
		return err
	}
	if err := s.editGenresTx(ctx, tx, workID, overrides, in.Genres); err != nil {
		return err
	}
	return s.editIndexTagsTx(ctx, tx, workID, overrides, in.IndexTags)
}

func (s *Store) editSeriesTx(ctx context.Context, tx *sql.Tx, workID string, overrides map[string]bool, in UpdateWorkInput) error {
	if !in.ClearSeries && in.SeriesName == nil {
		return nil
	}
	overrides["series"] = true
	if _, err := tx.ExecContext(ctx, `DELETE FROM work_series WHERE work_id = ?`, workID); err != nil {
		return err
	}
	if in.ClearSeries {
		return nil
	}
	if strings.TrimSpace(*in.SeriesName) != "" && NormalizeText(*in.SeriesName) == "" {
		return fmt.Errorf("%w: invalid series name", ErrInvalidInput)
	}
	return s.attachSeriesTx(ctx, tx, workID, *in.SeriesName, in.SeriesPosition)
}

func normalizeEditedISBN(raw string) (isbn10, isbn13 string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", nil
	}
	i10, i13, ok := NormalizeISBN(trimmed)
	if !ok {
		return "", "", fmt.Errorf("%w: invalid ISBN %q", ErrInvalidInput, trimmed)
	}
	return i10, i13, nil
}

func checkISBNConflictTx(ctx context.Context, tx *sql.Tx, excludeEditionID, isbn10, isbn13 string) error {
	if isbn10 == "" && isbn13 == "" {
		return nil
	}
	var existing13 string
	err := tx.QueryRowContext(ctx, `
		SELECT isbn13 FROM editions
		WHERE id != ? AND ((? != '' AND isbn13 = ?) OR (? != '' AND isbn10 = ?))
		LIMIT 1
	`, excludeEditionID, isbn13, isbn13, isbn10, isbn10).Scan(&existing13)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	conflict := isbn13
	if conflict == "" || existing13 != isbn13 {
		conflict = isbn10
	}
	return conflictError(fmt.Sprintf("ISBN %s is already assigned to another edition", conflict))
}

func prepareEditedISBNTx(ctx context.Context, tx *sql.Tx, excludeEditionID, raw, old10, old13 string) (i10, i13 string, changed bool, err error) {
	i10, i13, err = normalizeEditedISBN(raw)
	if err != nil {
		return "", "", false, err
	}
	changed = (i10 != "" || i13 != "") && (i10 != old10 || i13 != old13)
	if changed {
		if err := checkISBNConflictTx(ctx, tx, excludeEditionID, i10, i13); err != nil {
			return "", "", false, err
		}
	}
	return i10, i13, changed, nil
}

var (
	errInvalidPageCount   = fmt.Errorf("%w: page count must be positive", ErrInvalidInput)
	errAudioOnlyPageCount = fmt.Errorf("%w: cannot set a positive page count on a work with only audiobook editions", ErrInvalidInput)
)

// editEditionTx edits the oldest edition for ISBN/format changes and targets
// the canonical non-audiobook edition for positive page_count edits, rejecting
// zero or negative counts with ErrInvalidInput. It returns the edited edition
// ID when it now carries a non-empty ISBN different from the stored one (""
// otherwise).
func (s *Store) editEditionTx(ctx context.Context, tx *sql.Tx, workID string, work catalogWork, in UpdateWorkInput) (string, error) {
	if in.PageCount == nil && in.ISBN == nil && in.Format == nil {
		return "", nil
	}
	if in.PageCount != nil {
		if *in.PageCount <= 0 {
			return "", errInvalidPageCount
		}
		work.overrides["page_count"] = true
	}
	var edID, old10, old13 string
	err := tx.QueryRowContext(ctx, `SELECT id, isbn10, isbn13 FROM editions WHERE work_id = ? ORDER BY created_at ASC LIMIT 1`, workID).Scan(&edID, &old10, &old13)
	if errors.Is(err, sql.ErrNoRows) {
		return s.insertEditedEditionTx(ctx, tx, workID, work.title, in)
	}
	if err != nil {
		return "", err
	}
	changed, err := updatePrimaryEditionTx(ctx, tx, edID, old10, old13, in)
	if err != nil {
		return "", err
	}
	if in.PageCount != nil {
		if err := updateCanonicalPageCountTx(ctx, tx, workID, *in.PageCount); err != nil {
			return "", err
		}
	}
	if !changed {
		return "", nil
	}
	return edID, nil
}

func updatePrimaryEditionTx(ctx context.Context, tx *sql.Tx, edID, old10, old13 string, in UpdateWorkInput) (bool, error) {
	var i10, i13, format *string
	changed := false
	if in.ISBN != nil {
		a, b, ch, err := prepareEditedISBNTx(ctx, tx, edID, *in.ISBN, old10, old13)
		if err != nil {
			return false, err
		}
		i10, i13, changed = &a, &b, ch
	}
	if in.Format != nil {
		f := NormalizeFormat(*in.Format)
		format = &f
	}
	if i10 == nil && i13 == nil && format == nil {
		return false, nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE editions SET isbn10 = COALESCE(?, isbn10),
		isbn13 = COALESCE(?, isbn13), format = COALESCE(?, format) WHERE id = ?`,
		i10, i13, format, edID)
	return changed, err
}

func updateCanonicalPageCountTx(ctx context.Context, tx *sql.Tx, workID string, pages int) error {
	var targetID string
	err := tx.QueryRowContext(ctx, `
		SELECT e.id FROM editions e
		WHERE e.work_id = ? AND e.format != 'audiobook'
		ORDER BY (CASE WHEN e.page_count > 0 THEN 0 ELSE 1 END), `+canonicalPageOrderSQL+`
		LIMIT 1
	`, workID).Scan(&targetID)
	if errors.Is(err, sql.ErrNoRows) {
		return errAudioOnlyPageCount
	}
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE editions SET page_count = ? WHERE id = ?`, pages, targetID)
	return err
}

func (s *Store) insertEditedEditionTx(ctx context.Context, tx *sql.Tx, workID, title string, in UpdateWorkInput) (string, error) {
	var i10, i13 string
	if in.ISBN != nil {
		var err error
		i10, i13, _, err = prepareEditedISBNTx(ctx, tx, "", *in.ISBN, "", "")
		if err != nil {
			return "", err
		}
	}
	format := "unknown"
	if in.Format != nil {
		format = NormalizeFormat(*in.Format)
	}
	if in.PageCount != nil && format == "audiobook" {
		return "", errAudioOnlyPageCount
	}
	edID := db.NewID()
	_, err := tx.ExecContext(ctx, `
		INSERT INTO editions (id, work_id, isbn10, isbn13, format, title, page_count, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`, edID, workID, i10, i13, format, title, in.PageCount, s.now().UnixMilli())
	if err != nil || (i10 == "" && i13 == "") {
		return "", err
	}
	return edID, nil
}

// ISBNPlaceholderTitle returns the temporary title assigned to a work created
// from a bare ISBN until background enrichment supplies the real title.
func ISBNPlaceholderTitle(isbn string) string {
	return "ISBN " + strings.TrimSpace(isbn)
}

func isISBNPlaceholderTitle(title string) bool {
	rest, ok := strings.CutPrefix(title, "ISBN ")
	if !ok {
		return false
	}
	i10, i13, valid := NormalizeISBN(rest)
	return valid && (rest == i13 || (i10 != "" && rest == i10))
}

func (work *catalogWork) fillFields(cand *CandidateBook) bool {
	titleChanged := false
	if candTitle := strings.TrimSpace(cand.Title); candTitle != "" && !work.overrides["title"] && isISBNPlaceholderTitle(work.title) {
		work.title = candTitle
		titleChanged = true
	}
	if !work.overrides["description"] && work.description == "" {
		work.description = cand.Description
	}
	if !work.overrides["first_published_year"] && !work.year.Valid && cand.FirstPublishedYear != nil {
		work.year = sql.NullInt64{Int64: int64(*cand.FirstPublishedYear), Valid: true}
	}
	if work.olKey == "" {
		work.olKey = cand.OpenLibraryWorkKey
	}
	if !work.hcID.Valid && cand.HardcoverBookID != nil {
		work.hcID = sql.NullInt64{Int64: int64(*cand.HardcoverBookID), Valid: true}
	}
	return titleChanged
}

func (s *Store) fillRelationshipsTx(ctx context.Context, tx *sql.Tx, workID string, overrides map[string]bool, cand *CandidateBook) (bool, error) {
	var authorsChanged, seriesChanged bool
	var err error
	if !overrides["authors"] && slices.ContainsFunc(cand.Authors, func(name string) bool { return NormalizeText(name) != "" }) {
		authorsChanged, err = s.fillAuthorsTx(ctx, tx, workID, cand.Authors)
		if err != nil {
			return false, err
		}
	}
	if !overrides["series"] && cand.SeriesName != "" {
		seriesChanged, err = s.fillSeriesTx(ctx, tx, workID, cand)
		if err != nil {
			return false, err
		}
	}
	genresChanged, err := s.fillGenresTx(ctx, tx, workID, overrides, cand.Genres)
	return authorsChanged || seriesChanged || genresChanged, err
}

func (s *Store) fillSeriesTx(ctx context.Context, tx *sql.Tx, workID string, cand *CandidateBook) (bool, error) {
	var exists bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM work_series WHERE work_id = ?)`, workID).Scan(&exists)
	if err != nil || exists {
		return false, err
	}
	return s.attachSeriesWithLabelTx(ctx, tx, workID, cand.SeriesName, cand.SeriesPosition, "")
}

func (s *Store) fillAuthorsTx(ctx context.Context, tx *sql.Tx, workID string, authors []string) (bool, error) {
	var exists bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM work_authors WHERE work_id = ?)`, workID).Scan(&exists)
	if err != nil || exists {
		return false, err
	}
	if err := s.replaceAuthorsTx(ctx, tx, workID, authors); err != nil {
		return false, err
	}
	return true, s.recomputeNormalizedKeyTx(ctx, tx, workID)
}

// fillEditionTx fills a missing page count on the edition that was looked up.
func fillEditionTx(ctx context.Context, tx *sql.Tx, workID, editionID string, overrides map[string]bool, cand *CandidateBook) (bool, error) {
	if overrides["page_count"] || cand.PageCount == nil || editionID == "" {
		return false, nil
	}
	return rowsChanged(tx.ExecContext(ctx, `UPDATE editions SET page_count = ? WHERE id = ? AND work_id = ? AND page_count IS NULL`,
		*cand.PageCount, editionID, workID))
}

func rowsChanged(res sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
