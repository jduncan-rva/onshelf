package library

import (
	"context"
	"database/sql"
)

const visibleWorkIDs = `SELECT w.id FROM works w WHERE ` + visibleWork

// ExportWorks returns a consistent point-in-time snapshot of full details for
// every work visible to userID (caller-owned copy, caller user_books, read_runs
// or Up Next entry), ordered by sort title and id. Personal state is loaded for
// the caller only.
func (s *Store) ExportWorks(ctx context.Context, userID string) ([]WorkDetail, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	out, err := loadExportWorks(ctx, tx, userID)
	if err != nil || len(out) == 0 {
		return out, err
	}
	byID := make(map[string]*WorkDetail, len(out))
	for i := range out {
		byID[out[i].ID] = &out[i]
	}
	if err := loadExportCatalog(ctx, tx, userID, byID); err != nil {
		return nil, err
	}
	if err := loadExportState(ctx, tx, userID, byID); err != nil {
		return nil, err
	}
	for i := range out {
		finalizeExportWork(&out[i])
	}
	return out, nil
}

func visibleArgs(userID string) []any {
	return []any{userID, userID, userID, userID}
}

func loadExportWorks(ctx context.Context, tx *sql.Tx, userID string) ([]WorkDetail, error) {
	out := make([]WorkDetail, 0)
	args := append([]any{userID}, visibleArgs(userID)...)
	err := eachTxRow(ctx, tx, `
		SELECT w.id, w.title, w.sort_title, w.description, w.first_published_year,
		       w.openlibrary_work_key, w.hardcover_book_id, w.cover_path,
		       w.metadata_overrides_json, w.enrichment_status, w.enrichment_error,
		       w.index_tags_status, w.index_tags_error, w.updated_at,
		       w.genres_json, w.index_tags_json,
		       (SELECT position FROM user_up_next WHERE work_id = w.id AND user_id = ?),
		       `+canonicalPagesSQL+`, `+canonicalDurationSQL+`
		FROM works w
		WHERE `+visibleWork+`
		ORDER BY w.sort_title, w.id
	`, args, func(rows *sql.Rows) error {
		var d WorkDetail
		var coverPath, overridesJSON, genresJSON, indexTagsJSON string
		if err := rows.Scan(
			&d.ID, &d.Title, &d.SortTitle, &d.Description, &d.FirstPublishedYear,
			&d.OpenLibraryWorkKey, &d.HardcoverBookID, &coverPath,
			&overridesJSON, &d.EnrichmentStatus, &d.EnrichmentError,
			&d.IndexTagsStatus, &d.IndexTagsError, &d.UpdatedAt,
			&genresJSON, &indexTagsJSON, &d.UpNextPosition,
			&d.PageCount, &d.DurationSeconds,
		); err != nil {
			return err
		}
		initExportWork(&d, userID, coverPath, overridesJSON, genresJSON, indexTagsJSON)
		out = append(out, d)
		return nil
	})
	return out, err
}

func initExportWork(d *WorkDetail, userID, coverPath, overridesJSON, genresJSON, indexTagsJSON string) {
	d.HasCover = coverPath != ""
	if d.HasCover {
		d.CoverURL = "/api/v1/covers/" + d.ID
	}
	d.MetadataOverrides = decodeStringSlice(overridesJSON)
	d.Genres = decodeStringSlice(genresJSON)
	d.IndexTags = decodeStringSlice(indexTagsJSON)
	d.Authors = []AuthorRef{}
	d.Series = []SeriesRef{}
	d.Editions = []Edition{}
	d.Copies = []Copy{}
	d.ReadRuns = []ReadRun{}
	d.ContentWarnings = []ContentWarning{}
	d.DismissedContentWarnings = []DismissedContentWarning{}
	d.UserBook = UserBook{UserID: userID, WorkID: d.ID, Status: "none", Tags: []string{}}
}

func loadExportCatalog(ctx context.Context, tx *sql.Tx, userID string, byID map[string]*WorkDetail) error {
	if err := loadExportAuthors(ctx, tx, userID, byID); err != nil {
		return err
	}
	if err := loadExportSeries(ctx, tx, userID, byID); err != nil {
		return err
	}
	if err := loadExportContentWarnings(ctx, tx, userID, byID); err != nil {
		return err
	}
	if err := loadExportDismissedContentWarnings(ctx, tx, userID, byID); err != nil {
		return err
	}
	return loadExportEditions(ctx, tx, userID, byID)
}

