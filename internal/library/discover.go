package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jduncan-rva/onshelf/internal/db"
)

const (
	DiscoverStatusPending             = "pending"
	DiscoverStatusReady               = "ready"
	DiscoverStatusInsufficientHistory = "insufficient_history"
	DiscoverStatusUnavailable         = "unavailable"

	DiscoverMinHistory       = 5
	DiscoverMaxCandidates    = 8
	DiscoverProfileMaxBooks  = 60
	DiscoverReadyTTL         = 7 * 24 * time.Hour
	DiscoverUnavailableRetry = 6 * time.Hour
)

// discoverLibraryWork restricts matching strictly to the caller's own library:
// their own copies (manual or observed ABS), non-none user_books, read runs, or
// Up Next queue. Other members' copies and states never match. Bind userID 4 times.
const discoverLibraryWork = `(` + ownedWork + `
    OR EXISTS (SELECT 1 FROM user_books ub WHERE ub.work_id = w.id AND ub.user_id = ? AND ub.status != 'none')
    OR EXISTS (SELECT 1 FROM read_runs rr WHERE rr.work_id = w.id AND rr.user_id = ?)
    OR EXISTS (SELECT 1 FROM user_up_next uun WHERE uun.work_id = w.id AND uun.user_id = ?))`

const discoverHistoryCountQuery = `
	SELECT COUNT(*) FROM (
		SELECT work_id FROM user_books WHERE user_id = ? AND (status = 'read' OR rating IS NOT NULL)
		UNION
		SELECT work_id FROM read_runs WHERE user_id = ? AND status = 'finished'
	)`

// DiscoverCandidate is one cached, Open Library-verified external recommendation.
type DiscoverCandidate struct {
	ID                 string   `json:"id"`
	Title              string   `json:"title"`
	Authors            []string `json:"authors"`
	OpenLibraryWorkKey string   `json:"openlibrary_work_key,omitempty"`
	ISBN10             string   `json:"isbn10,omitempty"`
	ISBN13             string   `json:"isbn13,omitempty"`
	CoverURL           string   `json:"cover_url,omitempty"`
	FirstPublishedYear *int     `json:"first_published_year,omitempty"`
	Reason             string   `json:"reason"`
}

// DiscoverRail is the caller's cached Discover rail payload served from SQLite.
type DiscoverRail struct {
	Status      string              `json:"status"`
	GeneratedAt *int64              `json:"generated_at"`
	Candidates  []DiscoverCandidate `json:"candidates"`
}

// DiscoverDueUser identifies a user whose Discover rail needs regeneration.
type DiscoverDueUser struct {
	UserID string
}

// DiscoverProfileBook holds non-prose taste and exclusion data for one library book.
// Raw reflection text and impression summary are never selected or represented.
type DiscoverProfileBook struct {
	Title      string   `json:"title"`
	Authors    []string `json:"authors,omitempty"`
	Genres     []string `json:"genres,omitempty"`
	Status     string   `json:"status"`
	Rating     *float64 `json:"rating,omitempty"`
	FinishedAt string   `json:"finished_at,omitempty"`
	ReadCount  int      `json:"read_count,omitempty"`
	Moods      []string `json:"moods,omitempty"`
	Pace       string   `json:"pace,omitempty"`
	Worked     []string `json:"worked,omitempty"`
	Dragged    []string `json:"dragged,omitempty"`
	DNFReason  string   `json:"dnf_reason,omitempty"`
	Keep       string   `json:"keep,omitempty"`
}

// DiscoverProfile is the caller-scoped compact taste profile for Discover generation.
type DiscoverProfile struct {
	HistoryCount int                   `json:"history_count"`
	Books        []DiscoverProfileBook `json:"books"`
}

func requireDiscoverUserID(userID string) error {
	if strings.TrimSpace(userID) == "" {
		return fmt.Errorf("%w: user_id is required", ErrInvalidInput)
	}
	return nil
}

