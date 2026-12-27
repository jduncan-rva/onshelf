package library

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/db"
)

type UserStateInput struct {
	Status             *string             `json:"status"`
	StatusIfUnset      bool                `json:"status_if_unset"`
	Rating             *float64            `json:"rating"`
	ClearRating        bool                `json:"clear_rating"`
	Reflection         *string             `json:"reflection"`
	Tags               []string            `json:"tags"`
	Impression         *Impression         `json:"impression"`
	ImpressionOverflow *ImpressionOverflow `json:"-"`
	DateAdded          *string             `json:"date_added"`
	// LogCompletion (valid with status "read" or "dnf") also records one manual
	// finished or dnf run dated today when the caller has no matching run for the work.
	LogCompletion bool `json:"log_completion"`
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

// OptionalInt distinguishes an omitted JSON field (Set=false) from an explicit
// null (Set=true, Value=nil) or integer value including zero (Set=true, Value!=nil).
type OptionalInt struct {
	Set   bool
	Value *int
}

func (o *OptionalInt) UnmarshalJSON(data []byte) error {
	o.Set = true
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		o.Value = nil
		return nil
	}
	var v int
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	o.Value = &v
	return nil
}

// ReadRunPatch holds presence-aware editable fields for UpdateReadRun.
// Omitted or blank status/format preserve existing values; nil dates preserve
// and empty strings clear; OptionalInt preserves when Set is false, clears on
// explicit null, and persists supplied integers including zero.
type ReadRunPatch struct {
	Format          string      `json:"format"`
	Status          string      `json:"status"`
	StartedAt       *string     `json:"started_at"`
	FinishedAt      *string     `json:"finished_at"`
	PagesRead       OptionalInt `json:"pages_read"`
	DurationSeconds OptionalInt `json:"duration_seconds"`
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
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0.25 || v > 5.0 {
		return fmt.Errorf("%w: rating must be between 0.25 and 5.0", ErrInvalidInput)
	}
	// Round check for quarter-star steps
	if math.Abs(v*4-math.Round(v*4)) > 1e-6 {
		return fmt.Errorf("%w: rating must be in 0.25 increments", ErrInvalidInput)
	}
	return nil
}