func loadExportContentWarnings(ctx context.Context, tx *sql.Tx, userID string, byID map[string]*WorkDetail) error {
	return eachTxRow(ctx, tx, `
		SELECT id, work_id, openwarnings_id, label, domain, severity, note, source, source_url, created_at, updated_at
		FROM work_content_warnings
		WHERE work_id IN (`+visibleWorkIDs+`)
		ORDER BY work_id, `+contentWarningOrderSQL,
		visibleArgs(userID), func(rows *sql.Rows) error {
			var cw ContentWarning
			if err := rows.Scan(&cw.ID, &cw.WorkID, &cw.WarningID, &cw.Label, &cw.Domain, &cw.Severity, &cw.Note, &cw.Source, &cw.SourceURL, &cw.CreatedAt, &cw.UpdatedAt); err != nil {
				return err
			}
			cw.Origin = ContentWarningOriginLocal
			byID[cw.WorkID].ContentWarnings = append(byID[cw.WorkID].ContentWarnings, cw)
			return nil
		})
}

func loadExportDismissedContentWarnings(ctx context.Context, tx *sql.Tx, userID string, byID map[string]*WorkDetail) error {
	return eachTxRow(ctx, tx, `
		SELECT work_id, warning_id, label, created_at
		FROM work_content_warning_dismissals
		WHERE work_id IN (`+visibleWorkIDs+`)
		ORDER BY work_id, created_at DESC, warning_id ASC`,
		visibleArgs(userID), func(rows *sql.Rows) error {
			var workID string
			var d DismissedContentWarning
			if err := rows.Scan(&workID, &d.WarningID, &d.Label, &d.CreatedAt); err != nil {
				return err
			}
			byID[workID].DismissedContentWarnings = append(byID[workID].DismissedContentWarnings, d)
			return nil
		})
}

func loadExportAuthors(ctx context.Context, tx *sql.Tx, userID string, byID map[string]*WorkDetail) error {
	return eachTxRow(ctx, tx, `
		SELECT wa.work_id, a.id, a.name, wa.role
		FROM work_authors wa
		JOIN authors a ON a.id = wa.author_id
		WHERE wa.work_id IN (`+visibleWorkIDs+`)
		ORDER BY wa.work_id, wa.position ASC
	`, visibleArgs(userID), func(rows *sql.Rows) error {
		var workID string
		var a AuthorRef
		if err := rows.Scan(&workID, &a.ID, &a.Name, &a.Role); err != nil {
			return err
		}
		byID[workID].Authors = append(byID[workID].Authors, a)
		return nil
	})
}

func loadExportSeries(ctx context.Context, tx *sql.Tx, userID string, byID map[string]*WorkDetail) error {
	return eachTxRow(ctx, tx, `
		SELECT ws.work_id, se.id, se.name, ws.position, ws.position_label
		FROM work_series ws
		JOIN series se ON se.id = ws.series_id
		WHERE ws.work_id IN (`+visibleWorkIDs+`)
		ORDER BY ws.work_id, se.name ASC
	`, visibleArgs(userID), func(rows *sql.Rows) error {
		var workID string
		var sr SeriesRef
		if err := rows.Scan(&workID, &sr.ID, &sr.Name, &sr.Position, &sr.PositionLabel); err != nil {
			return err
		}
		if sr.PositionLabel == "" {
			sr.PositionLabel = formatPositionLabel(sr.Position)
		}
		byID[workID].Series = append(byID[workID].Series, sr)
		return nil
	})
}

func loadExportEditions(ctx context.Context, tx *sql.Tx, userID string, byID map[string]*WorkDetail) error {
	return eachTxRow(ctx, tx, `
		SELECT id, work_id, isbn10, isbn13, asin, format, title, publisher, published_year, page_count, duration_seconds, language,
		       ROW_NUMBER() OVER (PARTITION BY work_id ORDER BY
		           (CASE WHEN isbn13 != '' THEN 0 WHEN isbn10 != '' THEN 1 ELSE 2 END),
		           (CASE WHEN page_count IS NOT NULL THEN 0 ELSE 1 END), created_at ASC, id ASC) AS rn
		FROM editions
		WHERE work_id IN (`+visibleWorkIDs+`)
		ORDER BY work_id, created_at ASC
	`, visibleArgs(userID), func(rows *sql.Rows) error {
		var ed Edition
		var rn int
		if err := rows.Scan(&ed.ID, &ed.WorkID, &ed.ISBN10, &ed.ISBN13, &ed.ASIN, &ed.Format, &ed.Title, &ed.Publisher, &ed.PublishedYear, &ed.PageCount, &ed.DurationSeconds, &ed.Language, &rn); err != nil {
			return err
		}
		d := byID[ed.WorkID]
		d.Editions = append(d.Editions, ed)
		if rn == 1 {
			if ed.ISBN13 != "" {
				d.PrimaryISBN = ed.ISBN13
			} else {
				d.PrimaryISBN = ed.ISBN10
			}
		}
		return nil
	})
}

func loadExportState(ctx context.Context, tx *sql.Tx, userID string, byID map[string]*WorkDetail) error {
	if err := loadExportCopies(ctx, tx, userID, byID); err != nil {
		return err
	}
	if userID == "" {
		return nil
	}
	if err := loadExportUserBooks(ctx, tx, userID, byID); err != nil {
		return err
	}
	return loadExportReadRuns(ctx, tx, userID, byID)
}

