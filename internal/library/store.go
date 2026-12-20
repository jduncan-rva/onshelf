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
	"strconv"
	"strings"
	"time"

	"github.com/jduncan-rva/onshelf/internal/db"
)

var (
	ErrNotFound     = errors.New("not found")
	ErrInvalidInput = errors.New("invalid input")
	ErrConflict     = errors.New("another household member has reading history on this book")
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
	Status             string   `json:"status"`
	Rating             *float64 `json:"rating"`
	Tags               []string `json:"tags"`
	EnrichmentStatus   string   `json:"enrichment_status"`
	// Importer-only knobs, not part of the REST create contract.
	EditionPublishedYear *int `json:"-"` // edition year when distinct from the work's first year
	FillMissing          bool `json:"-"` // seed empty, unlocked catalog fields on a matched work
}

type UpdateWorkInput struct {
	Title              *string   `json:"title"`
	Authors            []string  `json:"authors"`
	SetAuthors         bool      `json:"set_authors"`
	Description        *string   `json:"description"`
	FirstPublishedYear *int      `json:"first_published_year"`
	SeriesName         *string   `json:"series_name"`
	SeriesPosition     *float64  `json:"series_position"`
	ClearSeries        bool      `json:"clear_series"`
	PageCount          *int      `json:"page_count"`
	ISBN               *string   `json:"isbn"`
	Format             *string   `json:"format"`
	Genres             *[]string `json:"genres"`
}

type CopyInput struct {
	EditionID  string `json:"edition_id"`
	Format     string `json:"format"`
	Quantity   int    `json:"quantity"`
	LentTo     string `json:"lent_to"`
	Notes      string `json:"notes"`
	AcquiredAt string `json:"acquired_at"`
	Source     string `json:"source"`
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

// normalizeRunSource maps unknown sources to manual, which updates reader status.
func normalizeRunSource(raw string) string {
	switch source := strings.TrimSpace(raw); source {
	case "storygraph", "goodreads", "audiobookshelf":
		return source
	}
	return "manual"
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
	match, err := findWorkByMatch(ctx, s.db, isbn10, isbn13, "", olWorkKey, title, primaryAuthor)
	return match.workID, match.by, err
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

// rebuildFTSTx refreshes the shared catalog index for a work. Personal tags are
// indexed per user in user_tags_fts by user_books triggers (migration 004).
func (s *Store) rebuildFTSTx(ctx context.Context, tx *sql.Tx, workID string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM works_fts WHERE work_id = ?`, workID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO works_fts (work_id, title, authors, series, isbns)
		SELECT w.id, w.title,
			COALESCE((SELECT group_concat(name, ' ') FROM (
				SELECT a.name FROM work_authors wa JOIN authors a ON a.id = wa.author_id
				WHERE wa.work_id = w.id ORDER BY wa.position
			)), ''),
			COALESCE((SELECT group_concat(se.name, ' ') FROM work_series ws
				JOIN series se ON se.id = ws.series_id WHERE ws.work_id = w.id), ''),
			COALESCE((SELECT group_concat(trim(isbn10 || ' ' || isbn13 || ' ' || asin), ' ')
				FROM editions WHERE work_id = w.id), '')
		FROM works w WHERE w.id = ?
	`, workID)
	return err
}

func (s *Store) CreateWork(ctx context.Context, userID string, in CreateWorkInput) (*WorkDetail, error) {
	workID, _, err := s.CommitWork(ctx, userID, in)
	if err != nil {
		return nil, err
	}
	return s.GetWork(ctx, userID, workID)
}

// CommitWork returns the matched work ID and whether it was created, only after
// the transaction commits. Callers needing details can load them separately.
func (s *Store) CommitWork(ctx context.Context, userID string, in CreateWorkInput) (string, bool, error) {
	status, enrichStatus, err := validateCreateWork(in)
	if err != nil {
		return "", false, err
	}

	now := s.now().UnixMilli()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = tx.Rollback() }()
	workID, editionID, created, err := s.matchOrCreateWorkTx(ctx, tx, in, enrichStatus, now)
	if err != nil {
		return "", false, err
	}
	if in.Owned {
		if err := insertManualCopyTx(ctx, tx, userID, workID, editionID, in, now); err != nil {
			return "", false, err
		}
	}
	if userID != "" {
		if err := s.upsertInitialUserBookTx(ctx, tx, userID, workID, status, in, now); err != nil {
			return "", false, err
		}
	}

	if err := syncUserStateQueue(ctx, tx, userID, workID, &status); err != nil {
		return "", false, fmt.Errorf("sync work state: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return "", false, err
	}
	return workID, created, nil
}

func validateCreateWork(in CreateWorkInput) (string, string, error) {
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return "", "", fmt.Errorf("%w: title is required", ErrInvalidInput)
	}
	if err := validateRating(in.Rating); err != nil {
		return "", "", err
	}
	status := strings.TrimSpace(in.Status)
	if status == "" {
		status = "none"
	}
	if !validateStatus(status) {
		return "", "", fmt.Errorf("%w: invalid status %q", ErrInvalidInput, status)
	}
	enrichStatus := strings.TrimSpace(in.EnrichmentStatus)
	if enrichStatus == "" {
		enrichStatus = "pending"
	}
	if enrichStatus != "pending" && enrichStatus != "complete" && enrichStatus != "failed" && enrichStatus != "manual" {
		enrichStatus = "pending"
	}

	return status, enrichStatus, nil
}