func (s *Store) upsertInitialUserBookTx(ctx context.Context, tx *sql.Tx, userID, workID, status string, in CreateWorkInput, now int64) error {
	if userID == "" {
		return nil
	}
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

func validateConditionalStatus(in UserStateInput) error {
	if in.StatusIfUnset && (in.Status == nil || *in.Status != "tbr") {
		return fmt.Errorf("%w: status_if_unset requires status tbr", ErrInvalidInput)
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
	if err := validateConditionalStatus(in); err != nil {
		return nil, err
	}
	if in.LogCompletion && (in.Status == nil || (*in.Status != "read" && *in.Status != "dnf")) {
		return nil, fmt.Errorf("%w: log_completion requires status \"read\" or \"dnf\"", ErrInvalidInput)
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
	if in.LogCompletion {
		if err := s.ensureOutcomeRunTx(ctx, tx, userID, workID, *in.Status); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return cur, nil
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

func (s *Store) upsertUserStateTx(ctx context.Context, tx *sql.Tx, userID, workID string, in UserStateInput) (*UserBook, error) {
	if err := requireAttachableWork(ctx, tx, userID, workID); err != nil {
		return nil, fmt.Errorf("check work visible: %w", err)
	}

	cur := UserBook{
		UserID:    userID,
		WorkID:    workID,
		Status:    "none",
		Tags:      []string{},
		DateAdded: s.now().Format("2006-01-02"),
	}
	if _, err := readUserBook(ctx, tx, &cur); err != nil {
		return nil, err
	}

	prevReflection := cur.Reflection
	in = conditionalUserState(cur.Status, in)
	applyUserStateInput(&cur, in)
	cur.Tags = normalizeStringSlice(cur.Tags)
	if err := ValidateImpression(cur.Impression, cur.Status); err != nil {
		return nil, err
	}
	impressionJSON, overflowJSON, err := encodeImpression(cur)
	if err != nil {
		return nil, err
	}
	cur.UpdatedAt = s.now().UnixMilli()
	tagsBytes, _ := json.Marshal(cur.Tags)

	var saveRating sql.NullFloat64
	if cur.Rating != nil {
		saveRating = sql.NullFloat64{Float64: *cur.Rating, Valid: true}
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO user_books (user_id, work_id, status, rating, reflection, tags_json, impression_json, impression_locked, impression_overflow_json, date_added, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id, work_id) DO UPDATE SET
			status = excluded.status,
			rating = excluded.rating,
			reflection = excluded.reflection,
			tags_json = excluded.tags_json,
			impression_json = excluded.impression_json,
			impression_locked = excluded.impression_locked,
			impression_overflow_json = excluded.impression_overflow_json,
			date_added = excluded.date_added,
			updated_at = excluded.updated_at
	`, cur.UserID, cur.WorkID, cur.Status, saveRating, cur.Reflection, string(tagsBytes), impressionJSON, cur.ImpressionLocked, overflowJSON, cur.DateAdded, cur.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if err := syncUserStateQueue(ctx, tx, userID, workID, in.Status); err != nil {
		return nil, err
	}
	if err := s.syncImpressionExtractionTx(ctx, tx, &cur, prevReflection, in.Impression != nil, cur.UpdatedAt); err != nil {
		return nil, err
	}
	return &cur, nil
}

// ensureOutcomeRunTx inserts one manual finished or dnf run dated today unless
// the user already has any matching run (dated or not) for the work. For read
// completions, pages come from the primary (oldest) edition; format and
// listening duration are never inferred.
func (s *Store) ensureOutcomeRunTx(ctx context.Context, tx *sql.Tx, userID, workID, userStatus string) error {
	runStatus := "dnf"
	if userStatus == "read" {
		runStatus = "finished"
	}
	exists, err := hasOutcomeRunTx(ctx, tx, userID, workID, runStatus)
	if err != nil || exists {
		return err
	}
	r, err := s.newReadRun(userID, workID, ReadRunInput{Status: runStatus, FinishedAt: s.now().Format("2006-01-02")})
	if err != nil {
		return err
	}
	if runStatus == "finished" {
		var pages sql.NullInt64
		err = tx.QueryRowContext(ctx, `SELECT page_count FROM editions WHERE work_id = ? ORDER BY created_at ASC, id ASC LIMIT 1`, workID).Scan(&pages)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("load primary edition pages: %w", err)
		}
		if pages.Valid && pages.Int64 > 0 {
			v := int(pages.Int64)
			r.PagesRead = &v
		}
	}
	if err := insertReadRunTx(ctx, tx, r); err != nil {
		return fmt.Errorf("insert %s outcome run: %w", runStatus, err)
	}
	return nil
}

func hasOutcomeRunTx(ctx context.Context, tx *sql.Tx, userID, workID, runStatus string) (bool, error) {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM read_runs WHERE user_id = ? AND work_id = ? AND status = ?`, userID, workID, runStatus).Scan(&n); err != nil {
		return false, fmt.Errorf("count %s runs: %w", runStatus, err)
	}
	return n > 0, nil
}

// reconcileOutcomeStatusTx moves a current Read or DNF status back once the
// user has no matching run left for the work: to TBR when the user owns a
// hardcover or paperback copy, otherwise to none. Other statuses and fields are untouched.
func (s *Store) reconcileOutcomeStatusTx(ctx context.Context, tx *sql.Tx, userID, workID, runStatus string) error {
	userStatus := ""
	switch runStatus {
	case "finished":
		userStatus = "read"
	case "dnf":
		userStatus = "dnf"
	default:
		return nil
	}
	exists, err := hasOutcomeRunTx(ctx, tx, userID, workID, runStatus)
	if err != nil || exists {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE user_books SET updated_at = ?,
			status = CASE WHEN EXISTS (SELECT 1 FROM copies c WHERE c.work_id = user_books.work_id AND `+ownedPrintCopy+`) THEN 'tbr' ELSE 'none' END
		WHERE user_id = ? AND work_id = ? AND status = ?`, s.now().UnixMilli(), userID, userID, workID, userStatus); err != nil {
		return fmt.Errorf("reconcile %s status: %w", userStatus, err)
	}
	return nil
}

func conditionalUserState(current string, in UserStateInput) UserStateInput {
	if in.StatusIfUnset && current != "none" {
		in.Status = nil
	}
	return in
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
	if in.Reflection != nil {
		cur.Reflection = *in.Reflection
	}
	if in.Tags != nil {
		cur.Tags = in.Tags
	}
	applyImpressionInput(cur, in)
	if in.DateAdded != nil {
		cur.DateAdded = strings.TrimSpace(*in.DateAdded)
	}
}

func applyImpressionInput(cur *UserBook, in UserStateInput) {
	if in.Impression != nil {
		cur.Impression = in.Impression
		cur.ImpressionLocked = true
		if in.ImpressionOverflow != nil {
			cur.ImpressionOverflow = in.ImpressionOverflow
		}
	} else if cur.Impression != nil && in.Status != nil {
		if cur.Status != "dnf" {
			cur.Impression.DNFReason = nil
		}
		if cur.Status == "dnf" && cur.Impression.Keep != nil && *cur.Impression.Keep == "reread" {
			cur.Impression.Keep = nil
		}
	}
}

func (s *Store) AddReadRun(ctx context.Context, userID, workID string, in ReadRunInput) (*ReadRun, error) {
	r, err := s.newReadRun(userID, workID, in)
	if err != nil {
		return nil, err
	}
	if err := s.insertReadRun(ctx, r); err != nil {
		return nil, err
	}
	return r, nil
}

func (s *Store) newReadRun(userID, workID string, in ReadRunInput) (*ReadRun, error) {
	status := strings.TrimSpace(in.Status)
	if status == "" {
		status = "finished"
	}
	if !validateRunStatus(status) {
		return nil, fmt.Errorf("%w: invalid run status %q", ErrInvalidInput, status)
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
		Source:          normalizeRunSource(in.Source),
		SourceKey:       strings.TrimSpace(in.SourceKey),
		CreatedAt:       s.now().UnixMilli(),
	}
	if r.Format == "unknown" {
		r.Format = ""
	}
	return r, nil
}

func (s *Store) UpdateReadRun(ctx context.Context, userID, runID string, in ReadRunPatch) (*ReadRun, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	r, err := loadReadRunTx(ctx, tx, userID, runID)
	if err != nil {
		return nil, err
	}
	previousStatus := r.Status
	if err := applyReadRunPatch(r, in); err != nil {
		return nil, err
	}
	if err := saveReadRun(ctx, tx, r, previousStatus); err != nil {
		return nil, err
	}
	if (previousStatus == "finished" || previousStatus == "dnf") && r.Status != previousStatus {
		if err := s.reconcileOutcomeStatusTx(ctx, tx, userID, r.WorkID, previousStatus); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return r, nil
}

func loadReadRunTx(ctx context.Context, tx *sql.Tx, userID, runID string) (*ReadRun, error) {
	var r ReadRun
	var edNull sql.NullString
	var pagesNull, durNull sql.NullInt64
	err := tx.QueryRowContext(ctx, `
		SELECT id, user_id, work_id, edition_id, format, status, started_at, finished_at, pages_read, duration_seconds, source, source_key, created_at
		FROM read_runs WHERE id = ? AND user_id = ?
	`, runID, userID).Scan(&r.ID, &r.UserID, &r.WorkID, &edNull, &r.Format, &r.Status, &r.StartedAt, &r.FinishedAt, &pagesNull, &durNull, &r.Source, &r.SourceKey, &r.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	r.EditionID = edNull.String
	r.PagesRead = intPtr(pagesNull)
	r.DurationSeconds = intPtr(durNull)
	return &r, nil
}

func intPtr(v sql.NullInt64) *int {
	if !v.Valid {
		return nil
	}
	n := int(v.Int64)
	return &n
}

func applyReadRunPatch(r *ReadRun, in ReadRunPatch) error {
	if status := strings.TrimSpace(in.Status); status != "" {
		if !validateRunStatus(status) {
			return fmt.Errorf("%w: invalid run status %q", ErrInvalidInput, status)
		}
		r.Status = status
	}
	if format := strings.TrimSpace(in.Format); format != "" {
		r.Format = NormalizeFormat(format)
	}
	if in.StartedAt != nil {
		r.StartedAt = strings.TrimSpace(*in.StartedAt)
	}
	if in.FinishedAt != nil {
		r.FinishedAt = strings.TrimSpace(*in.FinishedAt)
	}
	if in.PagesRead.Set {
		r.PagesRead = in.PagesRead.Value
	}
	if in.DurationSeconds.Set {
		r.DurationSeconds = in.DurationSeconds.Value
	}
	return nil
}

// DeleteReadRun removes one of the user's runs; deleting the last finished or
// dnf run reconciles a matching Read or DNF status (see reconcileOutcomeStatusTx).
func (s *Store) DeleteReadRun(ctx context.Context, userID, runID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var workID, status string
	err = tx.QueryRowContext(ctx, `SELECT work_id, status FROM read_runs WHERE id = ? AND user_id = ?`, runID, userID).Scan(&workID, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM read_runs WHERE id = ? AND user_id = ?`, runID, userID); err != nil {
		return err
	}
	if status == "finished" || status == "dnf" {
		if err := s.reconcileOutcomeStatusTx(ctx, tx, userID, workID, status); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) insertReadRun(ctx context.Context, r *ReadRun) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := requireAttachableWork(ctx, tx, r.UserID, r.WorkID); err != nil {
		return err
	}
	if err := insertReadRunTx(ctx, tx, r); err != nil {
		return err
	}
	if r.Source == "manual" {
		if r.Status == "finished" || r.Status == "reading" {
			status := r.Status
			if status == "finished" {
				status = "read"
			}
			if _, err := s.upsertUserStateTx(ctx, tx, r.UserID, r.WorkID, UserStateInput{Status: &status}); err != nil {
				return err
			}
		} else if err := syncUpNext(ctx, tx, r.UserID, r.WorkID, r.Status); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func insertReadRunTx(ctx context.Context, tx *sql.Tx, r *ReadRun) error {
	edNull, err := validateEditionTx(ctx, tx, r.WorkID, r.EditionID)
	if err != nil {
		return err
	}
	r.EditionID = edNull.String
	_, err = tx.ExecContext(ctx, `
		INSERT INTO read_runs (id, user_id, work_id, edition_id, format, status, started_at, finished_at, pages_read, duration_seconds, source, source_key, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, r.ID, r.UserID, r.WorkID, edNull, r.Format, r.Status, r.StartedAt, r.FinishedAt, nullableInt(r.PagesRead), nullableInt(r.DurationSeconds), r.Source, r.SourceKey, r.CreatedAt)
	return err
}

func saveReadRun(ctx context.Context, tx *sql.Tx, r *ReadRun, previousStatus string) error {
	_, err := tx.ExecContext(ctx, `
 UPDATE read_runs SET format = ?, status = ?, started_at = ?, finished_at = ?, pages_read = ?, duration_seconds = ?
 WHERE id = ? AND user_id = ?
 `, r.Format, r.Status, r.StartedAt, r.FinishedAt, nullableInt(r.PagesRead), nullableInt(r.DurationSeconds), r.ID, r.UserID)
	if err != nil {
		return err
	}
	if previousStatus != r.Status {
		if err := syncUpNext(ctx, tx, r.UserID, r.WorkID, r.Status); err != nil {
			return err
		}
	}
	return nil
}

func nullableInt(value *int) sql.NullInt64 {
	if value == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: int64(*value), Valid: true}
}