func loadExportCopies(ctx context.Context, tx *sql.Tx, userID string, byID map[string]*WorkDetail) error {
	args := append(visibleArgs(userID), userID)
	return eachTxRow(ctx, tx, `
		SELECT id, work_id, COALESCE(edition_id, ''), format, quantity, COALESCE(owner_user_id, ''), lent_to, notes, acquired_at, source, audiobookshelf_url, created_at, updated_at
		FROM copies c
		WHERE c.work_id IN (`+visibleWorkIDs+`) AND `+ownedCopy+`
		ORDER BY c.work_id, c.created_at ASC
	`, args, func(rows *sql.Rows) error {
		var c Copy
		if err := rows.Scan(&c.ID, &c.WorkID, &c.EditionID, &c.Format, &c.Quantity, &c.OwnerUserID, &c.LentTo, &c.Notes, &c.AcquiredAt, &c.Source, &c.AudiobookshelfURL, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return err
		}
		byID[c.WorkID].Copies = append(byID[c.WorkID].Copies, c)
		return nil
	})
}

func loadExportUserBooks(ctx context.Context, tx *sql.Tx, userID string, byID map[string]*WorkDetail) error {
	args := append([]any{userID}, visibleArgs(userID)...)
	return eachTxRow(ctx, tx, `
		SELECT ub.work_id, ub.status, ub.rating, ub.reflection, ub.tags_json,
		       ub.impression_json, ub.impression_locked, ub.impression_overflow_json,
		       ub.date_added, ub.updated_at,
		       ie.status, ie.error, ie.updated_at
		FROM user_books ub
		LEFT JOIN impression_extractions ie ON ie.user_id = ub.user_id AND ie.work_id = ub.work_id
		WHERE ub.user_id = ?
		  AND ub.work_id IN (`+visibleWorkIDs+`)
	`, args, func(rows *sql.Rows) error {
		var tagsJSON string
		var impressionJSON, overflowJSON, ieStatus, ieError sql.NullString
		var ieUpdatedAt sql.NullInt64
		book := UserBook{UserID: userID}
		if err := rows.Scan(
			&book.WorkID, &book.Status, &book.Rating, &book.Reflection, &tagsJSON,
			&impressionJSON, &book.ImpressionLocked, &overflowJSON,
			&book.DateAdded, &book.UpdatedAt,
			&ieStatus, &ieError, &ieUpdatedAt,
		); err != nil {
			return err
		}
		book.Tags = decodeStringSlice(tagsJSON)
		if err := decodeImpression(&book, impressionJSON, overflowJSON); err != nil {
			return err
		}
		if ieStatus.Valid {
			book.ImpressionExtraction = &ImpressionExtraction{
				Status:    ieStatus.String,
				Error:     ieError.String,
				UpdatedAt: ieUpdatedAt.Int64,
			}
		}
		byID[book.WorkID].UserBook = book
		return nil
	})
}

func loadExportReadRuns(ctx context.Context, tx *sql.Tx, userID string, byID map[string]*WorkDetail) error {
	args := append([]any{userID}, visibleArgs(userID)...)
	return eachTxRow(ctx, tx, `
		SELECT id, user_id, work_id, COALESCE(edition_id, ''), format, status, started_at, finished_at, pages_read, duration_seconds, source, source_key, created_at
		FROM read_runs
		WHERE user_id = ?
		  AND work_id IN (`+visibleWorkIDs+`)
		ORDER BY work_id, COALESCE(NULLIF(finished_at, ''), NULLIF(started_at, ''), '0000') DESC, created_at DESC
	`, args, func(rows *sql.Rows) error {
		var r ReadRun
		if err := rows.Scan(&r.ID, &r.UserID, &r.WorkID, &r.EditionID, &r.Format, &r.Status, &r.StartedAt, &r.FinishedAt, &r.PagesRead, &r.DurationSeconds, &r.Source, &r.SourceKey, &r.CreatedAt); err != nil {
			return err
		}
		byID[r.WorkID].ReadRuns = append(byID[r.WorkID].ReadRuns, r)
		return nil
	})
}

func finalizeExportWork(d *WorkDetail) {
	applySummaryState(&d.WorkSummary, d.Copies, d.UserBook)
	d.ContentWarningStatus = deriveContentWarningStatus(d.ContentWarnings, nil)
	for _, r := range d.ReadRuns {
		if r.Status == "finished" {
			d.ReadCount++
			d.LastFinishedAt = max(d.LastFinishedAt, r.FinishedAt)
		}
	}
}

// eachTxRow runs query inside tx and calls scan per row, closing the cursor
// before returning so the next query can reuse the single SQLite connection.
func eachTxRow(ctx context.Context, tx *sql.Tx, query string, args []any, scan func(*sql.Rows) error) error {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	for rows.Next() {
		if err := scan(rows); err != nil {
			_ = rows.Close()
			return err
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	return rows.Close()
}