func insertManualCopyTx(ctx context.Context, tx *sql.Tx, userID, workID, editionID string, in CreateWorkInput, now int64) error {
	copyFormat := NormalizeFormat(in.Format)
	if copyFormat == "unknown" || copyFormat == "" {
		copyFormat = "paperback"
	}
	var edNull sql.NullString
	if editionID != "" {
		edNull = sql.NullString{String: editionID, Valid: true}
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO copies (id, work_id, edition_id, format, quantity, owner_user_id, source, created_at, updated_at)
		VALUES (?, ?, ?, ?, 1, ?, 'manual', ?, ?)
	`, db.NewID(), workID, edNull, copyFormat, userID, now, now)
	if err != nil {
		return fmt.Errorf("insert copy: %w", err)
	}
	return nil
}

func (s *Store) upsertInitialUserBookTx(ctx context.Context, tx *sql.Tx, userID, workID, status string, in CreateWorkInput, now int64) error {
	var ratingNull sql.NullFloat64
	if in.Rating != nil {
		ratingNull = sql.NullFloat64{Float64: *in.Rating, Valid: true}
	}
	dateAdded := s.now().Format("2006-01-02")
	_, err := tx.ExecContext(ctx, `
		INSERT INTO user_books (user_id, work_id, status, rating, tags_json, date_added, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id, work_id) DO UPDATE SET
			status = CASE WHEN excluded.status != 'none' THEN excluded.status ELSE user_books.status END,
			rating = COALESCE(excluded.rating, user_books.rating),
			updated_at = excluded.updated_at
	`, userID, workID, status, ratingNull, encodeStringSlice(in.Tags), dateAdded, now)
	if err != nil {
		return fmt.Errorf("upsert user_book: %w", err)
	}
	return nil
}

func (s *Store) UpdateWork(ctx context.Context, userID, workID string, in UpdateWorkInput) (*WorkDetail, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	work, err := loadCatalogTx(ctx, tx, workID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := s.editWorkFieldsTx(ctx, tx, workID, &work, in); err != nil {
		return nil, err
	}
	if err := s.editRelationshipsTx(ctx, tx, workID, work.overrides, in); err != nil {
		return nil, err
	}
	if err := s.editEditionTx(ctx, tx, workID, work, in); err != nil {
		return nil, err
	}
	if err := s.saveOverridesTx(ctx, tx, workID, work.overrides); err != nil {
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

func (s *Store) DeleteWork(ctx context.Context, userID, workID string) error {
	var coverPath string
	_ = s.db.QueryRowContext(ctx, `SELECT cover_path FROM works WHERE id = ?`, workID).Scan(&coverPath)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := checkOtherWorkRefs(ctx, tx, userID, workID); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM works WHERE id = ?`, workID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	if err := finishWorkDeletion(ctx, tx, userID, workID); err != nil {
		return err
	}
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
		ID:          db.NewID(),
		WorkID:      workID,
		EditionID:   strings.TrimSpace(in.EditionID),
		Format:      format,
		Quantity:    qty,
		OwnerUserID: userID,
		LentTo:      strings.TrimSpace(in.LentTo),
		Notes:       strings.TrimSpace(in.Notes),
		AcquiredAt:  strings.TrimSpace(in.AcquiredAt),
		Source:      source,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO copies (id, work_id, edition_id, format, quantity, owner_user_id, lent_to, notes, acquired_at, source, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, c.ID, c.WorkID, edNull, c.Format, c.Quantity, c.OwnerUserID, c.LentTo, c.Notes, c.AcquiredAt, c.Source, now, now)
	if err != nil {
		return nil, err
	}
	return c, nil
}

func (s *Store) UpdateCopy(ctx context.Context, copyID string, in CopyInput) (*Copy, error) {
	var c Copy
	var edNull, ownerNull sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT id, work_id, edition_id, format, quantity, owner_user_id, lent_to, notes, acquired_at, source, created_at, updated_at
		FROM copies WHERE id = ?
	`, copyID).Scan(&c.ID, &c.WorkID, &edNull, &c.Format, &c.Quantity, &ownerNull, &c.LentTo, &c.Notes, &c.AcquiredAt, &c.Source, &c.CreatedAt, &c.UpdatedAt)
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
		UPDATE copies SET format = ?, quantity = ?, lent_to = ?, notes = ?, acquired_at = ?, updated_at = ?
		WHERE id = ?
	`, c.Format, c.Quantity, c.LentTo, c.Notes, c.AcquiredAt, c.UpdatedAt, c.ID)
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

	cur, err := s.upsertUserStateTx(ctx, tx, userID, workID, in)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return cur, nil
}

