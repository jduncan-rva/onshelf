package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jduncan-rva/onshelf/internal/db"
)

var (
	ErrNotFound     = errors.New("not found")
	ErrInvalidInput = errors.New("invalid input")
)

type Store struct {
	db        *sql.DB
	coversDir string
	now       func() time.Time
}

func NewStore(conn *sql.DB, coversDir string) *Store {
	return &Store{
		db:        conn,
		coversDir: coversDir,
		now:       time.Now,
	}
}

func (s *Store) CoversDir() string { return s.coversDir }

// Resolver is satisfied by metadata.Resolver so CheckBook can resolve unknown ISBNs to works.
type Resolver interface {
	LookupISBN(ctx context.Context, isbn string) (*CandidateBook, error)
}

type CreateWorkInput struct {
	Title              string   `json:"title"`
	Authors            []string `json:"authors"`
	Description        string   `json:"description"`
	FirstPublishedYear *int     `json:"first_published_year"`
	OpenLibraryWorkKey string   `json:"openlibrary_work_key"`
	HardcoverBookID    *int     `json:"hardcover_book_id"`
	SeriesName         string   `json:"series_name"`
	SeriesPosition     *float64 `json:"series_position"`
	ISBN               string   `json:"isbn"`
	ASIN               string   `json:"asin"`
	Format             string   `json:"format"`
	Publisher          string   `json:"publisher"`
	PageCount          *int     `json:"page_count"`
	Language           string   `json:"language"`
	CoverSourceURL     string   `json:"cover_source_url"`
	Owned              bool     `json:"owned"`
	ShelfLocation      string   `json:"shelf_location"`
	Status             string   `json:"status"`
	Rating             *float64 `json:"rating"`
	Tags               []string `json:"tags"`
	EnrichmentStatus   string   `json:"enrichment_status"`
}

type UpdateWorkInput struct {
	Title              *string  `json:"title"`
	Authors            []string `json:"authors"`
	SetAuthors         bool     `json:"set_authors"`
	Description        *string  `json:"description"`
	FirstPublishedYear *int     `json:"first_published_year"`
	SeriesName         *string  `json:"series_name"`
	SeriesPosition     *float64 `json:"series_position"`
	ClearSeries        bool     `json:"clear_series"`
	PageCount          *int     `json:"page_count"`
	ISBN               *string  `json:"isbn"`
	Format             *string  `json:"format"`
}

type CopyInput struct {
	EditionID     string `json:"edition_id"`
	Format        string `json:"format"`
	Quantity      int    `json:"quantity"`
	ShelfLocation string `json:"shelf_location"`
	LentTo        string `json:"lent_to"`
	Notes         string `json:"notes"`
	AcquiredAt    string `json:"acquired_at"`
	Source        string `json:"source"`
}

type UserStateInput struct {
	Status       *string  `json:"status"`
	Rating       *float64 `json:"rating"`
	ClearRating  bool     `json:"clear_rating"`
	Review       *string  `json:"review"`
	PrivateNotes *string  `json:"private_notes"`
	Tags         []string `json:"tags"`
	Moods        []string `json:"moods"`
	Pace         *string  `json:"pace"`
	DateAdded    *string  `json:"date_added"`
}

type ReadRunInput struct {
	EditionID       string `json:"edition_id"`
	Format          string `json:"format"`
	Status          string `json:"status"`
	StartedAt       string `json:"started_at"`
	FinishedAt      string `json:"finished_at"`
	PagesRead       *int   `json:"pages_read"`
	DurationSeconds *int   `json:"duration_seconds"`
	Source          string `json:"source"`
	SourceKey       string `json:"source_key"`
}

func validateStatus(s string) bool {
	switch s {
	case "none", "tbr", "reading", "read", "dnf":
		return true
	}
	return false
}

func validateRunStatus(s string) bool {
	switch s {
	case "reading", "finished", "dnf":
		return true
	}
	return false
}

func validateRating(r *float64) error {
	if r == nil {
		return nil
	}
	v := *r
	if v < 0.25 || v > 5.0 {
		return fmt.Errorf("%w: rating must be between 0.25 and 5.0", ErrInvalidInput)
	}
	// Round check for quarter-star steps
	if math.Abs(v*4-math.Round(v*4)) > 1e-6 {
		return fmt.Errorf("%w: rating must be in 0.25 increments", ErrInvalidInput)
	}
	return nil
}

func encodeStringSlice(items []string) string {
	seen := make(map[string]struct{}, len(items))
	clean := make([]string, 0, len(items))
	for _, it := range items {
		t := strings.TrimSpace(it)
		if t == "" {
			continue
		}
		k := strings.ToLower(t)
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		clean = append(clean, t)
	}
	b, _ := json.Marshal(clean)
	return string(b)
}

