package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/db"
)

type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type workMatch struct {
	workID, editionID, by string
}

func findWorkByMatch(ctx context.Context, q rowQuerier, isbn10, isbn13, asin, olWorkKey, title, primaryAuthor string) (workMatch, error) {
	for _, match := range []struct{ query, value, by string }{
		{"SELECT work_id, id FROM editions WHERE isbn13 = ?", isbn13, "isbn13"},
		{"SELECT work_id, id FROM editions WHERE isbn10 = ?", isbn10, "isbn10"},
		{"SELECT work_id, id FROM editions WHERE asin = ?", asin, "asin"},
		{"SELECT id, '' FROM works WHERE openlibrary_work_key = ? LIMIT 1", olWorkKey, "openlibrary_work_key"},
		{"SELECT id, '' FROM works WHERE normalized_key = ? LIMIT 1", WorkNormalizedKey(title, primaryAuthor), "title_author"},
	} {
		if match.by == "title_author" {
			if strings.TrimSpace(title) == "" {
				continue
			}
		} else if match.value == "" {
			continue
		}
		var result workMatch
		err := q.QueryRowContext(ctx, match.query, match.value).Scan(&result.workID, &result.editionID)
		if err == nil {
			result.by = match.by
			return result, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return workMatch{}, err
		}
	}
	return workMatch{}, nil
}

// matchOrCreateWorkTx serializes catalog matching and insertion with other writers.
func (s *Store) matchOrCreateWorkTx(ctx context.Context, tx *sql.Tx, in CreateWorkInput, enrichStatus string, now int64) (string, string, bool, error) {
	title := strings.TrimSpace(in.Title)
	i10, i13, _ := NormalizeISBN(in.ISBN)
	primaryAuthor := ""
	if len(in.Authors) > 0 {
		primaryAuthor = in.Authors[0]
	}
	asin := strings.ToUpper(strings.TrimSpace(in.ASIN))
	match, err := findWorkByMatch(ctx, tx, i10, i13, asin, in.OpenLibraryWorkKey, title, primaryAuthor)
	if err != nil {
		return "", "", false, err
	}
	workID := match.workID
	if workID == "" {
		workID = db.NewID()
		if err := s.insertWorkTx(ctx, tx, workID, title, primaryAuthor, in, enrichStatus, now); err != nil {
			return "", "", false, err
		}
	}

	if err := s.attachSeriesTx(ctx, tx, workID, in); err != nil {
		return "", "", false, err
	}

	editionID := match.editionID
	if editionID == "" && (i10 != "" || i13 != "" || asin != "" || in.PageCount != nil || strings.TrimSpace(in.Publisher) != "") {
		editionID = db.NewID()
		_, err := tx.ExecContext(ctx, `
			INSERT INTO editions (id, work_id, isbn10, isbn13, asin, format, title, publisher, published_year, page_count, language, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, editionID, workID, i10, i13, asin, NormalizeFormat(in.Format), title, strings.TrimSpace(in.Publisher), in.FirstPublishedYear, in.PageCount, strings.TrimSpace(in.Language), now)
		if err != nil {
			return "", "", false, fmt.Errorf("insert edition: %w", err)
		}
	}

	return workID, editionID, match.workID == "", nil
}

func (s *Store) attachSeriesTx(ctx context.Context, tx *sql.Tx, workID string, in CreateWorkInput) error {
	if strings.TrimSpace(in.SeriesName) != "" {
		sid, err := s.upsertSeriesTx(ctx, tx, in.SeriesName)
		if err != nil {
			return err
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
				return err
			}
		}
	}
	return nil
}

func (s *Store) insertWorkTx(ctx context.Context, tx *sql.Tx, workID, title, primaryAuthor string, in CreateWorkInput, enrichStatus string, now int64) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO works (
			id, title, sort_title, normalized_key, description, first_published_year,
			openlibrary_work_key, hardcover_book_id, cover_source_url, enrichment_status, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, workID, title, SortTitle(title), WorkNormalizedKey(title, primaryAuthor),
		strings.TrimSpace(in.Description), in.FirstPublishedYear,
		strings.TrimSpace(in.OpenLibraryWorkKey), in.HardcoverBookID, strings.TrimSpace(in.CoverSourceURL),
		enrichStatus, now, now)
	if err != nil {
		return fmt.Errorf("insert work: %w", err)
	}

	for idx, aName := range in.Authors {
		aid, err := s.upsertAuthorTx(ctx, tx, aName)
		if err != nil {
			return err
		}
		if aid == "" {
			continue
		}
		_, err = tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO work_authors (work_id, author_id, role, position)
			VALUES (?, ?, 'author', ?)
		`, workID, aid, idx)
		if err != nil {
			return err
		}
	}
	return nil
}