// GetDiscoverRail returns the caller's persisted status and cached candidates.
// Existing candidates remain visible while status is pending or unavailable.
func (s *Store) GetDiscoverRail(ctx context.Context, userID string) (*DiscoverRail, error) {
	if err := requireDiscoverUserID(userID); err != nil {
		return nil, err
	}
	rail := &DiscoverRail{
		Status:     DiscoverStatusPending,
		Candidates: []DiscoverCandidate{},
	}
	var genAt sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT status, generated_at FROM discover_state WHERE user_id = ?`, userID).
		Scan(&rail.Status, &genAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("load discover state: %w", err)
	}
	if genAt.Valid {
		v := genAt.Int64
		rail.GeneratedAt = &v
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, title, authors_json, openlibrary_work_key, isbn10, isbn13, cover_url, first_published_year, reason
		FROM discover_candidates
		WHERE user_id = ?
		ORDER BY position ASC
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("load discover candidates: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		c, err := scanDiscoverCandidate(rows)
		if err != nil {
			return nil, fmt.Errorf("scan discover candidate: %w", err)
		}
		rail.Candidates = append(rail.Candidates, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate discover candidates: %w", err)
	}
	return rail, nil
}

func scanDiscoverCandidate(sc interface{ Scan(...any) error }) (DiscoverCandidate, error) {
	var c DiscoverCandidate
	var authorsRaw string
	var year sql.NullInt64
	if err := sc.Scan(&c.ID, &c.Title, &authorsRaw, &c.OpenLibraryWorkKey, &c.ISBN10, &c.ISBN13, &c.CoverURL, &year, &c.Reason); err != nil {
		return c, err
	}
	c.Authors = decodeStringSlice(authorsRaw)
	if year.Valid {
		y := int(year.Int64)
		c.FirstPublishedYear = &y
	}
	return c, nil
}

// RequestDiscoverRefresh marks the caller pending and records requested_at without
// discarding previously cached candidates or generated_at.
func (s *Store) RequestDiscoverRefresh(ctx context.Context, userID string) error {
	if err := requireDiscoverUserID(userID); err != nil {
		return err
	}
	now := s.now().UnixMilli()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO discover_state (user_id, status, requested_at, generated_at, evaluated_at, last_error, history_count, updated_at)
		VALUES (?, 'pending', ?, NULL, NULL, '', 0, ?)
		ON CONFLICT(user_id) DO UPDATE SET
			status = 'pending',
			requested_at = excluded.requested_at,
			last_error = '',
			updated_at = excluded.updated_at
	`, userID, now, now)
	if err != nil {
		return fmt.Errorf("request discover refresh: %w", err)
	}
	return nil
}