func decodeStringSlice(raw string) []string {
	if raw == "" || raw == "[]" {
		return []string{}
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil || out == nil {
		return []string{}
	}
	return out
}

func formatPositionLabel(pos *float64) string {
	if pos == nil {
		return ""
	}
	if math.Floor(*pos) == *pos {
		return strconv.Itoa(int(*pos))
	}
	return strconv.FormatFloat(*pos, 'f', -1, 64)
}

func (s *Store) FindWorkByMatch(ctx context.Context, isbn10, isbn13, olWorkKey, title, primaryAuthor string) (workID string, matchedBy string, err error) {
	if isbn13 != "" {
		err = s.db.QueryRowContext(ctx, `SELECT work_id FROM editions WHERE isbn13 = ? LIMIT 1`, isbn13).Scan(&workID)
		if err == nil {
			return workID, "isbn13", nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return "", "", err
		}
	}
	if isbn10 != "" {
		err = s.db.QueryRowContext(ctx, `SELECT work_id FROM editions WHERE isbn10 = ? LIMIT 1`, isbn10).Scan(&workID)
		if err == nil {
			return workID, "isbn10", nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return "", "", err
		}
	}
	if olWorkKey != "" {
		err = s.db.QueryRowContext(ctx, `SELECT id FROM works WHERE openlibrary_work_key = ? LIMIT 1`, olWorkKey).Scan(&workID)
		if err == nil {
			return workID, "openlibrary_work_key", nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return "", "", err
		}
	}
	if strings.TrimSpace(title) != "" {
		key := WorkNormalizedKey(title, primaryAuthor)
		err = s.db.QueryRowContext(ctx, `SELECT id FROM works WHERE normalized_key = ? LIMIT 1`, key).Scan(&workID)
		if err == nil {
			return workID, "title_author", nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return "", "", err
		}
	}
	return "", "", nil
}

func (s *Store) upsertAuthorTx(ctx context.Context, tx *sql.Tx, name string) (string, error) {
	name = strings.TrimSpace(name)
	norm := NormalizeText(name)
	if norm == "" {
		return "", nil
	}
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM authors WHERE normalized_name = ?`, norm).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	id = db.NewID()
	_, err = tx.ExecContext(ctx, `
		INSERT INTO authors (id, name, normalized_name, created_at)
		VALUES (?, ?, ?, ?)
	`, id, name, norm, s.now().UnixMilli())
	if err != nil {
		return "", err
	}
	return id, nil
}

func (s *Store) upsertSeriesTx(ctx context.Context, tx *sql.Tx, name string) (string, error) {
	name = strings.TrimSpace(name)
	norm := NormalizeText(name)
	if norm == "" {
		return "", nil
	}
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM series WHERE normalized_name = ?`, norm).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	id = db.NewID()
	_, err = tx.ExecContext(ctx, `
		INSERT INTO series (id, name, normalized_name, created_at)
		VALUES (?, ?, ?, ?)
	`, id, name, norm, s.now().UnixMilli())
	if err != nil {
		return "", err
	}
	return id, nil
}

func (s *Store) rebuildFTSTx(ctx context.Context, tx *sql.Tx, workID string) error {
	var title string
	if err := tx.QueryRowContext(ctx, `SELECT title FROM works WHERE id = ?`, workID).Scan(&title); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			_, _ = tx.ExecContext(ctx, `DELETE FROM works_fts WHERE work_id = ?`, workID)
			return nil
		}
		return err
	}

	var authors []string
	if rows, err := tx.QueryContext(ctx, `
		SELECT a.name FROM work_authors wa JOIN authors a ON a.id = wa.author_id
		WHERE wa.work_id = ? ORDER BY wa.position ASC
	`, workID); err == nil {
		for rows.Next() {
			var n string
			if rows.Scan(&n) == nil {
				authors = append(authors, n)
			}
		}
		rows.Close()
	}

	var seriesNames []string
	if rows, err := tx.QueryContext(ctx, `
		SELECT se.name FROM work_series ws JOIN series se ON se.id = ws.series_id
		WHERE ws.work_id = ?
	`, workID); err == nil {
		for rows.Next() {
			var n string
			if rows.Scan(&n) == nil {
				seriesNames = append(seriesNames, n)
			}
		}
		rows.Close()
	}

	var isbns []string
	if rows, err := tx.QueryContext(ctx, `SELECT isbn10, isbn13, asin FROM editions WHERE work_id = ?`, workID); err == nil {
		for rows.Next() {
			var i10, i13, asin string
			if rows.Scan(&i10, &i13, &asin) == nil {
				if i10 != "" {
					isbns = append(isbns, i10)
				}
				if i13 != "" {
					isbns = append(isbns, i13)
				}
				if asin != "" {
					isbns = append(isbns, asin)
				}
			}
		}
		rows.Close()
	}

	var tags []string
	if rows, err := tx.QueryContext(ctx, `SELECT tags_json FROM user_books WHERE work_id = ?`, workID); err == nil {
		for rows.Next() {
			var raw string
			if rows.Scan(&raw) == nil {
				tags = append(tags, decodeStringSlice(raw)...)
			}
		}
		rows.Close()
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM works_fts WHERE work_id = ?`, workID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO works_fts (work_id, title, authors, series, isbns, tags)
		VALUES (?, ?, ?, ?, ?, ?)
	`, workID, title, strings.Join(authors, " "), strings.Join(seriesNames, " "), strings.Join(isbns, " "), strings.Join(tags, " "))
	return err
}