// AudiobookRunInput represents the current listening snapshot for a stable source key.
// Dates are UTC ISO dates or timestamps, or empty when unknown.
type AudiobookRunInput struct {
	Title, Author, ISBN, ASIN, SourceKey, StartedAt, FinishedAt, Status string
	DurationSeconds                                                     *int
}

func (s *Store) UpsertAudiobookRun(ctx context.Context, userID string, in AudiobookRunInput) error {
	if strings.TrimSpace(in.SourceKey) == "" || strings.TrimSpace(in.Title) == "" {
		return fmt.Errorf("%w: source key and title are required", ErrInvalidInput)
	}
	if in.Status != "reading" && in.Status != "finished" {
		return fmt.Errorf("%w: invalid audiobook status", ErrInvalidInput)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	now := s.now().UTC()
	var workID, runID string
	var editionID sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT work_id, id, edition_id FROM read_runs
		WHERE user_id = ? AND source = 'audiobookshelf' AND source_key = ?`,
		userID, in.SourceKey).Scan(&workID, &runID, &editionID)
	if errors.Is(err, sql.ErrNoRows) {
		var ed string
		workID, ed, _, err = s.matchOrCreateWorkTx(ctx, tx, CreateWorkInput{
			Title: in.Title, Authors: []string{in.Author}, ISBN: in.ISBN, ASIN: in.ASIN, Format: "audiobook",
		}, "pending", now.UnixMilli())
		editionID = sql.NullString{String: ed, Valid: ed != ""}
		runID = db.NewID()
	}
	if err != nil {
		return fmt.Errorf("match audiobook: %w", err)
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO read_runs (id, user_id, work_id, edition_id, format, status, started_at, finished_at, duration_seconds, source, source_key, created_at)
		VALUES (?, ?, ?, ?, 'audiobook', ?, ?, ?, ?, 'audiobookshelf', ?, ?)
		ON CONFLICT(user_id, source, source_key) WHERE source_key != '' DO UPDATE SET
			status = excluded.status, started_at = excluded.started_at, finished_at = excluded.finished_at,
			duration_seconds = excluded.duration_seconds
	`, runID, userID, workID, editionID, in.Status, in.StartedAt, in.FinishedAt, in.DurationSeconds, in.SourceKey, now.UnixMilli())
	if err != nil {
		return fmt.Errorf("upsert audiobook run: %w", err)
	}
	status := "reading"
	if in.Status == "finished" {
		status = "read"
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO user_books (user_id, work_id, status, date_added, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(user_id, work_id) DO UPDATE SET
			status = CASE WHEN user_books.status = 'read' THEN 'read' ELSE excluded.status END,
			updated_at = excluded.updated_at
	`, userID, workID, status, now.Format("2006-01-02"), now.UnixMilli())
	if err != nil {
		return fmt.Errorf("upsert audiobook reader status: %w", err)
	}
	if err := s.rebuildFTSTx(ctx, tx, workID); err != nil {
		return fmt.Errorf("rebuild audiobook fts: %w", err)
	}
	return tx.Commit()
}