// ListDueDiscoverUsers returns users needing Discover regeneration: never evaluated,
// explicitly refreshed/pending, history count changed since last evaluation, ready
// older than DiscoverReadyTTL, or unavailable older than DiscoverUnavailableRetry.
// insufficient_history users stay quiet until their count changes or they refresh.
func (s *Store) ListDueDiscoverUsers(ctx context.Context) ([]DiscoverDueUser, error) {
	now := s.now().UnixMilli()
	readyCutoff := now - int64(DiscoverReadyTTL/time.Millisecond)
	unavailableCutoff := now - int64(DiscoverUnavailableRetry/time.Millisecond)
	rows, err := s.db.QueryContext(ctx, `
		WITH counts AS (
			SELECT u.id AS user_id,
				(SELECT COUNT(*) FROM (
					SELECT work_id FROM user_books WHERE user_id = u.id AND (status = 'read' OR rating IS NOT NULL)
					UNION
					SELECT work_id FROM read_runs WHERE user_id = u.id AND status = 'finished'
				)) AS history_count
			FROM users u
		)
		SELECT c.user_id
		FROM counts c
		LEFT JOIN discover_state s ON s.user_id = c.user_id
		WHERE s.user_id IS NULL
			OR s.status = 'pending'
			OR s.requested_at IS NOT NULL
			OR s.history_count != c.history_count
			OR (s.status = 'ready' AND (s.generated_at IS NULL OR s.generated_at < ?))
			OR (s.status = 'unavailable' AND (s.evaluated_at IS NULL OR s.evaluated_at < ?))
		ORDER BY (s.requested_at IS NOT NULL) DESC, s.requested_at ASC, (s.user_id IS NULL) DESC, COALESCE(s.evaluated_at, 0) ASC, c.user_id ASC
	`, readyCutoff, unavailableCutoff)
	if err != nil {
		return nil, fmt.Errorf("list due discover users: %w", err)
	}
	defer rows.Close()
	out := []DiscoverDueUser{}
	for rows.Next() {
		var u DiscoverDueUser
		if err := rows.Scan(&u.UserID); err != nil {
			return nil, fmt.Errorf("scan due discover user: %w", err)
		}
		out = append(out, u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate due discover users: %w", err)
	}
	return out, nil
}

// GetDiscoverProfile builds a compact, caller-only taste profile capped at
// DiscoverProfileMaxBooks highest-signal books (HistoryCount stays uncapped;
// write-time exclusions are independent of this cap).
// It queries only ratings, structured impression fields (moods, pace, worked,
// dragged, dnf_reason, keep), genres, statuses, and read history—never
// reflection text or impression summary.
func (s *Store) GetDiscoverProfile(ctx context.Context, userID string) (*DiscoverProfile, error) {
	if err := requireDiscoverUserID(userID); err != nil {
		return nil, err
	}
	profile := &DiscoverProfile{Books: []DiscoverProfileBook{}}
	if err := s.db.QueryRowContext(ctx, discoverHistoryCountQuery, userID, userID).Scan(&profile.HistoryCount); err != nil {
		return nil, fmt.Errorf("count discover history: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT w.title,
			COALESCE((SELECT json_group_array(name) FROM (
				SELECT a.name FROM work_authors wa JOIN authors a ON a.id = wa.author_id
				WHERE wa.work_id = w.id ORDER BY wa.position
			)), '[]'),
			COALESCE(w.genres_json, '[]'),
			COALESCE(ub.status, 'none'),
			ub.rating,
			COALESCE(rr.last_finished_at, ''),
			COALESCE(rr.read_count, 0),
			COALESCE(json_extract(ub.impression_json, '$.moods'), '[]'),
			COALESCE(json_extract(ub.impression_json, '$.pace'), ''),
			COALESCE(json_extract(ub.impression_json, '$.worked'), '[]'),
			COALESCE(json_extract(ub.impression_json, '$.dragged'), '[]'),
			COALESCE(json_extract(ub.impression_json, '$.dnf_reason'), ''),
			COALESCE(json_extract(ub.impression_json, '$.keep'), '')
		FROM works w
		LEFT JOIN user_books ub ON ub.work_id = w.id AND ub.user_id = ?
		LEFT JOIN (
			SELECT work_id, COUNT(*) AS read_count, MAX(finished_at) AS last_finished_at
			FROM read_runs
			WHERE user_id = ? AND status = 'finished'
			GROUP BY work_id
		) rr ON rr.work_id = w.id
		WHERE `+discoverLibraryWork+`
		ORDER BY
			CASE
				WHEN COALESCE(ub.status, 'none') IN ('read', 'dnf') OR ub.rating IS NOT NULL OR COALESCE(rr.read_count, 0) > 0 THEN 0
				WHEN COALESCE(ub.status, 'none') = 'reading' THEN 1
				ELSE 2
			END ASC,
			CASE WHEN
				COALESCE(json_extract(ub.impression_json, '$.moods'), '[]') != '[]'
				OR COALESCE(json_extract(ub.impression_json, '$.pace'), '') != ''
				OR COALESCE(json_extract(ub.impression_json, '$.worked'), '[]') != '[]'
				OR COALESCE(json_extract(ub.impression_json, '$.dragged'), '[]') != '[]'
				OR COALESCE(json_extract(ub.impression_json, '$.dnf_reason'), '') != ''
				OR COALESCE(json_extract(ub.impression_json, '$.keep'), '') != ''
			THEN 0 ELSE 1 END ASC,
			COALESCE(rr.last_finished_at, '') DESC,
			COALESCE(ub.rating, 0) DESC,
			w.sort_title ASC
		LIMIT ?
	`, userID, userID, userID, userID, userID, userID, DiscoverProfileMaxBooks)
	if err != nil {
		return nil, fmt.Errorf("load discover profile: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		b, err := scanDiscoverProfileBook(rows)
		if err != nil {
			return nil, fmt.Errorf("scan discover profile book: %w", err)
		}
		profile.Books = append(profile.Books, b)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate discover profile: %w", err)
	}
	return profile, nil
}

func scanDiscoverProfileBook(rows *sql.Rows) (DiscoverProfileBook, error) {
	var b DiscoverProfileBook
	var authorsRaw, genresRaw, moodsRaw, workedRaw, draggedRaw string
	var rating sql.NullFloat64
	if err := rows.Scan(
		&b.Title, &authorsRaw, &genresRaw, &b.Status, &rating, &b.FinishedAt, &b.ReadCount,
		&moodsRaw, &b.Pace, &workedRaw, &draggedRaw, &b.DNFReason, &b.Keep,
	); err != nil {
		return b, err
	}
	if rating.Valid {
		v := rating.Float64
		b.Rating = &v
	}
	b.Authors = decodeStringSlice(authorsRaw)
	b.Genres = decodeStringSlice(genresRaw)
	b.Moods = decodeStringSlice(moodsRaw)
	b.Worked = decodeStringSlice(workedRaw)
	b.Dragged = decodeStringSlice(draggedRaw)
	return b, nil
}

type discoverExclusions struct {
	olKeys   map[string]bool
	normKeys map[string]bool
	isbn10s  map[string]bool
	isbn13s  map[string]bool
}

func newDiscoverExclusions() discoverExclusions {
	return discoverExclusions{
		olKeys:   map[string]bool{},
		normKeys: map[string]bool{},
		isbn10s:  map[string]bool{},
		isbn13s:  map[string]bool{},
	}
}

func loadDiscoverExclusionsTx(ctx context.Context, tx *sql.Tx, userID string) (discoverExclusions, error) {
	ex := newDiscoverExclusions()
	if err := addLibraryExclusionsTx(ctx, tx, userID, &ex); err != nil {
		return ex, err
	}
	if err := addDismissalExclusionsTx(ctx, tx, userID, &ex); err != nil {
		return ex, err
	}
	return ex, nil
}

func addLibraryExclusionsTx(ctx context.Context, tx *sql.Tx, userID string, ex *discoverExclusions) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT w.openlibrary_work_key, w.normalized_key
		FROM works w
		WHERE `+discoverLibraryWork, userID, userID, userID, userID)
	if err != nil {
		return fmt.Errorf("load library exclusions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var olKey, normKey string
		if err := rows.Scan(&olKey, &normKey); err != nil {
			return err
		}
		markNonEmpty(ex.olKeys, olKey)
		markNonEmpty(ex.normKeys, normKey)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	edRows, err := tx.QueryContext(ctx, `
		SELECT e.isbn10, e.isbn13
		FROM editions e
		JOIN works w ON w.id = e.work_id
		WHERE `+discoverLibraryWork+` AND (e.isbn10 != '' OR e.isbn13 != '')`, userID, userID, userID, userID)
	if err != nil {
		return fmt.Errorf("load library isbn exclusions: %w", err)
	}
	defer edRows.Close()
	for edRows.Next() {
		var i10, i13 string
		if err := edRows.Scan(&i10, &i13); err != nil {
			return err
		}
		markNonEmpty(ex.isbn10s, i10)
		markNonEmpty(ex.isbn13s, i13)
	}
	return edRows.Err()
}

func addDismissalExclusionsTx(ctx context.Context, tx *sql.Tx, userID string, ex *discoverExclusions) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT openlibrary_work_key, normalized_key
		FROM discover_dismissals
		WHERE user_id = ?`, userID)
	if err != nil {
		return fmt.Errorf("load dismissal exclusions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var olKey, normKey string
		if err := rows.Scan(&olKey, &normKey); err != nil {
			return err
		}
		markNonEmpty(ex.olKeys, olKey)
		markNonEmpty(ex.normKeys, normKey)
	}
	return rows.Err()
}

func markNonEmpty(m map[string]bool, val string) {
	if v := strings.TrimSpace(val); v != "" {
		m[v] = true
	}
}

func (ex *discoverExclusions) matches(olKey, normKey, isbn10, isbn13 string) bool {
	return (olKey != "" && ex.olKeys[olKey]) ||
		(normKey != "" && ex.normKeys[normKey]) ||
		(isbn10 != "" && ex.isbn10s[isbn10]) ||
		(isbn13 != "" && ex.isbn13s[isbn13])
}

func (ex *discoverExclusions) add(olKey, normKey, isbn10, isbn13 string) {
	markNonEmpty(ex.olKeys, olKey)
	markNonEmpty(ex.normKeys, normKey)
	markNonEmpty(ex.isbn10s, isbn10)
	markNonEmpty(ex.isbn13s, isbn13)
}

func normalizeDiscoverCandidate(c DiscoverCandidate) (DiscoverCandidate, string, bool) {
	c.Title = strings.TrimSpace(c.Title)
	if c.Title == "" {
		return c, "", false
	}
	c.Authors = decodeStringSlice(encodeStringSlice(c.Authors))
	c.OpenLibraryWorkKey = strings.TrimSpace(c.OpenLibraryWorkKey)
	c.CoverURL = strings.TrimSpace(c.CoverURL)
	c.Reason = strings.TrimSpace(c.Reason)
	c.ISBN10 = strings.TrimSpace(c.ISBN10)
	c.ISBN13 = strings.TrimSpace(c.ISBN13)
	if i10, i13, ok := NormalizeISBN(c.ISBN13); ok {
		c.ISBN10, c.ISBN13 = i10, i13
	} else if i10, i13, ok := NormalizeISBN(c.ISBN10); ok {
		c.ISBN10, c.ISBN13 = i10, i13
	}
	primaryAuthor := ""
	if len(c.Authors) > 0 {
		primaryAuthor = c.Authors[0]
	}
	return c, WorkNormalizedKey(c.Title, primaryAuthor), true
}

func filterDiscoverCandidates(candidates []DiscoverCandidate, ex *discoverExclusions) []DiscoverCandidate {
	kept := make([]DiscoverCandidate, 0, min(len(candidates), DiscoverMaxCandidates))
	for _, raw := range candidates {
		c, normKey, ok := normalizeDiscoverCandidate(raw)
		if !ok || ex.matches(c.OpenLibraryWorkKey, normKey, c.ISBN10, c.ISBN13) {
			continue
		}
		ex.add(c.OpenLibraryWorkKey, normKey, c.ISBN10, c.ISBN13)
		c.ID = db.NewID()
		kept = append(kept, c)
		if len(kept) >= DiscoverMaxCandidates {
			break
		}
	}
	return kept
}

// ReplaceDiscoverCandidates atomically filters candidates against the caller's
// own library and dismissals, deduplicates, caps at DiscoverMaxCandidates, replaces
// the cached rail, and marks state ready. Dismissals are never removed.
func (s *Store) ReplaceDiscoverCandidates(ctx context.Context, userID string, candidates []DiscoverCandidate, historyCount int) error {
	_, err := s.replaceDiscoverCandidates(ctx, userID, candidates, historyCount, false)
	return err
}

// ReplaceDiscoverCandidatesIfAny atomically filters candidates against the
// caller's own library and dismissals, deduplicates, and caps at
// DiscoverMaxCandidates. When nothing survives, it leaves discover_candidates
// and discover_state untouched and returns (false, nil). Otherwise it replaces
// the cached rail, marks state ready, and returns (true, nil).
func (s *Store) ReplaceDiscoverCandidatesIfAny(ctx context.Context, userID string, candidates []DiscoverCandidate, historyCount int) (bool, error) {
	return s.replaceDiscoverCandidates(ctx, userID, candidates, historyCount, true)
}

func (s *Store) replaceDiscoverCandidates(ctx context.Context, userID string, candidates []DiscoverCandidate, historyCount int, requireSurvivor bool) (bool, error) {
	if err := requireDiscoverUserID(userID); err != nil {
		return false, err
	}
	if historyCount < 0 {
		return false, fmt.Errorf("%w: history_count cannot be negative", ErrInvalidInput)
	}
	now := s.now().UnixMilli()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	ex, err := loadDiscoverExclusionsTx(ctx, tx, userID)
	if err != nil {
		return false, err
	}
	kept := filterDiscoverCandidates(candidates, &ex)
	if requireSurvivor && len(kept) == 0 {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM discover_candidates WHERE user_id = ?`, userID); err != nil {
		return false, fmt.Errorf("clear discover candidates: %w", err)
	}
	for i, c := range kept {
		var year any
		if c.FirstPublishedYear != nil {
			year = *c.FirstPublishedYear
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO discover_candidates (
				id, user_id, position, title, authors_json, openlibrary_work_key,
				isbn10, isbn13, cover_url, first_published_year, reason, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, c.ID, userID, i, c.Title, encodeStringSlice(c.Authors), c.OpenLibraryWorkKey,
			c.ISBN10, c.ISBN13, c.CoverURL, year, c.Reason, now); err != nil {
			return false, fmt.Errorf("insert discover candidate: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO discover_state (user_id, status, requested_at, generated_at, evaluated_at, last_error, history_count, updated_at)
		VALUES (?, 'ready', NULL, ?, ?, '', ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET
			status = 'ready',
			requested_at = NULL,
			generated_at = excluded.generated_at,
			evaluated_at = excluded.evaluated_at,
			last_error = '',
			history_count = excluded.history_count,
			updated_at = excluded.updated_at
	`, userID, now, now, historyCount, now); err != nil {
		return false, fmt.Errorf("update discover ready state: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// SetDiscoverStatus records insufficient_history or unavailable without touching
// previously cached candidates or generated_at.
func (s *Store) SetDiscoverStatus(ctx context.Context, userID, status, lastError string, historyCount int) error {
	if err := requireDiscoverUserID(userID); err != nil {
		return err
	}
	if status != DiscoverStatusInsufficientHistory && status != DiscoverStatusUnavailable {
		return fmt.Errorf("%w: invalid non-ready discover status %q", ErrInvalidInput, status)
	}
	if historyCount < 0 {
		return fmt.Errorf("%w: history_count cannot be negative", ErrInvalidInput)
	}
	now := s.now().UnixMilli()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO discover_state (user_id, status, requested_at, generated_at, evaluated_at, last_error, history_count, updated_at)
		VALUES (?, ?, NULL, NULL, ?, ?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET
			status = excluded.status,
			requested_at = NULL,
			evaluated_at = excluded.evaluated_at,
			last_error = excluded.last_error,
			history_count = excluded.history_count,
			updated_at = excluded.updated_at
	`, userID, status, now, strings.TrimSpace(lastError), historyCount, now)
	if err != nil {
		return fmt.Errorf("set discover status: %w", err)
	}
	return nil
}

// DismissDiscoverCandidate deletes one caller-owned candidate and persists its
// dismissal (OL work key plus normalized title/first author) across future replaces.
func (s *Store) DismissDiscoverCandidate(ctx context.Context, userID, candidateID string) error {
	if err := requireDiscoverUserID(userID); err != nil {
		return err
	}
	if strings.TrimSpace(candidateID) == "" {
		return ErrNotFound
	}
	now := s.now().UnixMilli()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var title, authorsRaw, olKey string
	err = tx.QueryRowContext(ctx, `
		SELECT title, authors_json, openlibrary_work_key
		FROM discover_candidates
		WHERE id = ? AND user_id = ?
	`, candidateID, userID).Scan(&title, &authorsRaw, &olKey)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("load discover candidate: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM discover_candidates WHERE id = ? AND user_id = ?`, candidateID, userID); err != nil {
		return fmt.Errorf("delete discover candidate: %w", err)
	}
	authors := decodeStringSlice(authorsRaw)
	primaryAuthor := ""
	if len(authors) > 0 {
		primaryAuthor = authors[0]
	}
	normKey := WorkNormalizedKey(title, primaryAuthor)
	olKey = strings.TrimSpace(olKey)
	if olKey != "" || normKey != "" {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO discover_dismissals (id, user_id, openlibrary_work_key, normalized_key, created_at)
			SELECT ?, ?, ?, ?, ?
			WHERE NOT EXISTS (
				SELECT 1 FROM discover_dismissals
				WHERE user_id = ? AND openlibrary_work_key = ? AND normalized_key = ?
			)
		`, db.NewID(), userID, olKey, normKey, now, userID, olKey, normKey); err != nil {
			return fmt.Errorf("persist discover dismissal: %w", err)
		}
	}
	return tx.Commit()
}

// WishlistDiscoverCandidate commits the caller-owned candidate as unowned TBR
// (preserving any existing non-none status), then removes it from Discover.
func (s *Store) WishlistDiscoverCandidate(ctx context.Context, userID, candidateID string) (*WorkDetail, error) {
	if err := requireDiscoverUserID(userID); err != nil {
		return nil, err
	}
	if strings.TrimSpace(candidateID) == "" {
		return nil, ErrNotFound
	}
	row := s.db.QueryRowContext(ctx, `
		SELECT id, title, authors_json, openlibrary_work_key, isbn10, isbn13, cover_url, first_published_year, reason
		FROM discover_candidates
		WHERE id = ? AND user_id = ?
	`, candidateID, userID)
	cand, err := scanDiscoverCandidate(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load discover candidate: %w", err)
	}
	isbn := cand.ISBN13
	if isbn == "" {
		isbn = cand.ISBN10
	}
	res, err := s.CommitWork(ctx, userID, CreateWorkInput{
		Title:              cand.Title,
		Authors:            cand.Authors,
		FirstPublishedYear: cand.FirstPublishedYear,
		OpenLibraryWorkKey: cand.OpenLibraryWorkKey,
		ISBN:               isbn,
		CoverSourceURL:     cand.CoverURL,
		Owned:              false,
		Status:             "tbr",
		StatusIfUnset:      true,
	})
	if err != nil {
		return nil, err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM discover_candidates WHERE id = ? AND user_id = ?`, candidateID, userID); err != nil {
		return nil, fmt.Errorf("delete wishlisted discover candidate: %w", err)
	}
	return s.GetWork(ctx, userID, res.WorkID)
}
