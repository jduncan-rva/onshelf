package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/db"
)

func (s *Store) hydrateSummary(ctx context.Context, userID string, ws *WorkSummary) error {
	// Authors
	ws.Authors = make([]AuthorRef, 0)
	if rows, err := s.db.QueryContext(ctx, `
		SELECT a.id, a.name, wa.role FROM work_authors wa
		JOIN authors a ON a.id = wa.author_id
		WHERE wa.work_id = ? ORDER BY wa.position ASC
	`, ws.ID); err == nil {
		for rows.Next() {
			var a AuthorRef
			if rows.Scan(&a.ID, &a.Name, &a.Role) == nil {
				ws.Authors = append(ws.Authors, a)
			}
		}
		rows.Close()
	}

	// Series
	ws.Series = make([]SeriesRef, 0)
	if rows, err := s.db.QueryContext(ctx, `
		SELECT se.id, se.name, ws.position, ws.position_label
		FROM work_series ws JOIN series se ON se.id = ws.series_id
		WHERE ws.work_id = ? ORDER BY se.name ASC
	`, ws.ID); err == nil {
		for rows.Next() {
			var sr SeriesRef
			var pos sql.NullFloat64
			if rows.Scan(&sr.ID, &sr.Name, &pos, &sr.PositionLabel) == nil {
				if pos.Valid {
					v := pos.Float64
					sr.Position = &v
				}
				if sr.PositionLabel == "" && sr.Position != nil {
					sr.PositionLabel = formatPositionLabel(sr.Position)
				}
				ws.Series = append(ws.Series, sr)
			}
		}
		rows.Close()
	}

	// Editions summary (primary ISBN + page count)
	var i13, i10 sql.NullString
	var pages sql.NullInt64
	_ = s.db.QueryRowContext(ctx, `
		SELECT isbn13, isbn10, page_count FROM editions
		WHERE work_id = ? ORDER BY (CASE WHEN isbn13 != '' THEN 0 ELSE 1 END), (CASE WHEN page_count IS NOT NULL THEN 0 ELSE 1 END), created_at ASC
		LIMIT 1
	`, ws.ID).Scan(&i13, &i10, &pages)
	if i13.Valid && i13.String != "" {
		ws.PrimaryISBN = i13.String
	} else if i10.Valid && i10.String != "" {
		ws.PrimaryISBN = i10.String
	}
	if pages.Valid {
		v := int(pages.Int64)
		ws.PageCount = &v
	}

	// Copies summary (household)
	ws.ShelfLocations = make([]string, 0)
	locSet := make(map[string]struct{})
	if rows, err := s.db.QueryContext(ctx, `SELECT quantity, shelf_location FROM copies WHERE work_id = ?`, ws.ID); err == nil {
		for rows.Next() {
			var q int
			var loc string
			if rows.Scan(&q, &loc) == nil {
				ws.OwnedCopies += q
				loc = strings.TrimSpace(loc)
				if loc != "" {
					if _, ok := locSet[loc]; !ok {
						locSet[loc] = struct{}{}
						ws.ShelfLocations = append(ws.ShelfLocations, loc)
					}
				}
			}
		}
		rows.Close()
	}
	sort.Strings(ws.ShelfLocations)
	ws.Owned = ws.OwnedCopies > 0

	// User state
	ws.UserStatus = "none"
	ws.Tags = make([]string, 0)
	if userID != "" {
		var status, tagsJSON string
		var rating sql.NullFloat64
		if err := s.db.QueryRowContext(ctx, `
			SELECT status, rating, tags_json FROM user_books WHERE user_id = ? AND work_id = ?
		`, userID, ws.ID).Scan(&status, &rating, &tagsJSON); err == nil {
			ws.UserStatus = status
			if rating.Valid {
				v := rating.Float64
				ws.UserRating = &v
			}
			ws.Tags = decodeStringSlice(tagsJSON)
		}
		_ = s.db.QueryRowContext(ctx, `
			SELECT COUNT(1), COALESCE(MAX(finished_at), '') FROM read_runs
			WHERE user_id = ? AND work_id = ? AND status = 'finished'
		`, userID, ws.ID).Scan(&ws.ReadCount, &ws.LastFinishedAt)
	}

	if ws.HasCover {
		ws.CoverURL = "/api/v1/covers/" + ws.ID
	}
	return nil
}

