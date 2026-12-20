package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

func (s *Store) hydrateSummary(ctx context.Context, userID string, ws *WorkSummary) error {
	if err := s.hydrateCatalogSummary(ctx, ws); err != nil {
		return err
	}
	copies, err := s.loadCopies(ctx, ws.ID)
	if err != nil {
		return err
	}
	book, err := s.loadUserBook(ctx, userID, ws.ID)
	if err != nil {
		return err
	}
	applySummaryState(ws, copies, book)
	if userID == "" {
		return nil
	}
	return s.db.QueryRowContext(ctx, `
		SELECT COUNT(1), COALESCE(MAX(finished_at), '') FROM read_runs
		WHERE user_id = ? AND work_id = ? AND status = 'finished'
	`, userID, ws.ID).Scan(&ws.ReadCount, &ws.LastFinishedAt)
}

func (s *Store) hydrateCatalogSummary(ctx context.Context, ws *WorkSummary) error {
	if ws.HasCover {
		ws.CoverURL = "/api/v1/covers/" + ws.ID
	}
	var err error
	ws.Authors, err = s.loadAuthors(ctx, ws.ID)
	if err != nil {
		return err
	}
	ws.Series, err = s.loadSeries(ctx, ws.ID)
	if err != nil {
		return err
	}
	return s.loadPrimaryEdition(ctx, ws)
}

func (s *Store) loadAuthors(ctx context.Context, workID string) ([]AuthorRef, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT a.id, a.name, wa.role FROM work_authors wa
		JOIN authors a ON a.id = wa.author_id
		WHERE wa.work_id = ? ORDER BY wa.position ASC
	`, workID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AuthorRef, 0)
	for rows.Next() {
		var a AuthorRef
		if err := rows.Scan(&a.ID, &a.Name, &a.Role); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) loadSeries(ctx context.Context, workID string) ([]SeriesRef, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT se.id, se.name, ws.position, ws.position_label
		FROM work_series ws JOIN series se ON se.id = ws.series_id
		WHERE ws.work_id = ? ORDER BY se.name ASC
	`, workID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]SeriesRef, 0)
	for rows.Next() {
		var sr SeriesRef
		if err := rows.Scan(&sr.ID, &sr.Name, &sr.Position, &sr.PositionLabel); err != nil {
			return nil, err
		}
		if sr.PositionLabel == "" {
			sr.PositionLabel = formatPositionLabel(sr.Position)
		}
		out = append(out, sr)
	}
	return out, rows.Err()
}

func (s *Store) loadPrimaryEdition(ctx context.Context, ws *WorkSummary) error {
	err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(NULLIF(isbn13, ''), isbn10, ''), page_count FROM editions
		WHERE work_id = ? ORDER BY (CASE WHEN isbn13 != '' THEN 0 ELSE 1 END), (CASE WHEN page_count IS NOT NULL THEN 0 ELSE 1 END), created_at ASC
		LIMIT 1
	`, ws.ID).Scan(&ws.PrimaryISBN, &ws.PageCount)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

func (s *Store) loadEditions(ctx context.Context, workID string) ([]Edition, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, work_id, isbn10, isbn13, asin, format, title, publisher, published_year, page_count, duration_seconds, language
		FROM editions WHERE work_id = ? ORDER BY created_at ASC
	`, workID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Edition, 0)
	for rows.Next() {
		var ed Edition
		if err := rows.Scan(&ed.ID, &ed.WorkID, &ed.ISBN10, &ed.ISBN13, &ed.ASIN, &ed.Format, &ed.Title, &ed.Publisher, &ed.PublishedYear, &ed.PageCount, &ed.DurationSeconds, &ed.Language); err != nil {
			return nil, err
		}
		out = append(out, ed)
	}
	return out, rows.Err()
}