func (s *Store) upsertUserStateTx(ctx context.Context, tx *sql.Tx, userID, workID string, in UserStateInput) (*UserBook, error) {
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
	err := tx.QueryRowContext(ctx, `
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

	applyUserStateInput(&cur, in)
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
	if err := syncUserStateQueue(ctx, tx, userID, workID, in.Status); err != nil {
		return nil, err
	}
	return &cur, nil
}

func applyUserStateInput(cur *UserBook, in UserStateInput) {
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
}

func (s *Store) AddReadRun(ctx context.Context, userID, workID string, in ReadRunInput) (*ReadRun, error) {
	status := strings.TrimSpace(in.Status)
	if status == "" {
		status = "finished"
	}
	if !validateRunStatus(status) {
		return nil, fmt.Errorf("%w: invalid run status %q", ErrInvalidInput, status)
	}
	source := normalizeRunSource(in.Source)
	var edNull sql.NullString
	if strings.TrimSpace(in.EditionID) != "" {
		edNull = sql.NullString{String: strings.TrimSpace(in.EditionID), Valid: true}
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
	if err := s.insertReadRun(ctx, r, edNull); err != nil {
		return nil, err
	}
	return r, nil
}

func (s *Store) UpdateReadRun(ctx context.Context, userID, runID string, in ReadRunInput) (*ReadRun, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var r ReadRun
	var edNull sql.NullString
	var pagesNull, durNull sql.NullInt64
	err = tx.QueryRowContext(ctx, `
		SELECT id, user_id, work_id, edition_id, format, status, started_at, finished_at, pages_read, duration_seconds, source, source_key, created_at
		FROM read_runs WHERE id = ? AND user_id = ?
	`, runID, userID).Scan(&r.ID, &r.UserID, &r.WorkID, &edNull, &r.Format, &r.Status, &r.StartedAt, &r.FinishedAt, &pagesNull, &durNull, &r.Source, &r.SourceKey, &r.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	previousStatus := r.Status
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
	if err := saveReadRun(ctx, tx, &r, previousStatus); err != nil {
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
	defer tx.Rollback()

	work, err := loadCatalogTx(ctx, tx, workID)
	if err != nil {
		return err
	}
	if cand != nil {
		work.fillFields(cand)
		if err := s.fillRelationshipsTx(ctx, tx, workID, work.overrides, cand); err != nil {
			return err
		}
		if err := fillEditionTx(ctx, tx, workID, work.overrides, cand); err != nil {
			return err
		}
	}
	if coverFile != "" {
		work.cover = filepath.Base(coverFile)
	}
	_, err = tx.ExecContext(ctx, `
		UPDATE works SET description = ?, first_published_year = ?, openlibrary_work_key = ?, hardcover_book_id = ?,
			cover_path = ?, enrichment_status = 'complete', enrichment_error = '', updated_at = ?
		WHERE id = ?
	`, work.description, work.year, work.olKey, work.hcID, work.cover, s.now().UnixMilli(), workID)
	if err != nil {
		return err
	}
	if err := s.rebuildFTSTx(ctx, tx, workID); err != nil {
		return err
	}
	return tx.Commit()
}
