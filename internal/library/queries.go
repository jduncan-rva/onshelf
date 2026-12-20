package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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
		SELECT COUNT(1), COALESCE(MAX(finished_at), ''),
		       (SELECT position FROM user_up_next WHERE user_id = ? AND work_id = ?) FROM read_runs
		WHERE user_id = ? AND work_id = ? AND status = 'finished'
	`, userID, ws.ID, userID, ws.ID).Scan(&ws.ReadCount, &ws.LastFinishedAt, &ws.UpNextPosition)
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
	ws.Genres, err = s.loadGenres(ctx, ws.ID)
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
		       metadata_overrides_json, enrichment_status, enrichment_error, updated_at,
		       (SELECT position FROM user_up_next WHERE work_id = w.id AND user_id = ?)
		FROM works w WHERE id = ? AND `+visibleWork+`
	`, userID, workID, userID, userID, userID).Scan(
		&d.ID, &d.Title, &d.SortTitle, &d.Description, &d.FirstPublishedYear,
		&d.OpenLibraryWorkKey, &d.HardcoverBookID, &coverPath,
		&overridesJSON, &d.EnrichmentStatus, &d.EnrichmentError, &d.UpdatedAt, &d.UpNextPosition,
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

	return s.listWorks(ctx, userID, f)
}

func (s *Store) listWorks(ctx context.Context, userID string, f ListFilter) ([]WorkSummary, int, error) {
	if f.Filter == "up_next" && f.Sort == "" {
		f.Sort = "up_next"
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
	args := []any{userID, userID, userID}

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
	case "up_next":
		where = append(where, `EXISTS (SELECT 1 FROM user_up_next WHERE work_id = w.id AND user_id = ?)`)
		args = append(args, userID)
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
	if genre := strings.TrimSpace(f.Genre); genre != "" {
		where = append(where, `EXISTS (SELECT 1 FROM json_each(w.genres_json) g
			WHERE lower(trim(g.value)) = lower(trim(?)))`)
		args = append(args, genre)
	}
	return strings.Join(where, " AND "), args
}

func listWorksOrder(userID, sortBy string) (string, []any) {
	switch sortBy {
	case "up_next":
		return `(SELECT position FROM user_up_next WHERE work_id = w.id AND user_id = ?) ASC NULLS LAST, w.sort_title ASC`, []any{userID}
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
	var (
		detail *WorkDetail
		by     string
		err    error
	)
	if i10, i13, ok := ParseISBNInput(q); ok {
		detail, by, err = s.resolveISBNCheck(ctx, userID, i10, i13, resolver, res)
	} else {
		detail, by, err = s.resolveTextCheck(ctx, userID, q, res)
	}
	if err != nil {
		return nil, err
	}
	if err := s.attachCheckMatch(ctx, userID, detail, by, res); err != nil {
		return nil, err
	}
	return res, nil
}

// resolveISBNCheck tries the caller's visible local catalog first, then falls
// back to the upstream resolver so a paperback scan matches an owned hardcover.
func (s *Store) resolveISBNCheck(ctx context.Context, userID, i10, i13 string, resolver Resolver, res *CheckResult) (*WorkDetail, string, error) {
	workID, by, err := s.FindWorkByMatch(ctx, i10, i13, "", "", "")
	if err != nil {
		return nil, "", err
	}
	detail, err := s.visibleCheckWork(ctx, userID, workID)
	if err != nil || detail != nil || resolver == nil {
		return detail, by, err
	}
	isbn := i13
	if isbn == "" {
		isbn = i10
	}
	cand, err := resolver.LookupISBN(ctx, isbn)
	if err != nil {
		res.LookupError = err.Error()
		return nil, "", nil
	}
	if cand == nil {
		return nil, "", nil
	}
	res.Candidate = cand
	return s.matchCandidate(ctx, userID, cand)
}

func (s *Store) matchCandidate(ctx context.Context, userID string, cand *CandidateBook) (*WorkDetail, string, error) {
	primaryAuthor := ""
	if len(cand.Authors) > 0 {
		primaryAuthor = cand.Authors[0]
	}
	workID, by, err := s.FindWorkByMatch(ctx, cand.ISBN10, cand.ISBN13, cand.OpenLibraryWorkKey, cand.Title, primaryAuthor)
	if err != nil {
		return nil, "", err
	}
	detail, err := s.visibleCheckWork(ctx, userID, workID)
	return detail, "work_" + by, err
}

// resolveTextCheck runs the visibility-filtered title/author search and
// selects the top match.
func (s *Store) resolveTextCheck(ctx context.Context, userID, q string, res *CheckResult) (*WorkDetail, string, error) {
	matches, _, err := s.ListWorks(ctx, userID, ListFilter{Query: q, Limit: 8})
	if err != nil {
		return nil, "", err
	}
	res.Matches = matches
	if len(matches) == 0 {
		return nil, "", nil
	}
	detail, err := s.visibleCheckWork(ctx, userID, matches[0].ID)
	return detail, "search", err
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
	`, userID, userID, userID, userID)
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
		ORDER BY se.name COLLATE NOCASE ASC`, userID, userID, userID)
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
	`, seriesID, userID, userID, userID)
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