func (s *Store) CreateWork(ctx context.Context, userID string, in CreateWorkInput) (*WorkDetail, error) {
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return nil, fmt.Errorf("%w: title is required", ErrInvalidInput)
	}
	if err := validateRating(in.Rating); err != nil {
		return nil, err
	}
	status := strings.TrimSpace(in.Status)
	if status == "" {
		status = "none"
	}
	if !validateStatus(status) {
		return nil, fmt.Errorf("%w: invalid status %q", ErrInvalidInput, status)
	}
	enrichStatus := strings.TrimSpace(in.EnrichmentStatus)
	if enrichStatus == "" {
		enrichStatus = "pending"
	}
	if enrichStatus != "pending" && enrichStatus != "complete" && enrichStatus != "failed" && enrichStatus != "manual" {
		enrichStatus = "pending"
	}

	i10, i13, _ := NormalizeISBN(in.ISBN)
	primaryAuthor := ""
	if len(in.Authors) > 0 {
		primaryAuthor = in.Authors[0]
	}

	// Reuse existing work when creating from duplicate ISBN / work key / title+author.
	existingID, _, err := s.FindWorkByMatch(ctx, i10, i13, in.OpenLibraryWorkKey, title, primaryAuthor)
	if err != nil {
		return nil, err
	}

	now := s.now().UnixMilli()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	workID := existingID
	if workID == "" {
		workID = db.NewID()
		var hcID sql.NullInt64
		if in.HardcoverBookID != nil {
			hcID = sql.NullInt64{Int64: int64(*in.HardcoverBookID), Valid: true}
		}
		var firstYear sql.NullInt64
		if in.FirstPublishedYear != nil {
			firstYear = sql.NullInt64{Int64: int64(*in.FirstPublishedYear), Valid: true}
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO works (
				id, title, sort_title, normalized_key, description, first_published_year,
				openlibrary_work_key, hardcover_book_id, cover_source_url, enrichment_status, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, workID, title, SortTitle(title), WorkNormalizedKey(title, primaryAuthor),
			strings.TrimSpace(in.Description), firstYear,
			strings.TrimSpace(in.OpenLibraryWorkKey), hcID, strings.TrimSpace(in.CoverSourceURL),
			enrichStatus, now, now)
		if err != nil {
			return nil, fmt.Errorf("insert work: %w", err)
		}

		for idx, aName := range in.Authors {
			aid, err := s.upsertAuthorTx(ctx, tx, aName)
			if err != nil {
				return nil, err
			}
			if aid == "" {
				continue
			}
			_, err = tx.ExecContext(ctx, `
				INSERT OR IGNORE INTO work_authors (work_id, author_id, role, position)
				VALUES (?, ?, 'author', ?)
			`, workID, aid, idx)
			if err != nil {
				return nil, err
			}
		}
	}

	if strings.TrimSpace(in.SeriesName) != "" {
		sid, err := s.upsertSeriesTx(ctx, tx, in.SeriesName)
		if err != nil {
			return nil, err
		}
		if sid != "" {
			var pos sql.NullFloat64
			if in.SeriesPosition != nil {
				pos = sql.NullFloat64{Float64: *in.SeriesPosition, Valid: true}
			}
			_, err = tx.ExecContext(ctx, `
				INSERT INTO work_series (work_id, series_id, position, position_label)
				VALUES (?, ?, ?, ?)
				ON CONFLICT(work_id, series_id) DO UPDATE SET
					position = COALESCE(excluded.position, work_series.position),
					position_label = CASE WHEN excluded.position_label != '' THEN excluded.position_label ELSE work_series.position_label END
			`, workID, sid, pos, formatPositionLabel(in.SeriesPosition))
			if err != nil {
				return nil, err
			}
		}
	}

	var editionID string
	format := NormalizeFormat(in.Format)
	asin := strings.TrimSpace(strings.ToUpper(in.ASIN))
	if i10 != "" || i13 != "" || asin != "" || in.PageCount != nil || strings.TrimSpace(in.Publisher) != "" {
		if i13 != "" {
			_ = tx.QueryRowContext(ctx, `SELECT id FROM editions WHERE isbn13 = ?`, i13).Scan(&editionID)
		}
		if editionID == "" && i10 != "" {
			_ = tx.QueryRowContext(ctx, `SELECT id FROM editions WHERE isbn10 = ?`, i10).Scan(&editionID)
		}
		if editionID == "" && asin != "" {
			_ = tx.QueryRowContext(ctx, `SELECT id FROM editions WHERE asin = ?`, asin).Scan(&editionID)
		}
		if editionID == "" {
			editionID = db.NewID()
			var pages sql.NullInt64
			if in.PageCount != nil {
				pages = sql.NullInt64{Int64: int64(*in.PageCount), Valid: true}
			}
			var pubYear sql.NullInt64
			if in.FirstPublishedYear != nil {
				pubYear = sql.NullInt64{Int64: int64(*in.FirstPublishedYear), Valid: true}
			}
			_, err = tx.ExecContext(ctx, `
				INSERT INTO editions (id, work_id, isbn10, isbn13, asin, format, title, publisher, published_year, page_count, language, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			`, editionID, workID, i10, i13, asin, format, title, strings.TrimSpace(in.Publisher), pubYear, pages, strings.TrimSpace(in.Language), now)
			if err != nil {
				return nil, fmt.Errorf("insert edition: %w", err)
			}
		}
	}

	if in.Owned {
		copyFormat := format
		if copyFormat == "unknown" || copyFormat == "" {
			copyFormat = "paperback"
		}
		var edNull sql.NullString
		if editionID != "" {
			edNull = sql.NullString{String: editionID, Valid: true}
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO copies (id, work_id, edition_id, format, quantity, shelf_location, owner_user_id, source, created_at, updated_at)
			VALUES (?, ?, ?, ?, 1, ?, ?, 'manual', ?, ?)
		`, db.NewID(), workID, edNull, copyFormat, strings.TrimSpace(in.ShelfLocation), userID, now, now)
		if err != nil {
			return nil, fmt.Errorf("insert copy: %w", err)
		}
	}

	if userID != "" && (status != "none" || in.Rating != nil || len(in.Tags) > 0 || existingID == "") {
		var ratingNull sql.NullFloat64
		if in.Rating != nil {
			ratingNull = sql.NullFloat64{Float64: *in.Rating, Valid: true}
		}
		dateAdded := s.now().Format("2006-01-02")
		_, err = tx.ExecContext(ctx, `
			INSERT INTO user_books (user_id, work_id, status, rating, tags_json, date_added, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(user_id, work_id) DO UPDATE SET
				status = CASE WHEN excluded.status != 'none' THEN excluded.status ELSE user_books.status END,
				rating = COALESCE(excluded.rating, user_books.rating),
				updated_at = excluded.updated_at
		`, userID, workID, status, ratingNull, encodeStringSlice(in.Tags), dateAdded, now)
		if err != nil {
			return nil, fmt.Errorf("upsert user_book: %w", err)
		}
	}

	if err := s.rebuildFTSTx(ctx, tx, workID); err != nil {
		return nil, fmt.Errorf("rebuild fts: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetWork(ctx, userID, workID)
}

func (s *Store) UpdateWork(ctx context.Context, userID, workID string, in UpdateWorkInput) (*WorkDetail, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var curTitle, curOverridesJSON string
	if err := tx.QueryRowContext(ctx, `SELECT title, metadata_overrides_json FROM works WHERE id = ?`, workID).Scan(&curTitle, &curOverridesJSON); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	overrides := make(map[string]bool)
	for _, k := range decodeStringSlice(curOverridesJSON) {
		overrides[k] = true
	}

	if in.Title != nil {
		t := strings.TrimSpace(*in.Title)
		if t == "" {
			return nil, fmt.Errorf("%w: title cannot be empty", ErrInvalidInput)
		}
		curTitle = t
		overrides["title"] = true
		if _, err := tx.ExecContext(ctx, `UPDATE works SET title = ?, sort_title = ?, updated_at = ? WHERE id = ?`, t, SortTitle(t), s.now().UnixMilli(), workID); err != nil {
			return nil, err
		}
	}
	if in.Description != nil {
		overrides["description"] = true
		if _, err := tx.ExecContext(ctx, `UPDATE works SET description = ?, updated_at = ? WHERE id = ?`, strings.TrimSpace(*in.Description), s.now().UnixMilli(), workID); err != nil {
			return nil, err
		}
	}
	if in.FirstPublishedYear != nil {
		overrides["first_published_year"] = true
		if _, err := tx.ExecContext(ctx, `UPDATE works SET first_published_year = ?, updated_at = ? WHERE id = ?`, *in.FirstPublishedYear, s.now().UnixMilli(), workID); err != nil {
			return nil, err
		}
	}
	if in.SetAuthors {
		overrides["authors"] = true
		if _, err := tx.ExecContext(ctx, `DELETE FROM work_authors WHERE work_id = ?`, workID); err != nil {
			return nil, err
		}
		for idx, name := range in.Authors {
			aid, err := s.upsertAuthorTx(ctx, tx, name)
			if err != nil {
				return nil, err
			}
			if aid != "" {
				if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO work_authors (work_id, author_id, role, position) VALUES (?, ?, 'author', ?)`, workID, aid, idx); err != nil {
					return nil, err
				}
			}
		}
	}
	primaryAuthor := ""
	_ = tx.QueryRowContext(ctx, `
		SELECT a.name FROM work_authors wa JOIN authors a ON a.id = wa.author_id
		WHERE wa.work_id = ? ORDER BY wa.position ASC LIMIT 1
	`, workID).Scan(&primaryAuthor)
	if in.Title != nil || in.SetAuthors {
		if _, err := tx.ExecContext(ctx, `UPDATE works SET normalized_key = ? WHERE id = ?`, WorkNormalizedKey(curTitle, primaryAuthor), workID); err != nil {
			return nil, err
		}
	}

	if in.ClearSeries {
		overrides["series"] = true
		if _, err := tx.ExecContext(ctx, `DELETE FROM work_series WHERE work_id = ?`, workID); err != nil {
			return nil, err
		}
	} else if in.SeriesName != nil {
		name := strings.TrimSpace(*in.SeriesName)
		overrides["series"] = true
		if _, err := tx.ExecContext(ctx, `DELETE FROM work_series WHERE work_id = ?`, workID); err != nil {
			return nil, err
		}
		if name != "" {
			sid, err := s.upsertSeriesTx(ctx, tx, name)
			if err != nil {
				return nil, err
			}
			var pos sql.NullFloat64
			if in.SeriesPosition != nil {
				pos = sql.NullFloat64{Float64: *in.SeriesPosition, Valid: true}
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO work_series (work_id, series_id, position, position_label) VALUES (?, ?, ?, ?)`, workID, sid, pos, formatPositionLabel(in.SeriesPosition)); err != nil {
				return nil, err
			}
		}
	}

	if in.PageCount != nil || in.ISBN != nil || in.Format != nil {
		var edID string
		_ = tx.QueryRowContext(ctx, `SELECT id FROM editions WHERE work_id = ? ORDER BY created_at ASC LIMIT 1`, workID).Scan(&edID)
		var i10, i13 string
		if in.ISBN != nil {
			i10, i13, _ = NormalizeISBN(*in.ISBN)
		}
		if edID == "" {
			edID = db.NewID()
			fmtVal := "unknown"
			if in.Format != nil {
				fmtVal = NormalizeFormat(*in.Format)
			}
			var pages sql.NullInt64
			if in.PageCount != nil {
				pages = sql.NullInt64{Int64: int64(*in.PageCount), Valid: true}
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO editions (id, work_id, isbn10, isbn13, format, title, page_count, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			`, edID, workID, i10, i13, fmtVal, curTitle, pages, s.now().UnixMilli()); err != nil {
				return nil, err
			}
		} else {
			if in.PageCount != nil {
				overrides["page_count"] = true
				if _, err := tx.ExecContext(ctx, `UPDATE editions SET page_count = ? WHERE id = ?`, *in.PageCount, edID); err != nil {
					return nil, err
				}
			}
			if in.ISBN != nil {
				if _, err := tx.ExecContext(ctx, `UPDATE editions SET isbn10 = ?, isbn13 = ? WHERE id = ?`, i10, i13, edID); err != nil {
					return nil, err
				}
			}
			if in.Format != nil {
				if _, err := tx.ExecContext(ctx, `UPDATE editions SET format = ? WHERE id = ?`, NormalizeFormat(*in.Format), edID); err != nil {
					return nil, err
				}
			}
		}
	}

	keys := make([]string, 0, len(overrides))
	for k := range overrides {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if _, err := tx.ExecContext(ctx, `UPDATE works SET metadata_overrides_json = ?, updated_at = ? WHERE id = ?`, encodeStringSlice(keys), s.now().UnixMilli(), workID); err != nil {
		return nil, err
	}
	if err := s.rebuildFTSTx(ctx, tx, workID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetWork(ctx, userID, workID)
}

func (s *Store) DeleteWork(ctx context.Context, workID string) error {
	var coverPath string
	_ = s.db.QueryRowContext(ctx, `SELECT cover_path FROM works WHERE id = ?`, workID).Scan(&coverPath)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `DELETE FROM works WHERE id = ?`, workID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	_, _ = tx.ExecContext(ctx, `DELETE FROM works_fts WHERE work_id = ?`, workID)
	if err := tx.Commit(); err != nil {
		return err
	}
	if coverPath != "" && s.coversDir != "" {
		_ = os.Remove(filepath.Join(s.coversDir, filepath.Base(coverPath)))
	}
	return nil
}

func (s *Store) AddCopy(ctx context.Context, userID, workID string, in CopyInput) (*Copy, error) {
	var exists int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM works WHERE id = ?`, workID).Scan(&exists); err != nil || exists == 0 {
		return nil, ErrNotFound
	}
	qty := in.Quantity
	if qty <= 0 {
		qty = 1
	}
	format := NormalizeFormat(in.Format)
	if format == "unknown" || format == "" {
		format = "paperback"
	}
	source := strings.TrimSpace(in.Source)
	if source == "" {
		source = "manual"
	}
	now := s.now().UnixMilli()
	var edNull sql.NullString
	if strings.TrimSpace(in.EditionID) != "" {
		edNull = sql.NullString{String: strings.TrimSpace(in.EditionID), Valid: true}
	}
	c := &Copy{
		ID:            db.NewID(),
		WorkID:        workID,
		EditionID:     strings.TrimSpace(in.EditionID),
		Format:        format,
		Quantity:      qty,
		ShelfLocation: strings.TrimSpace(in.ShelfLocation),
		OwnerUserID:   userID,
		LentTo:        strings.TrimSpace(in.LentTo),
		Notes:         strings.TrimSpace(in.Notes),
		AcquiredAt:    strings.TrimSpace(in.AcquiredAt),
		Source:        source,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO copies (id, work_id, edition_id, format, quantity, shelf_location, owner_user_id, lent_to, notes, acquired_at, source, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, c.ID, c.WorkID, edNull, c.Format, c.Quantity, c.ShelfLocation, c.OwnerUserID, c.LentTo, c.Notes, c.AcquiredAt, c.Source, now, now)
	if err != nil {
		return nil, err
	}
	return c, nil
}

func (s *Store) UpdateCopy(ctx context.Context, copyID string, in CopyInput) (*Copy, error) {
	var c Copy
	var edNull, ownerNull sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT id, work_id, edition_id, format, quantity, shelf_location, owner_user_id, lent_to, notes, acquired_at, source, created_at, updated_at
		FROM copies WHERE id = ?
	`, copyID).Scan(&c.ID, &c.WorkID, &edNull, &c.Format, &c.Quantity, &c.ShelfLocation, &ownerNull, &c.LentTo, &c.Notes, &c.AcquiredAt, &c.Source, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if in.Format != "" {
		c.Format = NormalizeFormat(in.Format)
	}
	if in.Quantity > 0 {
		c.Quantity = in.Quantity
	}
	c.ShelfLocation = strings.TrimSpace(in.ShelfLocation)
	c.LentTo = strings.TrimSpace(in.LentTo)
	c.Notes = strings.TrimSpace(in.Notes)
	c.AcquiredAt = strings.TrimSpace(in.AcquiredAt)
	c.UpdatedAt = s.now().UnixMilli()
	if ownerNull.Valid {
		c.OwnerUserID = ownerNull.String
	}
	if edNull.Valid {
		c.EditionID = edNull.String
	}
	_, err = s.db.ExecContext(ctx, `
		UPDATE copies SET format = ?, quantity = ?, shelf_location = ?, lent_to = ?, notes = ?, acquired_at = ?, updated_at = ?
		WHERE id = ?
	`, c.Format, c.Quantity, c.ShelfLocation, c.LentTo, c.Notes, c.AcquiredAt, c.UpdatedAt, c.ID)
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (s *Store) DeleteCopy(ctx context.Context, copyID string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM copies WHERE id = ?`, copyID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) UpsertUserState(ctx context.Context, userID, workID string, in UserStateInput) (*UserBook, error) {
	if err := validateRating(in.Rating); err != nil {
		return nil, err
	}
	if in.Status != nil && !validateStatus(*in.Status) {
		return nil, fmt.Errorf("%w: invalid status %q", ErrInvalidInput, *in.Status)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM works WHERE id = ?`, workID).Scan(&exists); err != nil || exists == 0 {
		return nil, ErrNotFound
	}

	cur := UserBook{
		UserID:    userID,
		WorkID:    workID,
		Status:    "none",
		Tags:      []string{},
		Moods:     []string{},
		DateAdded: s.now().Format("2006-01-02"),
	}
	var ratingNull sql.NullFloat64
	var tagsJSON, moodsJSON string
	err = tx.QueryRowContext(ctx, `
		SELECT status, rating, review, private_notes, tags_json, moods_json, pace, date_added, updated_at
		FROM user_books WHERE user_id = ? AND work_id = ?
	`, userID, workID).Scan(&cur.Status, &ratingNull, &cur.Review, &cur.PrivateNotes, &tagsJSON, &moodsJSON, &cur.Pace, &cur.DateAdded, &cur.UpdatedAt)
	if err == nil {
		if ratingNull.Valid {
			v := ratingNull.Float64
			cur.Rating = &v
		}
		cur.Tags = decodeStringSlice(tagsJSON)
		cur.Moods = decodeStringSlice(moodsJSON)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	if in.Status != nil {
		cur.Status = *in.Status
	}
	if in.ClearRating {
		cur.Rating = nil
	} else if in.Rating != nil {
		v := *in.Rating
		cur.Rating = &v
	}
	if in.Review != nil {
		cur.Review = *in.Review
	}
	if in.PrivateNotes != nil {
		cur.PrivateNotes = *in.PrivateNotes
	}
	if in.Tags != nil {
		cur.Tags = in.Tags
	}
	if in.Moods != nil {
		cur.Moods = in.Moods
	}
	if in.Pace != nil {
		cur.Pace = strings.TrimSpace(*in.Pace)
	}
	if in.DateAdded != nil {
		cur.DateAdded = strings.TrimSpace(*in.DateAdded)
	}
	cur.UpdatedAt = s.now().UnixMilli()

	var saveRating sql.NullFloat64
	if cur.Rating != nil {
		saveRating = sql.NullFloat64{Float64: *cur.Rating, Valid: true}
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO user_books (user_id, work_id, status, rating, review, private_notes, tags_json, moods_json, pace, date_added, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id, work_id) DO UPDATE SET
			status = excluded.status,
			rating = excluded.rating,
			review = excluded.review,
			private_notes = excluded.private_notes,
			tags_json = excluded.tags_json,
			moods_json = excluded.moods_json,
			pace = excluded.pace,
			date_added = excluded.date_added,
			updated_at = excluded.updated_at
	`, cur.UserID, cur.WorkID, cur.Status, saveRating, cur.Review, cur.PrivateNotes, encodeStringSlice(cur.Tags), encodeStringSlice(cur.Moods), cur.Pace, cur.DateAdded, cur.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if err := s.rebuildFTSTx(ctx, tx, workID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &cur, nil
}

func (s *Store) AddReadRun(ctx context.Context, userID, workID string, in ReadRunInput) (*ReadRun, error) {
	status := strings.TrimSpace(in.Status)
	if status == "" {
		status = "finished"
	}
	if !validateRunStatus(status) {
		return nil, fmt.Errorf("%w: invalid run status %q", ErrInvalidInput, status)
	}
	source := strings.TrimSpace(in.Source)
	if source == "" {
		source = "manual"
	}
	if source != "manual" && source != "storygraph" && source != "audiobookshelf" {
		source = "manual"
	}
	var edNull sql.NullString
	if strings.TrimSpace(in.EditionID) != "" {
		edNull = sql.NullString{String: strings.TrimSpace(in.EditionID), Valid: true}
	}
	var pagesNull, durNull sql.NullInt64
	if in.PagesRead != nil {
		pagesNull = sql.NullInt64{Int64: int64(*in.PagesRead), Valid: true}
	}
	if in.DurationSeconds != nil {
		durNull = sql.NullInt64{Int64: int64(*in.DurationSeconds), Valid: true}
	}
	r := &ReadRun{
		ID:              db.NewID(),
		UserID:          userID,
		WorkID:          workID,
		EditionID:       strings.TrimSpace(in.EditionID),
		Format:          NormalizeFormat(in.Format),
		Status:          status,
		StartedAt:       strings.TrimSpace(in.StartedAt),
		FinishedAt:      strings.TrimSpace(in.FinishedAt),
		PagesRead:       in.PagesRead,
		DurationSeconds: in.DurationSeconds,
		Source:          source,
		SourceKey:       strings.TrimSpace(in.SourceKey),
		CreatedAt:       s.now().UnixMilli(),
	}
	if r.Format == "unknown" {
		r.Format = ""
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO read_runs (id, user_id, work_id, edition_id, format, status, started_at, finished_at, pages_read, duration_seconds, source, source_key, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, r.ID, r.UserID, r.WorkID, edNull, r.Format, r.Status, r.StartedAt, r.FinishedAt, pagesNull, durNull, r.Source, r.SourceKey, r.CreatedAt)
	if err != nil {
		return nil, err
	}
	// Keep user_books status aligned when logging a finished run manually.
	if status == "finished" && source == "manual" {
		st := "read"
		_, _ = s.UpsertUserState(ctx, userID, workID, UserStateInput{Status: &st})
	} else if status == "reading" && source == "manual" {
		st := "reading"
		_, _ = s.UpsertUserState(ctx, userID, workID, UserStateInput{Status: &st})
	}
	return r, nil
}

func (s *Store) UpdateReadRun(ctx context.Context, userID, runID string, in ReadRunInput) (*ReadRun, error) {
	var r ReadRun
	var edNull sql.NullString
	var pagesNull, durNull sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT id, user_id, work_id, edition_id, format, status, started_at, finished_at, pages_read, duration_seconds, source, source_key, created_at
		FROM read_runs WHERE id = ? AND user_id = ?
	`, runID, userID).Scan(&r.ID, &r.UserID, &r.WorkID, &edNull, &r.Format, &r.Status, &r.StartedAt, &r.FinishedAt, &pagesNull, &durNull, &r.Source, &r.SourceKey, &r.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if in.Status != "" {
		if !validateRunStatus(in.Status) {
			return nil, fmt.Errorf("%w: invalid run status %q", ErrInvalidInput, in.Status)
		}
		r.Status = in.Status
	}
	if in.Format != "" {
		r.Format = NormalizeFormat(in.Format)
	}
	r.StartedAt = strings.TrimSpace(in.StartedAt)
	r.FinishedAt = strings.TrimSpace(in.FinishedAt)
	r.PagesRead = in.PagesRead
	r.DurationSeconds = in.DurationSeconds
	var savePages, saveDur sql.NullInt64
	if r.PagesRead != nil {
		savePages = sql.NullInt64{Int64: int64(*r.PagesRead), Valid: true}
	}
	if r.DurationSeconds != nil {
		saveDur = sql.NullInt64{Int64: int64(*r.DurationSeconds), Valid: true}
	}
	_, err = s.db.ExecContext(ctx, `
		UPDATE read_runs SET format = ?, status = ?, started_at = ?, finished_at = ?, pages_read = ?, duration_seconds = ?
		WHERE id = ? AND user_id = ?
	`, r.Format, r.Status, r.StartedAt, r.FinishedAt, savePages, saveDur, r.ID, userID)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func (s *Store) DeleteReadRun(ctx context.Context, userID, runID string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM read_runs WHERE id = ? AND user_id = ?`, runID, userID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// GetCoverPath returns the local filesystem path for a work's cached cover image.
func (s *Store) GetCoverPath(ctx context.Context, workID string) (string, error) {
	var file string
	err := s.db.QueryRowContext(ctx, `SELECT cover_path FROM works WHERE id = ?`, workID).Scan(&file)
	if errors.Is(err, sql.ErrNoRows) || file == "" {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	clean := filepath.Base(file)
	full := filepath.Join(s.coversDir, clean)
	if _, err := os.Stat(full); err != nil {
		return "", ErrNotFound
	}
	return full, nil
}

// PendingWork holds the minimal work snapshot needed by the metadata enricher.
type PendingWork struct {
	ID                 string
	Title              string
	PrimaryAuthor      string
	ISBN13             string
	ISBN10             string
	OpenLibraryWorkKey string
	CoverSourceURL     string
	HasCover           bool
	Overrides          []string
}

func (s *Store) ListPendingEnrichment(ctx context.Context, limit int) ([]PendingWork, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT w.id, w.title, w.openlibrary_work_key, w.cover_path, w.cover_source_url, w.metadata_overrides_json
		FROM works w
		WHERE w.enrichment_status = 'pending'
		ORDER BY w.updated_at ASC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingWork
	for rows.Next() {
		var p PendingWork
		var coverPath, overridesJSON string
		if err := rows.Scan(&p.ID, &p.Title, &p.OpenLibraryWorkKey, &coverPath, &p.CoverSourceURL, &overridesJSON); err != nil {
			return nil, err
		}
		p.HasCover = coverPath != ""
		p.Overrides = decodeStringSlice(overridesJSON)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		_ = s.db.QueryRowContext(ctx, `
			SELECT a.name FROM work_authors wa JOIN authors a ON a.id = wa.author_id
			WHERE wa.work_id = ? ORDER BY wa.position ASC LIMIT 1
		`, out[i].ID).Scan(&out[i].PrimaryAuthor)
		_ = s.db.QueryRowContext(ctx, `
			SELECT isbn13, isbn10 FROM editions WHERE work_id = ? AND (isbn13 != '' OR isbn10 != '') LIMIT 1
		`, out[i].ID).Scan(&out[i].ISBN13, &out[i].ISBN10)
	}
	return out, nil
}

// QueueEnrichment sets a work back to pending so the worker refreshes upstream metadata.
func (s *Store) QueueEnrichment(ctx context.Context, workID string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE works SET enrichment_status = 'pending', enrichment_error = '', updated_at = ? WHERE id = ?`, s.now().UnixMilli(), workID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ApplyEnrichment merges fetched metadata into a work without overwriting locked manual overrides.
func (s *Store) ApplyEnrichment(ctx context.Context, workID string, cand *CandidateBook, coverFile string, enrichErr string) error {
	if enrichErr != "" && cand == nil && coverFile == "" {
		_, err := s.db.ExecContext(ctx, `UPDATE works SET enrichment_status = 'failed', enrichment_error = ?, updated_at = ? WHERE id = ?`, enrichErr, s.now().UnixMilli(), workID)
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var curDesc, curOLKey, curCover, curOverrides string
	var curYear sql.NullInt64
	var curHC sql.NullInt64
	err = tx.QueryRowContext(ctx, `
		SELECT description, first_published_year, openlibrary_work_key, hardcover_book_id, cover_path, metadata_overrides_json
		FROM works WHERE id = ?
	`, workID).Scan(&curDesc, &curYear, &curOLKey, &curHC, &curCover, &curOverrides)
	if err != nil {
		return err
	}
	overrides := make(map[string]bool)
	for _, k := range decodeStringSlice(curOverrides) {
		overrides[k] = true
	}

	if cand != nil {
		if !overrides["description"] && curDesc == "" && cand.Description != "" {
			curDesc = cand.Description
		}
		if !overrides["first_published_year"] && !curYear.Valid && cand.FirstPublishedYear != nil {
			curYear = sql.NullInt64{Int64: int64(*cand.FirstPublishedYear), Valid: true}
		}
		if curOLKey == "" && cand.OpenLibraryWorkKey != "" {
			curOLKey = cand.OpenLibraryWorkKey
		}
		if !curHC.Valid && cand.HardcoverBookID != nil {
			curHC = sql.NullInt64{Int64: int64(*cand.HardcoverBookID), Valid: true}
		}
		if !overrides["authors"] && len(cand.Authors) > 0 {
			var count int
			_ = tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM work_authors WHERE work_id = ?`, workID).Scan(&count)
			if count == 0 {
				for idx, a := range cand.Authors {
					aid, err := s.upsertAuthorTx(ctx, tx, a)
					if err != nil {
						return err
					}
					if aid != "" {
						_, _ = tx.ExecContext(ctx, `INSERT OR IGNORE INTO work_authors (work_id, author_id, role, position) VALUES (?, ?, 'author', ?)`, workID, aid, idx)
					}
				}
			}
		}
		if !overrides["series"] && cand.SeriesName != "" {
			var count int
			_ = tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM work_series WHERE work_id = ?`, workID).Scan(&count)
			if count == 0 {
				sid, err := s.upsertSeriesTx(ctx, tx, cand.SeriesName)
				if err == nil && sid != "" {
					var pos sql.NullFloat64
					if cand.SeriesPosition != nil {
						pos = sql.NullFloat64{Float64: *cand.SeriesPosition, Valid: true}
					}
					_, _ = tx.ExecContext(ctx, `INSERT OR IGNORE INTO work_series (work_id, series_id, position, position_label) VALUES (?, ?, ?, ?)`, workID, sid, pos, formatPositionLabel(cand.SeriesPosition))
				}
			}
		}
		if !overrides["page_count"] && cand.PageCount != nil {
			var edID string
			var curPages sql.NullInt64
			err := tx.QueryRowContext(ctx, `SELECT id, page_count FROM editions WHERE work_id = ? ORDER BY created_at ASC LIMIT 1`, workID).Scan(&edID, &curPages)
			if err == nil && !curPages.Valid {
				_, _ = tx.ExecContext(ctx, `UPDATE editions SET page_count = ? WHERE id = ?`, *cand.PageCount, edID)
			}
		}
	}
	if coverFile != "" {
		curCover = filepath.Base(coverFile)
	}
	_, err = tx.ExecContext(ctx, `
		UPDATE works SET description = ?, first_published_year = ?, openlibrary_work_key = ?, hardcover_book_id = ?,
			cover_path = ?, enrichment_status = 'complete', enrichment_error = '', updated_at = ?
		WHERE id = ?
	`, curDesc, curYear, curOLKey, curHC, curCover, s.now().UnixMilli(), workID)
	if err != nil {
		return err
	}
	if err := s.rebuildFTSTx(ctx, tx, workID); err != nil {
		return err
	}
	return tx.Commit()
}