func (s *Store) GetWork(ctx context.Context, userID, workID string) (*WorkDetail, error) {
	var d WorkDetail
	var firstYear, hcID sql.NullInt64
	var coverPath, overridesJSON string
	err := s.db.QueryRowContext(ctx, `
		SELECT id, title, sort_title, description, first_published_year,
		       openlibrary_work_key, hardcover_book_id, cover_path,
		       metadata_overrides_json, enrichment_status, enrichment_error, updated_at
		FROM works WHERE id = ?
	`, workID).Scan(
		&d.ID, &d.Title, &d.SortTitle, &d.Description, &firstYear,
		&d.OpenLibraryWorkKey, &hcID, &coverPath,
		&overridesJSON, &d.EnrichmentStatus, &d.EnrichmentError, &d.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if firstYear.Valid {
		v := int(firstYear.Int64)
		d.FirstPublishedYear = &v
	}
	if hcID.Valid {
		v := int(hcID.Int64)
		d.HardcoverBookID = &v
	}
	d.HasCover = coverPath != ""
	d.MetadataOverrides = decodeStringSlice(overridesJSON)

	if err := s.hydrateSummary(ctx, userID, &d.WorkSummary); err != nil {
		return nil, err
	}

	// Editions
	d.Editions = make([]Edition, 0)
	if rows, err := s.db.QueryContext(ctx, `
		SELECT id, work_id, isbn10, isbn13, asin, format, title, publisher, published_year, page_count, duration_seconds, language
		FROM editions WHERE work_id = ? ORDER BY created_at ASC
	`, workID); err == nil {
		for rows.Next() {
			var ed Edition
			var py, pc, dur sql.NullInt64
			if rows.Scan(&ed.ID, &ed.WorkID, &ed.ISBN10, &ed.ISBN13, &ed.ASIN, &ed.Format, &ed.Title, &ed.Publisher, &py, &pc, &dur, &ed.Language) == nil {
				if py.Valid {
					v := int(py.Int64)
					ed.PublishedYear = &v
				}
				if pc.Valid {
					v := int(pc.Int64)
					ed.PageCount = &v
				}
				if dur.Valid {
					v := int(dur.Int64)
					ed.DurationSeconds = &v
				}
				d.Editions = append(d.Editions, ed)
			}
		}
		rows.Close()
	}

	// Copies
	d.Copies = make([]Copy, 0)
	if rows, err := s.db.QueryContext(ctx, `
		SELECT id, work_id, edition_id, format, quantity, shelf_location, owner_user_id, lent_to, notes, acquired_at, source, created_at, updated_at
		FROM copies WHERE work_id = ? ORDER BY created_at ASC
	`, workID); err == nil {
		for rows.Next() {
			var c Copy
			var edNull, ownerNull sql.NullString
			if rows.Scan(&c.ID, &c.WorkID, &edNull, &c.Format, &c.Quantity, &c.ShelfLocation, &ownerNull, &c.LentTo, &c.Notes, &c.AcquiredAt, &c.Source, &c.CreatedAt, &c.UpdatedAt) == nil {
				if edNull.Valid {
					c.EditionID = edNull.String
				}
				if ownerNull.Valid {
					c.OwnerUserID = ownerNull.String
				}
				d.Copies = append(d.Copies, c)
			}
		}
		rows.Close()
	}

	// UserBook
	d.UserBook = UserBook{
		UserID: userID,
		WorkID: workID,
		Status: "none",
		Tags:   []string{},
		Moods:  []string{},
	}
	if userID != "" {
		var rating sql.NullFloat64
		var tagsJSON, moodsJSON string
		if err := s.db.QueryRowContext(ctx, `
			SELECT status, rating, review, private_notes, tags_json, moods_json, pace, date_added, updated_at
			FROM user_books WHERE user_id = ? AND work_id = ?
		`, userID, workID).Scan(&d.UserBook.Status, &rating, &d.UserBook.Review, &d.UserBook.PrivateNotes, &tagsJSON, &moodsJSON, &d.UserBook.Pace, &d.UserBook.DateAdded, &d.UserBook.UpdatedAt); err == nil {
			if rating.Valid {
				v := rating.Float64
				d.UserBook.Rating = &v
			}
			d.UserBook.Tags = decodeStringSlice(tagsJSON)
			d.UserBook.Moods = decodeStringSlice(moodsJSON)
		}
	}

	// ReadRuns (personal)
	d.ReadRuns = make([]ReadRun, 0)
	if userID != "" {
		if rows, err := s.db.QueryContext(ctx, `
			SELECT id, user_id, work_id, edition_id, format, status, started_at, finished_at, pages_read, duration_seconds, source, source_key, created_at
			FROM read_runs WHERE user_id = ? AND work_id = ?
			ORDER BY COALESCE(NULLIF(finished_at, ''), NULLIF(started_at, ''), '0000') DESC, created_at DESC
		`, userID, workID); err == nil {
			for rows.Next() {
				var r ReadRun
				var edNull sql.NullString
				var pages, dur sql.NullInt64
				if rows.Scan(&r.ID, &r.UserID, &r.WorkID, &edNull, &r.Format, &r.Status, &r.StartedAt, &r.FinishedAt, &pages, &dur, &r.Source, &r.SourceKey, &r.CreatedAt) == nil {
					if edNull.Valid {
						r.EditionID = edNull.String
					}
					if pages.Valid {
						v := int(pages.Int64)
						r.PagesRead = &v
					}
					if dur.Valid {
						v := int(dur.Int64)
						r.DurationSeconds = &v
					}
					d.ReadRuns = append(d.ReadRuns, r)
				}
			}
			rows.Close()
		}
	}

	// Compact household summaries (other members' status only — never private notes or reviews).
	d.HouseholdActivity = make([]MemberSummary, 0)
	if rows, err := s.db.QueryContext(ctx, `
		SELECT u.id, u.display_name, ub.status
		FROM user_books ub JOIN users u ON u.id = ub.user_id
		WHERE ub.work_id = ? AND ub.user_id != ? AND ub.status != 'none'
		ORDER BY u.display_name ASC
	`, workID, userID); err == nil {
		for rows.Next() {
			var ms MemberSummary
			if rows.Scan(&ms.UserID, &ms.DisplayName, &ms.Status) == nil {
				d.HouseholdActivity = append(d.HouseholdActivity, ms)
			}
		}
		rows.Close()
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

	where := []string{"1=1"}
	args := []any{}

	if q := strings.TrimSpace(f.Query); q != "" {
		if i10, i13, ok := NormalizeISBN(q); ok {
			where = append(where, `EXISTS (SELECT 1 FROM editions e WHERE e.work_id = w.id AND (e.isbn13 = ? OR e.isbn10 = ?))`)
			args = append(args, i13, i10)
		} else {
			ftsq := db.FTSQuery(q)
			if ftsq != "" {
				where = append(where, `w.id IN (SELECT work_id FROM works_fts WHERE works_fts MATCH ?)`)
				args = append(args, ftsq)
			}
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
	if f.ShelfLocation != "" {
		where = append(where, `EXISTS (SELECT 1 FROM copies c WHERE c.work_id = w.id AND LOWER(c.shelf_location) = LOWER(?))`)
		args = append(args, strings.TrimSpace(f.ShelfLocation))
	}

	whereSQL := strings.Join(where, " AND ")

	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM works w WHERE `+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count works: %w", err)
	}

	orderSQL := "w.updated_at DESC, w.sort_title ASC"
	switch f.Sort {
	case "title":
		orderSQL = "w.sort_title ASC"
	case "year":
		orderSQL = "COALESCE(w.first_published_year, 0) DESC, w.sort_title ASC"
	case "updated":
		orderSQL = "w.updated_at DESC"
	}

	querySQL := `
		SELECT w.id, w.title, w.sort_title, w.description, w.first_published_year,
		       w.openlibrary_work_key, w.hardcover_book_id, w.cover_path, w.enrichment_status, w.updated_at
		FROM works w
		WHERE ` + whereSQL + `
		ORDER BY ` + orderSQL + `
		LIMIT ? OFFSET ?
	`
	qArgs := append(append([]any{}, args...), f.Limit, f.Offset)
	rows, err := s.db.QueryContext(ctx, querySQL, qArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("list works: %w", err)
	}
	defer rows.Close()

	out := make([]WorkSummary, 0)
	for rows.Next() {
		var ws WorkSummary
		var fy, hc sql.NullInt64
		var coverPath string
		if err := rows.Scan(&ws.ID, &ws.Title, &ws.SortTitle, &ws.Description, &fy, &ws.OpenLibraryWorkKey, &hc, &coverPath, &ws.EnrichmentStatus, &ws.UpdatedAt); err != nil {
			return nil, 0, err
		}
		if fy.Valid {
			v := int(fy.Int64)
			ws.FirstPublishedYear = &v
		}
		if hc.Valid {
			v := int(hc.Int64)
			ws.HardcoverBookID = &v
		}
		ws.HasCover = coverPath != ""
		out = append(out, ws)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	for i := range out {
		_ = s.hydrateSummary(ctx, userID, &out[i])
	}

	if f.Tag != "" {
		tagLower := strings.ToLower(strings.TrimSpace(f.Tag))
		filtered := make([]WorkSummary, 0, len(out))
		for _, ws := range out {
			for _, t := range ws.Tags {
				if strings.ToLower(t) == tagLower {
					filtered = append(filtered, ws)
					break
				}
			}
		}
		out = filtered
		total = len(out)
	}

	switch f.Sort {
	case "author":
		sort.SliceStable(out, func(i, j int) bool {
			ai, aj := "", ""
			if len(out[i].Authors) > 0 {
				ai = strings.ToLower(out[i].Authors[0].Name)
			}
			if len(out[j].Authors) > 0 {
				aj = strings.ToLower(out[j].Authors[0].Name)
			}
			if ai == aj {
				return out[i].SortTitle < out[j].SortTitle
			}
			return ai < aj
		})
	case "rating":
		sort.SliceStable(out, func(i, j int) bool {
			ri, rj := 0.0, 0.0
			if out[i].UserRating != nil {
				ri = *out[i].UserRating
			}
			if out[j].UserRating != nil {
				rj = *out[j].UserRating
			}
			if ri == rj {
				return out[i].SortTitle < out[j].SortTitle
			}
			return ri > rj
		})
	case "finished":
		sort.SliceStable(out, func(i, j int) bool {
			if out[i].LastFinishedAt == out[j].LastFinishedAt {
				return out[i].SortTitle < out[j].SortTitle
			}
			return out[i].LastFinishedAt > out[j].LastFinishedAt
		})
	}

	return out, total, nil
}

func (s *Store) ListShelfLocations(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT shelf_location FROM copies WHERE TRIM(shelf_location) != '' ORDER BY shelf_location COLLATE NOCASE ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var loc string
		if rows.Scan(&loc) == nil {
			out = append(out, loc)
		}
	}
	return out, rows.Err()
}

func (s *Store) computeVerdict(w *WorkDetail) (verdict, headline string) {
	if w == nil {
		return "not_in_library", "Not in your library"
	}
	locText := ""
	if len(w.ShelfLocations) > 0 {
		locText = " · " + strings.Join(w.ShelfLocations, ", ")
	}
	if w.Owned {
		switch w.UserStatus {
		case "reading":
			return "owned_reading", "Owned" + locText + " · Currently reading"
		case "read":
			return "owned_read", "Owned" + locText + " · Already read"
		case "dnf":
			return "owned_unread", "Owned" + locText + " · Marked DNF"
		case "tbr":
			return "owned_unread", "Owned" + locText + " · Unread (on your TBR)"
		default:
			return "owned_unread", "Owned" + locText + " · Unread"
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
		if workID != "" {
			detail, err := s.GetWork(ctx, userID, workID)
			if err != nil {
				return nil, err
			}
			res.MatchedBy = by
			res.Work = detail
			res.Verdict, res.Headline = s.computeVerdict(detail)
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
				if workID != "" {
					detail, err := s.GetWork(ctx, userID, workID)
					if err != nil {
						return nil, err
					}
					res.MatchedBy = "work_" + by
					res.Work = detail
					res.Verdict, res.Headline = s.computeVerdict(detail)
					return res, nil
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
		detail, err := s.GetWork(ctx, userID, matches[0].ID)
		if err == nil {
			res.MatchedBy = "search"
			res.Work = detail
			res.Verdict, res.Headline = s.computeVerdict(detail)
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
		GROUP BY a.id, a.name
		ORDER BY a.name COLLATE NOCASE ASC
	`, userID)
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
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM series ORDER BY name COLLATE NOCASE ASC`)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()

	out := make([]SeriesDetail, 0, len(ids))
	for _, id := range ids {
		sd, err := s.GetSeries(ctx, userID, id)
		if err == nil {
			out = append(out, *sd)
		}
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
		WHERE ws.series_id = ?
		ORDER BY (CASE WHEN ws.position IS NULL THEN 1 ELSE 0 END), ws.position ASC, w.sort_title ASC
	`, seriesID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	sd.Entries = make([]SeriesEntry, 0)
	sd.MissingPositions = make([]int, 0)
	presentInts := make(map[int]bool)
	maxInt := 0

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
			if v >= 1 && math.Floor(v) == v {
				iv := int(v)
				presentInts[iv] = true
				if iv > maxInt {
					maxInt = iv
				}
			}
		}
		if se.PositionLabel == "" && se.Position != nil {
			se.PositionLabel = formatPositionLabel(se.Position)
		}
		sd.Entries = append(sd.Entries, se)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range sd.Entries {
		_ = s.hydrateSummary(ctx, userID, &sd.Entries[i].Work)
		if sd.Entries[i].Work.Owned {
			sd.OwnedBooks++
		}
		if sd.Entries[i].Work.UserStatus == "read" {
			sd.ReadBooks++
		}
	}
	sd.TotalBooks = len(sd.Entries)
	for n := 1; n <= maxInt; n++ {
		if !presentInts[n] {
			sd.MissingPositions = append(sd.MissingPositions, n)
		}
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

	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM works`).Scan(&resp.Summary.TotalWorks)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT work_id), COALESCE(SUM(quantity), 0) FROM copies`).Scan(&resp.Summary.OwnedWorks, &resp.Summary.OwnedCopies)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM authors`).Scan(&resp.Summary.TotalAuthors)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM series`).Scan(&resp.Summary.TotalSeries)
	_ = s.db.QueryRowContext(ctx, `
		SELECT COUNT(DISTINCT c.work_id) FROM copies c
		WHERE COALESCE((SELECT ub.status FROM user_books ub WHERE ub.user_id = ? AND ub.work_id = c.work_id), 'none') IN ('none', 'tbr')
	`, userID).Scan(&resp.Summary.OwnedUnread)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM user_books WHERE user_id = ? AND status = 'tbr'`, userID).Scan(&resp.Summary.TBRCount)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM user_books WHERE user_id = ? AND status = 'reading'`, userID).Scan(&resp.Summary.ReadingCount)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM user_books WHERE user_id = ? AND status = 'read'`, userID).Scan(&resp.Summary.ReadWorks)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM read_runs WHERE user_id = ? AND status = 'finished'`, userID).Scan(&resp.Summary.ReadRunsTotal)

	var avg sql.NullFloat64
	if err := s.db.QueryRowContext(ctx, `SELECT AVG(rating) FROM user_books WHERE user_id = ? AND rating IS NOT NULL`, userID).Scan(&avg); err == nil && avg.Valid {
		v := math.Round(avg.Float64*100) / 100
		resp.Summary.AverageRating = &v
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
