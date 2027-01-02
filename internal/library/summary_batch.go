package library

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// summaryBatchSize bounds the work IDs bound into one IN (...) list, so query
// count grows with batches rather than with individual works.
const summaryBatchSize = 100

// hydrateSummaries fills catalog, ownership and caller-only fields for every
// summary. Repeated work IDs are hydrated once and copied, so a work listed in
// several series costs nothing extra. Callers must close their row cursors
// first: the store uses a single SQLite connection.
func (s *Store) hydrateSummaries(ctx context.Context, userID string, summaries []*WorkSummary) error {
	byID := make(map[string]*WorkSummary, len(summaries))
	ids := make([]string, 0, len(summaries))
	for _, ws := range summaries {
		if _, ok := byID[ws.ID]; !ok {
			byID[ws.ID] = ws
			ids = append(ids, ws.ID)
		}
	}
	for start := 0; start < len(ids); start += summaryBatchSize {
		batch := ids[start:min(start+summaryBatchSize, len(ids))]
		if err := s.hydrateCatalogBatch(ctx, batch, byID); err != nil {
			return err
		}
		if err := s.hydrateStateBatch(ctx, userID, batch, byID); err != nil {
			return err
		}
	}
	for _, ws := range summaries {
		*ws = *byID[ws.ID]
	}
	return nil
}

// hydrateCatalogBatch fills shared catalog fields (cover URL, authors, series,
// genres, primary edition) for the given IDs, all present in byID.
func (s *Store) hydrateCatalogBatch(ctx context.Context, ids []string, byID map[string]*WorkSummary) error {
	in, args := idList(ids)
	for _, id := range ids {
		ws := byID[id]
		ws.CoverURL = ""
		if ws.HasCover {
			ws.CoverURL = "/api/v1/covers/" + ws.ID
		}
		ws.Authors, ws.Series, ws.Genres, ws.IndexTags = []AuthorRef{}, []SeriesRef{}, []string{}, []string{}
		ws.PrimaryISBN, ws.PageCount, ws.DurationSeconds = "", nil, nil
	}
	if err := loadWorkRelationships(ctx, s.eachRow, in, args, func(id string) *WorkSummary {
		return byID[id]
	}); err != nil {
		return err
	}
	return s.hydrateGenresAndEditions(ctx, in, args, byID)
}

type rowsIterator func(ctx context.Context, query string, args []any, scan func(*sql.Rows) error) error

// loadWorkRelationships fills authors and series for the works selected by
// workIDSQL (bound with args). Callers must initialize Authors and Series to
// non-nil empty slices beforehand so empty collections stay arrays.
func loadWorkRelationships(
	ctx context.Context,
	each rowsIterator,
	workIDSQL string,
	args []any,
	summary func(workID string) *WorkSummary,
) error {
	if err := each(ctx, `
		SELECT wa.work_id, a.id, a.name, wa.role
		FROM work_authors wa
		JOIN authors a ON a.id = wa.author_id
		WHERE wa.work_id IN (`+workIDSQL+`)
		ORDER BY wa.work_id, wa.position ASC
	`, args, func(rows *sql.Rows) error {
		var workID string
		var a AuthorRef
		if err := rows.Scan(&workID, &a.ID, &a.Name, &a.Role); err != nil {
			return err
		}
		ws := summary(workID)
		ws.Authors = append(ws.Authors, a)
		return nil
	}); err != nil {
		return err
	}
	return each(ctx, `
		SELECT ws.work_id, se.id, se.name, ws.position, ws.position_label
		FROM work_series ws
		JOIN series se ON se.id = ws.series_id
		WHERE ws.work_id IN (`+workIDSQL+`)
		ORDER BY ws.work_id, se.name ASC
	`, args, func(rows *sql.Rows) error {
		var workID string
		var sr SeriesRef
		if err := rows.Scan(&workID, &sr.ID, &sr.Name, &sr.Position, &sr.PositionLabel); err != nil {
			return err
		}
		if sr.PositionLabel == "" {
			sr.PositionLabel = formatPositionLabel(sr.Position)
		}
		ws := summary(workID)
		ws.Series = append(ws.Series, sr)
		return nil
	})
}

// primaryEditionRankSQL is the single primary-edition rule, shared by summaries
// and export: per work, ISBN-13 editions first, then ISBN-10, then editions with
// a page count, then created_at and id. Row 1 is the primary edition. Use it
// with PARTITION BY work_id over editions only.
const primaryEditionRankSQL = `ROW_NUMBER() OVER (PARTITION BY work_id ORDER BY
	(CASE WHEN isbn13 != '' THEN 0 WHEN isbn10 != '' THEN 1 ELSE 2 END),
	(CASE WHEN page_count IS NOT NULL THEN 0 ELSE 1 END), created_at ASC, id ASC)`

// primaryEditionISBNSQL is the ISBN a primary edition exposes: ISBN-13, else ISBN-10, else empty.
const primaryEditionISBNSQL = `COALESCE(NULLIF(isbn13, ''), isbn10, '')`

