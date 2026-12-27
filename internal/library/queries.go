package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/db"
)

func (s *Store) loadEditions(ctx context.Context, workID string) ([]Edition, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, work_id, isbn10, isbn13, asin, format, title, publisher, published_year, page_count, duration_seconds, language
		FROM editions WHERE work_id = ? ORDER BY created_at ASC, id ASC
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

// copyKindleASINColumn is a Kindle copy's linked ebook edition ASIN (alias c), or ”.
const copyKindleASINColumn = `COALESCE(CASE WHEN c.provider = 'kindle' THEN
		(SELECT e.asin FROM editions e WHERE e.id = c.edition_id AND e.format = 'ebook') END, '')`

// copyColumns selects the columns read by scanCopy (alias c); keep them in sync.
const copyColumns = `c.id, c.work_id, COALESCE(c.edition_id, ''), c.format, c.quantity, COALESCE(c.owner_user_id, ''),
		c.lent_to, c.notes, c.acquired_at, c.source, c.audiobookshelf_url, c.provider, ` + copyKindleASINColumn + `,
		c.created_at, c.updated_at`

func scanCopy(row rowScanner, c *Copy) error {
	return row.Scan(&c.ID, &c.WorkID, &c.EditionID, &c.Format, &c.Quantity, &c.OwnerUserID, &c.LentTo, &c.Notes,
		&c.AcquiredAt, &c.Source, &c.AudiobookshelfURL, &c.Provider, &c.KindleASIN, &c.CreatedAt, &c.UpdatedAt)
}

func (s *Store) loadCopies(ctx context.Context, userID, workID string) ([]Copy, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+copyColumns+`
		FROM copies c WHERE work_id = ? AND `+ownedCopy+` ORDER BY created_at ASC
	`, workID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Copy, 0)
	for rows.Next() {
		var c Copy
		if err := scanCopy(rows, &c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// userBookSelect is the single user_books projection decoded by readUserBook.
const userBookSelect = `
	SELECT status, rating, reflection, tags_json, impression_json, impression_locked, impression_overflow_json, date_added, updated_at
	FROM user_books WHERE user_id = ? AND work_id = ?
`

// readUserBook fills b (whose UserID and WorkID identify the row) from user_books.
// It reports false and leaves b untouched when the row does not exist.
func readUserBook(ctx context.Context, q rowQuerier, b *UserBook) (bool, error) {
	var tagsJSON string
	var impressionJSON, overflowJSON sql.NullString
	err := q.QueryRowContext(ctx, userBookSelect, b.UserID, b.WorkID).
		Scan(&b.Status, &b.Rating, &b.Reflection, &tagsJSON, &impressionJSON, &b.ImpressionLocked, &overflowJSON, &b.DateAdded, &b.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	b.Tags = decodeStringSlice(tagsJSON)
	return true, decodeImpression(b, impressionJSON, overflowJSON)
}

func (s *Store) loadUserBook(ctx context.Context, userID, workID string) (UserBook, error) {
	book := UserBook{UserID: userID, WorkID: workID, Status: "none", Tags: []string{}}
	if userID == "" {
		return book, nil
	}
	found, err := readUserBook(ctx, s.db, &book)
	if err != nil || !found {
		return book, err
	}
	return book, loadExtraction(ctx, s.db, &book)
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
	ws.OwnedCopies, ws.OwnedFormats, ws.AudiobookshelfURL = deriveOwnership(copies)
	ws.KindleURL = kindleURLFor(copies)
	ws.Owned = ws.OwnedCopies > 0
	ws.UserStatus, ws.UserRating, ws.Tags = book.Status, book.Rating, book.Tags
}

func (s *Store) GetWork(ctx context.Context, userID, workID string) (*WorkDetail, error) {
	return s.getWork(ctx, userID, workID, false)
}

func (s *Store) getWork(ctx context.Context, userID, workID string, family bool) (*WorkDetail, error) {
	visibility := checkVisibility(family)
	var d WorkDetail
	var coverPath, overridesJSON string
	err := s.db.QueryRowContext(ctx, `
		SELECT id, title, sort_title, description, first_published_year,
		       openlibrary_work_key, hardcover_book_id, cover_path,
		       metadata_overrides_json, enrichment_status, enrichment_error,
		       index_tags_status, index_tags_error, updated_at,
		       (SELECT position FROM user_up_next WHERE work_id = w.id AND user_id = ?)
		FROM works w WHERE id = ? AND `+visibility+`
	`, userID, workID, userID, userID, userID, userID).Scan(
		&d.ID, &d.Title, &d.SortTitle, &d.Description, &d.FirstPublishedYear,
		&d.OpenLibraryWorkKey, &d.HardcoverBookID, &coverPath,
		&overridesJSON, &d.EnrichmentStatus, &d.EnrichmentError,
		&d.IndexTagsStatus, &d.IndexTagsError, &d.UpdatedAt, &d.UpNextPosition,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	d.HasCover = coverPath != ""
	d.MetadataOverrides = decodeStringSlice(overridesJSON)

	if err := s.hydrateCatalogBatch(ctx, []string{d.ID}, map[string]*WorkSummary{d.ID: &d.WorkSummary}); err != nil {
		return nil, err
	}
	d.Editions, err = s.loadEditions(ctx, workID)
	if err != nil {
		return nil, err
	}
	d.Copies, err = s.loadCopies(ctx, userID, workID)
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
	d.ContentWarnings, err = s.loadContentWarnings(ctx, workID)
	if err != nil {
		return nil, err
	}
	d.DismissedContentWarnings, err = s.loadContentWarningDismissals(ctx, workID)
	if err != nil {
		return nil, err
	}
	if err := s.overlayWorkOpenWarnings(ctx, &d); err != nil {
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

// ListWorks is the plain lexical works listing (no query embedding or reranking).
func (s *Store) ListWorks(ctx context.Context, userID string, f ListFilter) ([]WorkSummary, int, error) {
	res, err := s.SearchWorks(ctx, userID, f, SearchProviders{})
	return res.Works, res.Total, err
}

// listWorks is ListWorks without the page-size clamp.
func (s *Store) listWorks(ctx context.Context, userID string, f ListFilter) ([]WorkSummary, int, error) {
	res, err := s.searchWorks(ctx, userID, f, SearchProviders{})
	return res.Works, res.Total, err
}

// lexicalWorks runs the FTS5 match, retrying with conservative typo tolerance
// when strict prefix matching found no eligible work.
func (s *Store) lexicalWorks(ctx context.Context, userID string, f ListFilter, m searchMatch) ([]WorkSummary, int, error) {
	items, total, err := s.queryWorks(ctx, userID, f, m)
	if err != nil || total > 0 || m.text == "" {
		return items, total, err
	}
	fuzzy, err := s.typoMatch(ctx, userID, f, m.text)
	if err != nil || fuzzy == nil {
		return items, total, err
	}
	return s.queryWorks(ctx, userID, f, *fuzzy)
}

func (s *Store) queryWorks(ctx context.Context, userID string, f ListFilter, m searchMatch) ([]WorkSummary, int, error) {
	whereSQL, args := listWorksWhere(userID, f, m)

	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM works w WHERE `+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count works: %w", err)
	}

	orderSQL, orderArgs := listWorksOrder(userID, f.Sort, m)
	join, joinArgs := "", []any{}
	if f.Sort == "relevance" {
		join, joinArgs = m.join, m.joinArgs
	}
	querySQL := `
		SELECT ` + workSummaryColumns + `
		FROM works w ` + join + `
		WHERE ` + whereSQL + `
		ORDER BY ` + orderSQL + `, w.id ASC
		LIMIT ? OFFSET ?
	`
	qArgs := append(append(append(joinArgs, args...), orderArgs...), f.Limit, f.Offset)
	rows, err := s.db.QueryContext(ctx, querySQL, qArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("list works: %w", err)
	}
	defer rows.Close()

	out := make([]WorkSummary, 0)
	for rows.Next() {
		var ws WorkSummary
		if err := scanWorkSummary(rows, &ws); err != nil {
			return nil, 0, err
		}
		out = append(out, ws)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	rows.Close()

	summaries := make([]*WorkSummary, len(out))
	for i := range out {
		summaries[i] = &out[i]
	}
	if err := s.hydrateSummaries(ctx, userID, summaries); err != nil {
		return nil, 0, fmt.Errorf("hydrate works: %w", err)
	}
	return out, total, nil
}

// workSummaryColumns selects the columns read by scanWorkSummary; keep them in sync.
const workSummaryColumns = `w.id, w.title, w.sort_title, w.description, w.first_published_year,
		       w.openlibrary_work_key, w.hardcover_book_id, w.cover_path, w.enrichment_status, w.updated_at`

type rowScanner interface {
	Scan(dest ...any) error
}

// scanWorkSummary scans workSummaryColumns followed by any extra destinations.
func scanWorkSummary(row rowScanner, ws *WorkSummary, extra ...any) error {
	var coverPath string
	dest := []any{&ws.ID, &ws.Title, &ws.SortTitle, &ws.Description, &ws.FirstPublishedYear,
		&ws.OpenLibraryWorkKey, &ws.HardcoverBookID, &coverPath, &ws.EnrichmentStatus, &ws.UpdatedAt}
	if err := row.Scan(append(dest, extra...)...); err != nil {
		return err
	}
	ws.HasCover = coverPath != ""
	return nil
}

func listWorksWhere(userID string, f ListFilter, m searchMatch) (string, []any) {
	where := []string{checkVisibility(f.family)}
	args := []any{userID, userID, userID, userID}

	where = append(where, m.where...)
	args = append(args, m.args...)

	axisClauses, axisArgs := axisFilterClauses(userID, f.Ownership, f.ReadingState)
	where = append(where, axisClauses...)
	args = append(args, axisArgs...)
	if clause := formatFilterClause(f.Format); clause != "" {
		where = append(where, clause)
		args = append(args, userID)
	}
	if clause := providerFilterClause(f.Provider); clause != "" {
		where = append(where, clause)
		args = append(args, userID)
	}

	if f.AuthorID != "" {
		where = append(where, `EXISTS (SELECT 1 FROM work_authors wa WHERE wa.work_id = w.id AND wa.author_id = ?)`)
		args = append(args, f.AuthorID)
	}
	if f.SeriesID != "" {
		where = append(where, `EXISTS (SELECT 1 FROM work_series ws WHERE ws.work_id = w.id AND ws.series_id = ?)`)
		args = append(args, f.SeriesID)
	}

	structured, structuredArgs := structuredFilterClauses(userID, f)
	where = append(where, structured...)
	args = append(args, structuredArgs...)
	clauses, impressionArgs := impressionFilterClauses(userID, f)
	where = append(where, clauses...)
	args = append(args, impressionArgs...)
	return strings.Join(where, " AND "), args
}

func normalizeOwnershipFilter(raw string) (string, error) {
	if raw == "" {
		return "all", nil
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "all":
		return "all", nil
	case "owned":
		return "owned", nil
	case "not_owned":
		return "not_owned", nil
	default:
		return "", fmt.Errorf("%w: invalid ownership filter %q (expected all, owned, or not_owned)", ErrInvalidInput, raw)
	}
}

func normalizeReadingStateFilter(raw string) (string, error) {
	if raw == "" {
		return "all", nil
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "all", "unread", "tbr", "up_next", "reading", "read", "dnf":
		return strings.ToLower(strings.TrimSpace(raw)), nil
	default:
		return "", fmt.Errorf("%w: invalid reading_state filter %q (expected all, unread, tbr, up_next, reading, read, or dnf)", ErrInvalidInput, raw)
	}
}

func normalizeLegacyFilter(raw string) (ownership, readingState string, nonDefault bool, err error) {
	if raw == "" {
		return "all", "all", false, nil
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "all":
		return "all", "all", false, nil
	case "owned":
		return "owned", "all", true, nil
	case "owned_unread":
		return "owned", "unread", true, nil
	case "unowned_tbr":
		return "not_owned", "tbr", true, nil
	case "tbr", "reading", "read", "dnf", "up_next":
		return "all", strings.ToLower(strings.TrimSpace(raw)), true, nil
	default:
		return "", "", false, fmt.Errorf("%w: invalid filter %q", ErrInvalidInput, raw)
	}
}

func normalizeListFilter(f ListFilter) (ListFilter, error) {
	format, err := normalizeFormatFilter(f.Format)
	if err != nil {
		return f, err
	}
	provider, err := normalizeProviderFilter(f.Provider)
	if err != nil {
		return f, err
	}
	ownership, err := normalizeOwnershipFilter(f.Ownership)
	if err != nil {
		return f, err
	}
	readingState, err := normalizeReadingStateFilter(f.ReadingState)
	if err != nil {
		return f, err
	}
	legacyOwnership, legacyReading, nonDefaultLegacy, err := normalizeLegacyFilter(f.Filter)
	if err != nil {
		return f, err
	}
	if nonDefaultLegacy && (ownership != "all" || readingState != "all") {
		return f, fmt.Errorf("%w: cannot combine legacy filter %q with ownership or reading_state", ErrInvalidInput, f.Filter)
	}
	if nonDefaultLegacy {
		ownership, readingState = legacyOwnership, legacyReading
	}
	f.Filter = ""
	f.Ownership = ownership
	f.ReadingState = readingState
	f.Format = format
	f.Provider = provider
	if err := validateImpressionFilters(f); err != nil {
		return f, err
	}
	return normalizeStructuredFilters(f)
}

// axisFilterClauses returns independent ownership and caller-scoped reading-state predicates.
// Wishlist is ownership=not_owned with reading_state=tbr (matching Stats summary.unowned_tbr),
// and Owned & Unread is ownership=owned with reading_state=unread (matching Stats summary.owned_unread).
func axisFilterClauses(userID, ownership, readingState string) ([]string, []any) {
	var clauses []string
	var args []any
	switch ownership {
	case "owned":
		clauses = append(clauses, ownedWork)
		args = append(args, userID)
	case "not_owned":
		clauses = append(clauses, "NOT "+ownedWork)
		args = append(args, userID)
	}
	switch readingState {
	case "unread":
		clauses = append(clauses, `COALESCE((SELECT ub.status FROM user_books ub WHERE ub.user_id = ? AND ub.work_id = w.id), 'none') IN ('none', 'tbr')`)
		args = append(args, userID)
	case "up_next":
		clauses = append(clauses, `EXISTS (SELECT 1 FROM user_up_next WHERE work_id = w.id AND user_id = ?)`)
		args = append(args, userID)
	case "tbr", "reading", "read", "dnf":
		clauses = append(clauses, `EXISTS (SELECT 1 FROM user_books ub WHERE ub.user_id = ? AND ub.work_id = w.id AND ub.status = ?)`)
		args = append(args, userID, readingState)
	}
	return clauses, args
}

func listWorksOrder(userID, sortBy string, m searchMatch) (string, []any) {
	switch sortBy {
	case "relevance":
		if m.order != "" {
			return m.order + ", w.sort_title ASC", m.orderArgs
		}
		return "w.updated_at DESC, w.sort_title ASC", nil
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
	case "added":
		return `(SELECT NULLIF(ub.date_added, '') FROM user_books ub WHERE ub.user_id = ? AND ub.work_id = w.id) DESC NULLS LAST, w.sort_title ASC`, []any{userID}
	case "rating":
		return `COALESCE((SELECT ub.rating FROM user_books ub WHERE ub.user_id = ? AND ub.work_id = w.id), 0) DESC, w.sort_title ASC`, []any{userID}
	case "finished":
		return `COALESCE((SELECT MAX(rr.finished_at) FROM read_runs rr
			WHERE rr.user_id = ? AND rr.work_id = w.id AND rr.status = 'finished'), '') DESC, w.sort_title ASC`, []any{userID}
	default:
		return "w.updated_at DESC, w.sort_title ASC", nil
	}
}

// CheckBook executes the Bookstore Verdict lookup: exact ISBN, Kindle ASIN/link/share,
// upstream work-key cross-match, or FTS title/author.
func (s *Store) CheckBook(ctx context.Context, userID, query string, resolver Resolver) (*CheckResult, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, fmt.Errorf("%w: query q is required", ErrInvalidInput)
	}
	parsed := ParseLookupInput(q)
	res := &CheckResult{Query: q, ASIN: parsed.ASIN, InputKind: parsed.Kind, InputNotice: parsed.Notice}
	if parsed.Kind == LookupKindShortLink {
		res.CheckVerdict = CheckVerdict{
			MatchedBy: "none", Verdict: "not_in_library", Headline: "Not in your library",
			ContentWarnings: []ContentWarning{}, ContentWarningStatus: ContentWarningStatusUnreviewed,
		}
		return res, nil
	}
	var detail *WorkDetail
	var by string
	var fallback OpenWarningsQuery
	var err error
	switch parsed.Kind {
	case LookupKindISBN:
		fallback = OpenWarningsQuery{ISBN10: parsed.ISBN10, ISBN13: parsed.ISBN13}
		detail, by, err = s.resolveISBNCheck(ctx, userID, parsed.ISBN10, parsed.ISBN13, resolver, res)
	case LookupKindASIN, LookupKindKindleLink:
		detail, by, err = s.resolveASINCheck(ctx, userID, parsed.ASIN, parsed.Text, resolver, res)
	default:
		detail, by, err = s.resolveTextCheck(ctx, userID, parsed.Text, resolver, res, "")
	}
	if err != nil {
		return nil, err
	}
	if len(res.Candidates) > 0 {
		res.CheckVerdict = res.Candidates[0].CheckVerdict
	} else if err := s.fillVerdict(ctx, userID, detail, by, res.Candidate, fallback, &res.CheckVerdict); err != nil {
		return nil, err
	}
	return res, nil
}

// resolveASINCheck checks the caller's visible and family-owned catalog by ASIN
// first, then resolves upstream via LookupASIN, falling back to text search
// when no match is found and a URL slug or share title is available.
func (s *Store) resolveASINCheck(ctx context.Context, userID, asin, text string, resolver Resolver, res *CheckResult) (*WorkDetail, string, error) {
	match, err := findWorkByMatch(ctx, s.db, "", "", asin, "", "", "")
	if err != nil {
		return nil, "", err
	}
	detail, err := s.visibleCheckWork(ctx, userID, match.workID)
	if err != nil || detail != nil {
		return detail, match.by, err
	}
	if resolver != nil {
		cand, err := resolver.LookupASIN(ctx, asin)
		if err != nil {
			res.LookupError = err.Error()
			return nil, "", nil
		}
		if cand != nil {
			cand.ASIN = asin
			res.Candidate = cand
			return s.matchCandidate(ctx, userID, cand)
		}
	}
	if text != "" {
		return s.resolveTextCheck(ctx, userID, text, resolver, res, asin)
	}
	return nil, "", nil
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
	asin, _ := NormalizeASIN(cand.ASIN)
	match, err := findWorkByMatch(ctx, s.db, cand.ISBN10, cand.ISBN13, asin, cand.OpenLibraryWorkKey, cand.Title, primaryAuthor)
	if err != nil {
		return nil, "", err
	}
	detail, err := s.visibleCheckWork(ctx, userID, match.workID)
	return detail, "work_" + match.by, err
}

// resolveTextCheck runs the visibility-filtered title/author search and
// selects the top match. Only on a local miss does it ask the resolver's
// catalog search, returning each candidate with its own Work-level verdict and
// the first candidate as the initial choice. When attachASIN is non-empty, it
// is attached onto every returned candidate.
func (s *Store) resolveTextCheck(ctx context.Context, userID, q string, resolver Resolver, res *CheckResult, attachASIN string) (*WorkDetail, string, error) {
	// Input with no searchable terms (e.g. "!!!") must not fall through to an
	// unfiltered ListWorks or an upstream search: it is simply not in the library.
	if db.FTSQuery(q) == "" {
		return nil, "", nil
	}
	matches, _, err := s.ListWorks(ctx, userID, ListFilter{Query: q, Limit: 8, family: true})
	if err != nil {
		return nil, "", err
	}
	res.Matches = matches
	if len(matches) > 0 {
		detail, err := s.visibleCheckWork(ctx, userID, matches[0].ID)
		return detail, "search", err
	}
	if resolver == nil {
		return nil, "", nil
	}
	found, err := resolver.Search(ctx, q)
	if err != nil {
		res.LookupError = err.Error()
		return nil, "", nil
	}
	var first *WorkDetail
	firstBy := ""
	for i, cand := range found {
		if attachASIN != "" {
			cand.ASIN = attachASIN
		}
		detail, by, err := s.matchCandidate(ctx, userID, &cand)
		if err != nil {
			return nil, "", err
		}
		cc := CheckCandidate{Candidate: cand}
		if err := s.fillVerdict(ctx, userID, detail, by, &cand, OpenWarningsQuery{}, &cc.CheckVerdict); err != nil {
			return nil, "", err
		}
		res.Candidates = append(res.Candidates, cc)
		if i == 0 {
			first, firstBy = detail, by
		}
	}
	if len(res.Candidates) > 0 {
		res.Candidate = &res.Candidates[0].Candidate
	}
	return first, firstBy, nil
}

func (s *Store) ListAuthors(ctx context.Context, userID string) ([]AuthorListItem, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT a.id, a.name, a.photo_path, a.short_description,
		       COUNT(DISTINCT wa.work_id) AS total_works,
		       COUNT(DISTINCT CASE WHEN `+ownedWork+` THEN wa.work_id END) AS owned_works,
		       COUNT(DISTINCT CASE WHEN EXISTS (SELECT 1 FROM user_books ub WHERE ub.work_id = wa.work_id AND ub.user_id = ? AND ub.status = 'read') THEN wa.work_id END) AS read_works
		FROM authors a
		JOIN work_authors wa ON wa.author_id = a.id
		JOIN works w ON w.id = wa.work_id
		WHERE `+visibleWork+`
		GROUP BY a.id, a.name, a.photo_path, a.short_description
		ORDER BY a.name COLLATE NOCASE ASC
	`, userID, userID, userID, userID, userID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AuthorListItem, 0)
	for rows.Next() {
		var a AuthorListItem
		var photoPath string
		if err := rows.Scan(&a.ID, &a.Name, &photoPath, &a.ShortDescription, &a.TotalWorks, &a.OwnedWorks, &a.ReadWorks); err != nil {
			return nil, err
		}
		if photoPath != "" {
			a.HasPhoto = true
			a.PhotoURL = authorPhotoURL(a.ID)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