func (s *Store) loadCopies(ctx context.Context, workID string) ([]Copy, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, work_id, COALESCE(edition_id, ''), format, quantity, COALESCE(owner_user_id, ''), lent_to, notes, acquired_at, source, created_at, updated_at
		FROM copies WHERE work_id = ? ORDER BY created_at ASC
	`, workID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Copy, 0)
	for rows.Next() {
		var c Copy
		if err := rows.Scan(&c.ID, &c.WorkID, &c.EditionID, &c.Format, &c.Quantity, &c.OwnerUserID, &c.LentTo, &c.Notes, &c.AcquiredAt, &c.Source, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) loadUserBook(ctx context.Context, userID, workID string) (UserBook, error) {
	book := UserBook{UserID: userID, WorkID: workID, Status: "none", Tags: []string{}, Moods: []string{}}
	if userID == "" {
		return book, nil
	}
	var tagsJSON, moodsJSON string
	err := s.db.QueryRowContext(ctx, `
		SELECT status, rating, review, private_notes, tags_json, moods_json, pace, date_added, updated_at
		FROM user_books WHERE user_id = ? AND work_id = ?
	`, userID, workID).Scan(&book.Status, &book.Rating, &book.Review, &book.PrivateNotes, &tagsJSON, &moodsJSON, &book.Pace, &book.DateAdded, &book.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return book, nil
	}
	if err != nil {
		return book, err
	}
	book.Tags = decodeStringSlice(tagsJSON)
	book.Moods = decodeStringSlice(moodsJSON)
	return book, nil
}

func (s *Store) loadReadRuns(ctx context.Context, userID, workID string) ([]ReadRun, error) {
	out := make([]ReadRun, 0)
	if userID == "" {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, user_id, work_id, COALESCE(edition_id, ''), format, status, started_at, finished_at, pages_read, duration_seconds, source, source_key, created_at
		FROM read_runs WHERE user_id = ? AND work_id = ?
		ORDER BY COALESCE(NULLIF(finished_at, ''), NULLIF(started_at, ''), '0000') DESC, created_at DESC
	`, userID, workID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r ReadRun
		if err := rows.Scan(&r.ID, &r.UserID, &r.WorkID, &r.EditionID, &r.Format, &r.Status, &r.StartedAt, &r.FinishedAt, &r.PagesRead, &r.DurationSeconds, &r.Source, &r.SourceKey, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func applySummaryState(ws *WorkSummary, copies []Copy, book UserBook) {
	ws.OwnedCopies = 0
	for _, c := range copies {
		ws.OwnedCopies += c.Quantity
	}
	ws.Owned = ws.OwnedCopies > 0
	ws.UserStatus, ws.UserRating, ws.Tags = book.Status, book.Rating, book.Tags
}

func (s *Store) GetWork(ctx context.Context, userID, workID string) (*WorkDetail, error) {
	var d WorkDetail
	var coverPath, overridesJSON string
	err := s.db.QueryRowContext(ctx, `
		SELECT id, title, sort_title, description, first_published_year,
		       openlibrary_work_key, hardcover_book_id, cover_path,
		       metadata_overrides_json, enrichment_status, enrichment_error, updated_at
		FROM works w WHERE id = ? AND `+visibleWork+`
	`, workID, userID, userID).Scan(
		&d.ID, &d.Title, &d.SortTitle, &d.Description, &d.FirstPublishedYear,
		&d.OpenLibraryWorkKey, &d.HardcoverBookID, &coverPath,
		&overridesJSON, &d.EnrichmentStatus, &d.EnrichmentError, &d.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	d.HasCover = coverPath != ""
	d.MetadataOverrides = decodeStringSlice(overridesJSON)

	if err := s.hydrateCatalogSummary(ctx, &d.WorkSummary); err != nil {
		return nil, err
	}
	d.Editions, err = s.loadEditions(ctx, workID)
	if err != nil {
		return nil, err
	}
	d.Copies, err = s.loadCopies(ctx, workID)
	if err != nil {
		return nil, err
	}
	d.UserBook, err = s.loadUserBook(ctx, userID, workID)
	if err != nil {
		return nil, err
	}
	d.ReadRuns, err = s.loadReadRuns(ctx, userID, workID)
	if err != nil {
		return nil, err
	}
	applySummaryState(&d.WorkSummary, d.Copies, d.UserBook)
	for _, r := range d.ReadRuns {
		if r.Status == "finished" {
			d.ReadCount++
			d.LastFinishedAt = max(d.LastFinishedAt, r.FinishedAt)
		}
	}
	return &d, nil
}

func (s *Store) ListWorks(ctx context.Context, userID string, f ListFilter) ([]WorkSummary, int, error) {
	if f.Limit <= 0 {
		f.Limit = 200
	}
	if f.Limit > 500 {
		f.Limit = 500
	}

	whereSQL, args := listWorksWhere(userID, f)

	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM works w WHERE `+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count works: %w", err)
	}

	orderSQL, orderArgs := listWorksOrder(userID, f.Sort)
	querySQL := `
		SELECT w.id, w.title, w.sort_title, w.description, w.first_published_year,
		       w.openlibrary_work_key, w.hardcover_book_id, w.cover_path, w.enrichment_status, w.updated_at
		FROM works w
		WHERE ` + whereSQL + `
		ORDER BY ` + orderSQL + `, w.id ASC
		LIMIT ? OFFSET ?
	`
	qArgs := append(append(args, orderArgs...), f.Limit, f.Offset)
	rows, err := s.db.QueryContext(ctx, querySQL, qArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("list works: %w", err)
	}
	defer rows.Close()

	out := make([]WorkSummary, 0)
	for rows.Next() {
		var ws WorkSummary
		var coverPath string
		if err := rows.Scan(&ws.ID, &ws.Title, &ws.SortTitle, &ws.Description, &ws.FirstPublishedYear, &ws.OpenLibraryWorkKey, &ws.HardcoverBookID, &coverPath, &ws.EnrichmentStatus, &ws.UpdatedAt); err != nil {
			return nil, 0, err
		}
		ws.HasCover = coverPath != ""
		out = append(out, ws)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	for i := range out {
		if err := s.hydrateSummary(ctx, userID, &out[i]); err != nil {
			return nil, 0, fmt.Errorf("hydrate work %s: %w", out[i].ID, err)
		}
	}
	return out, total, nil
}

func listWorksWhere(userID string, f ListFilter) (string, []any) {
	where := []string{visibleWork}
	args := []any{userID, userID}

	if q := strings.TrimSpace(f.Query); q != "" {
		if i10, i13, ok := NormalizeISBN(q); ok {
			where = append(where, `EXISTS (SELECT 1 FROM editions e WHERE e.work_id = w.id AND (e.isbn13 = ? OR e.isbn10 = ?))`)
			args = append(args, i13, i10)
		} else {
			termWhere, termArgs := textSearchClauses(userID, q)
			where = append(where, termWhere...)
			args = append(args, termArgs...)
		}
	}

	switch f.Filter {
	case "owned":
		where = append(where, `EXISTS (SELECT 1 FROM copies c WHERE c.work_id = w.id)`)
	case "owned_unread":
		where = append(where, `EXISTS (SELECT 1 FROM copies c WHERE c.work_id = w.id)`)
		where = append(where, `COALESCE((SELECT ub.status FROM user_books ub WHERE ub.user_id = ? AND ub.work_id = w.id), 'none') IN ('none', 'tbr')`)
		args = append(args, userID)
	case "tbr", "reading", "read", "dnf":
		where = append(where, `EXISTS (SELECT 1 FROM user_books ub WHERE ub.user_id = ? AND ub.work_id = w.id AND ub.status = ?)`)
		args = append(args, userID, f.Filter)
	}

	if f.AuthorID != "" {
		where = append(where, `EXISTS (SELECT 1 FROM work_authors wa WHERE wa.work_id = w.id AND wa.author_id = ?)`)
		args = append(args, f.AuthorID)
	}
	if f.SeriesID != "" {
		where = append(where, `EXISTS (SELECT 1 FROM work_series ws WHERE ws.work_id = w.id AND ws.series_id = ?)`)
		args = append(args, f.SeriesID)
	}

	if f.Tag != "" {
		where = append(where, `EXISTS (SELECT 1 FROM user_books ub, json_each(ub.tags_json) tag
			WHERE ub.work_id = w.id AND ub.user_id = ? AND lower(trim(tag.value)) = lower(trim(?)))`)
		args = append(args, userID, strings.TrimSpace(f.Tag))
	}
	return strings.Join(where, " AND "), args
}

func listWorksOrder(userID, sortBy string) (string, []any) {
	switch sortBy {
	case "title":
		return "w.sort_title ASC", nil
	case "year":
		return "COALESCE(w.first_published_year, 0) DESC, w.sort_title ASC", nil
	case "updated":
		return "w.updated_at DESC", nil
	case "author":
		return `COALESCE((SELECT lower(a.name) FROM work_authors wa JOIN authors a ON a.id = wa.author_id
			WHERE wa.work_id = w.id ORDER BY wa.position ASC LIMIT 1), '') ASC, w.sort_title ASC`, nil
	case "rating":
		return `COALESCE((SELECT ub.rating FROM user_books ub WHERE ub.user_id = ? AND ub.work_id = w.id), 0) DESC, w.sort_title ASC`, []any{userID}
	case "finished":
		return `COALESCE((SELECT MAX(rr.finished_at) FROM read_runs rr
			WHERE rr.user_id = ? AND rr.work_id = w.id AND rr.status = 'finished'), '') DESC, w.sort_title ASC`, []any{userID}
	default:
		return "w.updated_at DESC, w.sort_title ASC", nil
	}
}

func (s *Store) computeVerdict(w *WorkDetail) (verdict, headline string) {
	if w == nil {
		return "not_in_library", "Not in your library"
	}
	if w.Owned {
		switch w.UserStatus {
		case "reading":
			return "owned_reading", "Owned · Currently reading"
		case "read":
			return "owned_read", "Owned · Already read"
		case "dnf":
			return "owned_unread", "Owned · Marked DNF"
		case "tbr":
			return "owned_unread", "Owned · Unread (on your TBR)"
		default:
			return "owned_unread", "Owned · Unread"
		}
	}
	switch w.UserStatus {
	case "tbr":
		return "not_owned_tbr", "Not owned · On your TBR"
	case "reading":
		return "not_owned_tbr", "Not owned · Currently reading"
	case "read":
		return "not_owned_read", "Not owned · Already read"
	case "dnf":
		return "not_owned_read", "Not owned · Marked DNF"
	default:
		return "not_in_library", "Not owned · Not on your shelf"
	}
}

// CheckBook executes the Bookstore Verdict lookup: exact ISBN, upstream work-key cross-match, or FTS title/author.
func (s *Store) CheckBook(ctx context.Context, userID, query string, resolver Resolver) (*CheckResult, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, fmt.Errorf("%w: query q is required", ErrInvalidInput)
	}
	res := &CheckResult{
		Query:     q,
		MatchedBy: "none",
		Verdict:   "not_in_library",
		Headline:  "Not in your library",
	}

	if i10, i13, ok := ParseISBNInput(q); ok {
		workID, by, err := s.FindWorkByMatch(ctx, i10, i13, "", "", "")
		if err != nil {
			return nil, err
		}
		if err := s.attachCheckMatch(ctx, userID, workID, by, res); err != nil {
			return nil, err
		}
		if res.Work != nil {
			return res, nil
		}

		// Not matched by ISBN locally — ask upstream metadata resolver so a paperback scan matches an owned hardcover.
		if resolver != nil {
			isbn := i13
			if isbn == "" {
				isbn = i10
			}
			cand, err := resolver.LookupISBN(ctx, isbn)
			if err != nil {
				res.LookupError = err.Error()
			} else if cand != nil {
				res.Candidate = cand
				primaryAuthor := ""
				if len(cand.Authors) > 0 {
					primaryAuthor = cand.Authors[0]
				}
				workID, by, err := s.FindWorkByMatch(ctx, cand.ISBN10, cand.ISBN13, cand.OpenLibraryWorkKey, cand.Title, primaryAuthor)
				if err != nil {
					return nil, err
				}
				if err := s.attachCheckMatch(ctx, userID, workID, "work_"+by, res); err != nil {
					return nil, err
				}
			}
		}
		return res, nil
	}

	matches, _, err := s.ListWorks(ctx, userID, ListFilter{Query: q, Limit: 8})
	if err != nil {
		return nil, err
	}
	res.Matches = matches
	if len(matches) > 0 {
		if err := s.attachCheckMatch(ctx, userID, matches[0].ID, "search", res); err != nil {
			return nil, err
		}
	}
	return res, nil
}

func (s *Store) ListAuthors(ctx context.Context, userID string) ([]AuthorListItem, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT a.id, a.name,
		       COUNT(DISTINCT wa.work_id) AS total_works,
		       COUNT(DISTINCT CASE WHEN EXISTS (SELECT 1 FROM copies c WHERE c.work_id = wa.work_id) THEN wa.work_id END) AS owned_works,
		       COUNT(DISTINCT CASE WHEN EXISTS (SELECT 1 FROM user_books ub WHERE ub.work_id = wa.work_id AND ub.user_id = ? AND ub.status = 'read') THEN wa.work_id END) AS read_works
		FROM authors a
		JOIN work_authors wa ON wa.author_id = a.id
		JOIN works w ON w.id = wa.work_id
		WHERE `+visibleWork+`
		GROUP BY a.id, a.name
		ORDER BY a.name COLLATE NOCASE ASC
	`, userID, userID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AuthorListItem, 0)
	for rows.Next() {
		var a AuthorListItem
		if err := rows.Scan(&a.ID, &a.Name, &a.TotalWorks, &a.OwnedWorks, &a.ReadWorks); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) ListSeries(ctx context.Context, userID string) ([]SeriesDetail, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT se.id FROM series se
		WHERE EXISTS (SELECT 1 FROM work_series ws JOIN works w ON w.id = ws.work_id
			WHERE ws.series_id = se.id AND `+visibleWork+`)
		ORDER BY se.name COLLATE NOCASE ASC`, userID, userID)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	out := make([]SeriesDetail, 0, len(ids))
	for _, id := range ids {
		sd, err := s.GetSeries(ctx, userID, id)
		if err != nil {
			return nil, err
		}
		out = append(out, *sd)
	}
	return out, nil
}

func (s *Store) GetSeries(ctx context.Context, userID, seriesID string) (*SeriesDetail, error) {
	var sd SeriesDetail
	err := s.db.QueryRowContext(ctx, `SELECT id, name FROM series WHERE id = ?`, seriesID).Scan(&sd.ID, &sd.Name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT w.id, w.title, w.sort_title, w.description, w.first_published_year,
		       w.openlibrary_work_key, w.hardcover_book_id, w.cover_path, w.enrichment_status, w.updated_at,
		       ws.position, ws.position_label
		FROM work_series ws
		JOIN works w ON w.id = ws.work_id
		WHERE ws.series_id = ? AND `+visibleWork+`
		ORDER BY (CASE WHEN ws.position IS NULL THEN 1 ELSE 0 END), ws.position ASC, w.sort_title ASC
	`, seriesID, userID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	sd.Entries = make([]SeriesEntry, 0)

	for rows.Next() {
		var se SeriesEntry
		var fy, hc sql.NullInt64
		var pos sql.NullFloat64
		var coverPath string
		if err := rows.Scan(&se.Work.ID, &se.Work.Title, &se.Work.SortTitle, &se.Work.Description, &fy,
			&se.Work.OpenLibraryWorkKey, &hc, &coverPath, &se.Work.EnrichmentStatus, &se.Work.UpdatedAt,
			&pos, &se.PositionLabel); err != nil {
			return nil, err
		}
		if fy.Valid {
			v := int(fy.Int64)
			se.Work.FirstPublishedYear = &v
		}
		if hc.Valid {
			v := int(hc.Int64)
			se.Work.HardcoverBookID = &v
		}
		se.Work.HasCover = coverPath != ""
		if pos.Valid {
			v := pos.Float64
			se.Position = &v
		}
		if se.PositionLabel == "" && se.Position != nil {
			se.PositionLabel = formatPositionLabel(se.Position)
		}
		sd.Entries = append(sd.Entries, se)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(sd.Entries) == 0 {
		return nil, ErrNotFound
	}
	if err := s.summarizeSeries(ctx, userID, &sd); err != nil {
		return nil, err
	}
	return &sd, nil
}

func (s *Store) Stats(ctx context.Context, userID, year string) (*StatsResponse, error) {
	if strings.TrimSpace(year) == "" {
		year = s.now().Format("2006")
	}
	resp := &StatsResponse{
		Year:               year,
		BooksByMonth:       make([]MonthBucket, 0, 12),
		BooksByYear:        make([]YearBucket, 0),
		FormatBreakdown:    make([]LabelCount, 0),
		RatingDistribution: make([]LabelCount, 0),
		RecentRuns:         make([]RecentRun, 0),
	}

	if err := s.statsSummary(ctx, userID, &resp.Summary); err != nil {
		return nil, err
	}

	// Monthly buckets for selected year (all 12 months initialized).
	monthMap := make(map[string]*MonthBucket, 12)
	for m := 1; m <= 12; m++ {
		key := fmt.Sprintf("%s-%02d", year, m)
		b := &MonthBucket{Month: key}
		monthMap[key] = b
		resp.BooksByMonth = append(resp.BooksByMonth, *b)
	}

	if rows, err := s.db.QueryContext(ctx, `
		SELECT substr(r.finished_at, 1, 7) AS ym,
		       COUNT(1),
		       COALESCE(SUM(COALESCE(r.pages_read, (SELECT e.page_count FROM editions e WHERE e.work_id = r.work_id AND e.page_count IS NOT NULL LIMIT 1), 0)), 0)
		FROM read_runs r
		WHERE r.user_id = ? AND r.status = 'finished' AND r.finished_at LIKE ?
		GROUP BY ym
	`, userID, year+"%"); err == nil {
		for rows.Next() {
			var ym string
			var books, pages int
			if rows.Scan(&ym, &books, &pages) == nil {
				for i := range resp.BooksByMonth {
					if resp.BooksByMonth[i].Month == ym {
						resp.BooksByMonth[i].Books = books
						resp.BooksByMonth[i].Pages = pages
					}
				}
				resp.Summary.ReadThisYear += books
				resp.Summary.PagesThisYear += pages
			}
		}
		rows.Close()
	}

	if rows, err := s.db.QueryContext(ctx, `
		SELECT substr(date_added, 1, 7) AS ym, COUNT(1)
		FROM user_books
		WHERE user_id = ? AND date_added LIKE ?
		GROUP BY ym
	`, userID, year+"%"); err == nil {
		for rows.Next() {
			var ym string
			var added int
			if rows.Scan(&ym, &added) == nil {
				for i := range resp.BooksByMonth {
					if resp.BooksByMonth[i].Month == ym {
						resp.BooksByMonth[i].Added = added
					}
				}
			}
		}
		rows.Close()
	}

	// Yearly totals across all years.
	if rows, err := s.db.QueryContext(ctx, `
		SELECT substr(r.finished_at, 1, 4) AS yr,
		       COUNT(1),
		       COALESCE(SUM(COALESCE(r.pages_read, (SELECT e.page_count FROM editions e WHERE e.work_id = r.work_id AND e.page_count IS NOT NULL LIMIT 1), 0)), 0)
		FROM read_runs r
		WHERE r.user_id = ? AND r.status = 'finished' AND length(r.finished_at) >= 4
		GROUP BY yr
		ORDER BY yr ASC
	`, userID); err == nil {
		for rows.Next() {
			var yb YearBucket
			if rows.Scan(&yb.Year, &yb.Books, &yb.Pages) == nil {
				resp.BooksByYear = append(resp.BooksByYear, yb)
			}
		}
		rows.Close()
	}

	// Format breakdown from finished runs.
	if rows, err := s.db.QueryContext(ctx, `
		SELECT CASE WHEN r.format != '' THEN r.format ELSE 'unknown' END AS fmt, COUNT(1)
		FROM read_runs r
		WHERE r.user_id = ? AND r.status = 'finished'
		GROUP BY fmt ORDER BY COUNT(1) DESC
	`, userID); err == nil {
		for rows.Next() {
			var lc LabelCount
			if rows.Scan(&lc.Label, &lc.Count) == nil {
				resp.FormatBreakdown = append(resp.FormatBreakdown, lc)
			}
		}
		rows.Close()
	}

	// Rating distribution bucketed to half-stars for clean chart legibility while keeping exact quarter-star averages.
	buckets := map[string]int{"1": 0, "1.5": 0, "2": 0, "2.5": 0, "3": 0, "3.5": 0, "4": 0, "4.5": 0, "5": 0}
	if rows, err := s.db.QueryContext(ctx, `SELECT rating FROM user_books WHERE user_id = ? AND rating IS NOT NULL`, userID); err == nil {
		for rows.Next() {
			var r float64
			if rows.Scan(&r) == nil {
				rounded := math.Round(r*2) / 2
				if rounded < 1 {
					rounded = 1
				}
				if rounded > 5 {
					rounded = 5
				}
				k := strconv.FormatFloat(rounded, 'f', -1, 64)
				buckets[k]++
			}
		}
		rows.Close()
	}
	for _, k := range []string{"1", "1.5", "2", "2.5", "3", "3.5", "4", "4.5", "5"} {
		resp.RatingDistribution = append(resp.RatingDistribution, LabelCount{Label: k, Count: buckets[k]})
	}

	// Recent runs
	if rows, err := s.db.QueryContext(ctx, `
		SELECT r.id, r.work_id, w.title, w.cover_path, r.format, r.status, r.started_at, r.finished_at, r.pages_read, r.source
		FROM read_runs r JOIN works w ON w.id = r.work_id
		WHERE r.user_id = ?
		ORDER BY COALESCE(NULLIF(r.finished_at, ''), NULLIF(r.started_at, ''), '0000') DESC, r.created_at DESC
		LIMIT 15
	`, userID); err == nil {
		for rows.Next() {
			var rr RecentRun
			var coverPath string
			var pages sql.NullInt64
			if rows.Scan(&rr.RunID, &rr.WorkID, &rr.Title, &coverPath, &rr.Format, &rr.Status, &rr.StartedAt, &rr.FinishedAt, &pages, &rr.Source) == nil {
				rr.HasCover = coverPath != ""
				if rr.HasCover {
					rr.CoverURL = "/api/v1/covers/" + rr.WorkID
				}
				if pages.Valid {
					v := int(pages.Int64)
					rr.PagesRead = &v
				}
				resp.RecentRuns = append(resp.RecentRuns, rr)
			}
		}
		rows.Close()
		for i := range resp.RecentRuns {
			var authors []string
			if arows, err := s.db.QueryContext(ctx, `
				SELECT a.name FROM work_authors wa JOIN authors a ON a.id = wa.author_id
				WHERE wa.work_id = ? ORDER BY wa.position ASC
			`, resp.RecentRuns[i].WorkID); err == nil {
				for arows.Next() {
					var n string
					if arows.Scan(&n) == nil {
						authors = append(authors, n)
					}
				}
				arows.Close()
			}
			resp.RecentRuns[i].Authors = strings.Join(authors, ", ")
		}
	}

	return resp, nil
}

// statsSummary collects visible catalog totals and the caller's scalar metrics.
func (s *Store) statsSummary(ctx context.Context, userID string, summary *StatsSummary) error {
	if err := s.visibleCatalogTotals(ctx, userID, summary); err != nil {
		return err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT work_id), COALESCE(SUM(quantity), 0) FROM copies`).Scan(&summary.OwnedWorks, &summary.OwnedCopies); err != nil {
		return err
	}
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(DISTINCT c.work_id) FROM copies c
		WHERE COALESCE((SELECT ub.status FROM user_books ub WHERE ub.user_id = ? AND ub.work_id = c.work_id), 'none') IN ('none', 'tbr')
	`, userID).Scan(&summary.OwnedUnread); err != nil {
		return err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM user_books WHERE user_id = ? AND status = 'tbr'`, userID).Scan(&summary.TBRCount); err != nil {
		return err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM user_books WHERE user_id = ? AND status = 'reading'`, userID).Scan(&summary.ReadingCount); err != nil {
		return err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM user_books WHERE user_id = ? AND status = 'read'`, userID).Scan(&summary.ReadWorks); err != nil {
		return err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM read_runs WHERE user_id = ? AND status = 'finished'`, userID).Scan(&summary.ReadRunsTotal); err != nil {
		return err
	}

	var avg sql.NullFloat64
	if err := s.db.QueryRowContext(ctx, `SELECT AVG(rating) FROM user_books WHERE user_id = ? AND rating IS NOT NULL`, userID).Scan(&avg); err != nil {
		return err
	}
	if avg.Valid {
		v := math.Round(avg.Float64*100) / 100
		summary.AverageRating = &v
	}

	return nil
}