// hydrateGenresAndEditions fills genres, canonical lengths and the primary edition's ISBN.
func (s *Store) hydrateGenresAndEditions(ctx context.Context, in string, args []any, byID map[string]*WorkSummary) error {
	err := s.eachRow(ctx, `SELECT w.id, w.genres_json, w.index_tags_json, `+canonicalPagesSQL+`, `+canonicalDurationSQL+`
		FROM works w WHERE w.id IN (`+in+`)`, args, func(rows *sql.Rows) error {
		var workID, rawGenres, rawIndexTags string
		var pages, seconds *int
		if err := rows.Scan(&workID, &rawGenres, &rawIndexTags, &pages, &seconds); err != nil {
			return err
		}
		ws := byID[workID]
		ws.Genres, ws.IndexTags = decodeStringSlice(rawGenres), decodeStringSlice(rawIndexTags)
		ws.PageCount, ws.DurationSeconds = pages, seconds
		return nil
	})
	if err != nil {
		return err
	}
	return s.eachRow(ctx, `
		SELECT work_id, isbn FROM (
			SELECT work_id, `+primaryEditionISBNSQL+` AS isbn, `+primaryEditionRankSQL+` AS rn
			FROM editions WHERE work_id IN (`+in+`)
		) WHERE rn = 1
	`, args, func(rows *sql.Rows) error {
		var workID string
		var isbn string
		if err := rows.Scan(&workID, &isbn); err != nil {
			return err
		}
		byID[workID].PrimaryISBN = isbn
		return nil
	})
}

// hydrateStateBatch derives caller ownership and the caller's own status,
// rating, tags, finished-read aggregates and queue position. It never reads
// reviews or private notes.
func (s *Store) hydrateStateBatch(ctx context.Context, userID string, ids []string, byID map[string]*WorkSummary) error {
	in, args := idList(ids)
	copies := make(map[string][]Copy, len(ids))
	err := s.eachRow(ctx, `SELECT c.work_id, c.format, c.quantity, c.audiobookshelf_url, c.provider, `+copyKindleASINColumn+` FROM copies c WHERE work_id IN (`+in+`) AND `+ownedCopy, append(append([]any{}, args...), userID), func(rows *sql.Rows) error {
		var c Copy
		if err := rows.Scan(&c.WorkID, &c.Format, &c.Quantity, &c.AudiobookshelfURL, &c.Provider, &c.KindleASIN); err != nil {
			return err
		}
		copies[c.WorkID] = append(copies[c.WorkID], c)
		return nil
	})
	if err != nil {
		return err
	}
	books := make(map[string]UserBook, len(ids))
	for _, id := range ids {
		ws := byID[id]
		ws.ReadCount, ws.LastFinishedAt, ws.UpNextPosition = 0, "", nil
		books[id] = UserBook{Status: "none", Tags: []string{}}
	}
	if userID != "" {
		err = s.eachRow(ctx, `
			SELECT w.id, COALESCE(ub.status, 'none'), ub.rating, COALESCE(ub.tags_json, '[]'),
			       (SELECT COUNT(1) FROM read_runs rr WHERE rr.user_id = ? AND rr.work_id = w.id AND rr.status = 'finished'),
			       (SELECT COALESCE(MAX(rr.finished_at), '') FROM read_runs rr WHERE rr.user_id = ? AND rr.work_id = w.id AND rr.status = 'finished'),
			       (SELECT position FROM user_up_next WHERE user_id = ? AND work_id = w.id)
			FROM works w LEFT JOIN user_books ub ON ub.work_id = w.id AND ub.user_id = ?
			WHERE w.id IN (`+in+`)
		`, append([]any{userID, userID, userID, userID}, args...), func(rows *sql.Rows) error {
			var workID, tagsJSON string
			var book UserBook
			var readCount int
			var lastFinished string
			var position *int
			if err := rows.Scan(&workID, &book.Status, &book.Rating, &tagsJSON, &readCount, &lastFinished, &position); err != nil {
				return err
			}
			book.Tags = decodeStringSlice(tagsJSON)
			books[workID] = book
			ws := byID[workID]
			ws.ReadCount, ws.LastFinishedAt, ws.UpNextPosition = readCount, lastFinished, position
			return nil
		})
		if err != nil {
			return err
		}
	}
	for _, id := range ids {
		applySummaryState(byID[id], copies[id], books[id])
	}
	return nil
}

// errStopRows signals eachRow to stop iterating cleanly and close its cursor.
var errStopRows = errors.New("stop iterating rows")

// eachRow runs query and calls scan per row, closing the cursor before returning.
// Returning errStopRows from scan ends iteration early without error.
func (s *Store) eachRow(ctx context.Context, query string, args []any, scan func(*sql.Rows) error) error {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			if errors.Is(err, errStopRows) {
				return nil
			}
			return err
		}
	}
	return rows.Err()
}

func idList(ids []string) (string, []any) {
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return strings.TrimSuffix(strings.Repeat("?,", len(ids)), ","), args
}
