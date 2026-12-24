package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
)

func authorPhotoURL(authorID string) string {
	return "/api/v1/authors/" + authorID + "/photo"
}

// GetAuthor returns one author's profile, caller-visible works, caller-scoped
// stats, and caller-visible series containing any work by this author.
// Returns ErrNotFound if the author does not exist or has zero works visible to userID.
func (s *Store) GetAuthor(ctx context.Context, userID, authorID string) (*AuthorDetail, error) {
	if authorID == "" {
		return nil, ErrNotFound
	}
	var d AuthorDetail
	var photoPath string
	err := s.db.QueryRowContext(ctx, `
		SELECT id, name, bio, short_description, birth_date, death_date,
		       photo_path, wikipedia_url, website_url, enrichment_status
		FROM authors WHERE id = ?
	`, authorID).Scan(
		&d.ID, &d.Name, &d.Bio, &d.ShortDescription, &d.BirthDate, &d.DeathDate,
		&photoPath, &d.WikipediaURL, &d.WebsiteURL, &d.EnrichmentStatus,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get author %s: %w", authorID, err)
	}
	if photoPath != "" {
		d.HasPhoto = true
		d.PhotoURL = authorPhotoURL(d.ID)
	}

	works := make([]WorkSummary, 0)
	err = s.eachRow(ctx, `
		SELECT `+workSummaryColumns+`
		FROM work_authors wa
		JOIN works w ON w.id = wa.work_id
		WHERE wa.author_id = ? AND `+visibleWork+`
		GROUP BY w.id
		ORDER BY (CASE WHEN w.first_published_year IS NULL THEN 1 ELSE 0 END),
		         w.first_published_year ASC, w.sort_title ASC, w.id ASC
	`, []any{authorID, userID, userID, userID, userID}, func(rows *sql.Rows) error {
		var ws WorkSummary
		if err := scanWorkSummary(rows, &ws); err != nil {
			return err
		}
		works = append(works, ws)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list works for author %s: %w", authorID, err)
	}
	if len(works) == 0 {
		return nil, ErrNotFound
	}

	ptrs := make([]*WorkSummary, len(works))
	for i := range works {
		ptrs[i] = &works[i]
	}
	if err := s.hydrateSummaries(ctx, userID, ptrs); err != nil {
		return nil, fmt.Errorf("hydrate works for author %s: %w", authorID, err)
	}

	d.Works = works
	d.TotalWorks = len(works)
	var ratingSum float64
	var ratingCount int
	seriesSeen := make(map[string]struct{})
	seriesIDs := make([]string, 0)
	for _, w := range works {
		if w.Owned {
			d.OwnedWorks++
			d.OwnedCopies += w.OwnedCopies
		}
		if w.UserStatus == "read" {
			d.ReadWorks++
		}
		if w.UserRating != nil {
			ratingSum += *w.UserRating
			ratingCount++
		}
		for _, sr := range w.Series {
			if _, ok := seriesSeen[sr.ID]; !ok {
				seriesSeen[sr.ID] = struct{}{}
				seriesIDs = append(seriesIDs, sr.ID)
			}
		}
	}
	if ratingCount > 0 {
		avg := math.Round((ratingSum/float64(ratingCount))*100) / 100
		d.AverageRating = &avg
	}

	d.Series = make([]SeriesDetail, 0)
	if len(seriesIDs) > 0 {
		series, err := s.visibleSeries(ctx, userID, "", seriesIDs)
		if err != nil {
			return nil, fmt.Errorf("list series for author %s: %w", authorID, err)
		}
		d.Series = series
	}
	return &d, nil
}

// GetAuthorPhotoPath returns the absolute, symlink-resolved path to an author's cached headshot.
func (s *Store) GetAuthorPhotoPath(ctx context.Context, userID, authorID string) (string, error) {
	var file string
	err := s.db.QueryRowContext(ctx, `SELECT a.photo_path FROM authors a WHERE a.id = ? AND EXISTS (
		SELECT 1 FROM work_authors wa JOIN works w ON w.id = wa.work_id
		WHERE wa.author_id = a.id AND `+checkVisibility(true)+`)`,
		authorID, userID, userID, userID, userID).Scan(&file)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("query photo for author %s: %w", authorID, err)
	}
	clean := filepath.Base(file)
	if file == "" || clean == "." || clean == ".." || clean == string(filepath.Separator) {
		return "", ErrNotFound
	}
	full, err := resolveCoverPath(s.coversDir, clean)
	if err != nil {
		if errors.Is(err, ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return "", ErrNotFound
		}
		return "", fmt.Errorf("stat photo for author %s: %w", authorID, err)
	}
	return full, nil
}

// ListPendingAuthorEnrichment promotes due retries and returns up to limit pending authors.
func (s *Store) ListPendingAuthorEnrichment(ctx context.Context, limit int) ([]PendingAuthor, error) {
	if limit <= 0 {
		limit = 10
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin pending author enrichment: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		UPDATE authors SET enrichment_status = 'pending', enrichment_error = '', enrichment_next_at = 0
		WHERE enrichment_next_at > 0 AND enrichment_next_at <= ? AND enrichment_status = 'failed'
	`, s.now().UnixMilli()); err != nil {
		return nil, fmt.Errorf("promote due author enrichment: %w", err)
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT id, name, openlibrary_author_key, wikidata_id, photo_path
		FROM authors
		WHERE enrichment_status = 'pending'
		ORDER BY updated_at ASC, created_at ASC, id ASC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("list pending author enrichment: %w", err)
	}
	defer rows.Close()
	var out []PendingAuthor
	for rows.Next() {
		var p PendingAuthor
		var photoPath string
		if err := rows.Scan(&p.ID, &p.Name, &p.OpenLibraryAuthorKey, &p.WikidataID, &photoPath); err != nil {
			return nil, fmt.Errorf("scan pending author enrichment: %w", err)
		}
		p.HasPhoto = photoPath != ""
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate pending author enrichment: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit pending author enrichment: %w", err)
	}
	return out, nil
}

// QueueAuthorEnrichment marks an author pending and resets its retry counters.
func (s *Store) QueueAuthorEnrichment(ctx context.Context, authorID string) error {
	if authorID == "" {
		return ErrNotFound
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE authors
		SET enrichment_status = 'pending', enrichment_error = '',
		    enrichment_attempts = 0, enrichment_next_at = 0, updated_at = ?
		WHERE id = ?
	`, s.now().UnixMilli(), authorID)
	if err != nil {
		return fmt.Errorf("queue author enrichment for %s: %w", authorID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ApplyAuthorEnrichment merges upstream author metadata without wiping already-populated fields.
// It returns true only if the pending row was claimed and committed.
func (s *Store) ApplyAuthorEnrichment(ctx context.Context, pending PendingAuthor, cand *CandidateAuthor, photoFile string, enrichErr string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	status := "complete"
	if enrichErr != "" {
		status = "failed"
	}
	now := s.now()
	var (
		olKey, bio, shortDesc, birth, death, photo, wikidata, wikiURL, webURL string
		attempts                                                              int
	)
	err = tx.QueryRowContext(ctx, `
		UPDATE authors
		SET enrichment_status = ?, enrichment_error = ?, updated_at = ?
		WHERE id = ? AND enrichment_status = 'pending'
		RETURNING openlibrary_author_key, bio, short_description, birth_date, death_date,
		          photo_path, wikidata_id, wikipedia_url, website_url, enrichment_attempts
	`, status, enrichErr, now.UnixMilli(), pending.ID).Scan(
		&olKey, &bio, &shortDesc, &birth, &death, &photo, &wikidata, &wikiURL, &webURL, &attempts,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return s.authorExistsOrMissing(ctx, tx, pending.ID)
	}
	if err != nil {
		return false, fmt.Errorf("claim author enrichment for %s: %w", pending.ID, err)
	}

	if cand != nil {
		olKey = keepOrFill(olKey, cand.OpenLibraryAuthorKey)
		bio = keepOrFill(bio, cand.Bio)
		shortDesc = keepOrFill(shortDesc, cand.ShortDescription)
		birth = keepOrFill(birth, cand.BirthDate)
		death = keepOrFill(death, cand.DeathDate)
		wikidata = keepOrFill(wikidata, cand.WikidataID)
		wikiURL = keepOrFill(wikiURL, cand.WikipediaURL)
		webURL = keepOrFill(webURL, cand.WebsiteURL)
	}
	if photoFile != "" && photo == "" {
		photo = filepath.Base(photoFile)
	}

	var next int64
	if enrichErr != "" {
		attempts++
		if attempts <= len(failureBackoff) {
			next = now.Add(failureBackoff[attempts-1]).UnixMilli()
		} else {
			log.Printf("enrichment: giving up on author %s after %d failed attempts: %s", pending.ID, attempts, enrichErr)
		}
	} else {
		attempts = 0
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE authors
		SET openlibrary_author_key = ?, bio = ?, short_description = ?, birth_date = ?, death_date = ?,
		    photo_path = ?, wikidata_id = ?, wikipedia_url = ?, website_url = ?,
		    enrichment_attempts = ?, enrichment_next_at = ?
		WHERE id = ?
	`, olKey, bio, shortDesc, birth, death, photo, wikidata, wikiURL, webURL, attempts, next, pending.ID); err != nil {
		return false, fmt.Errorf("update author enrichment for %s: %w", pending.ID, err)
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) authorExistsOrMissing(ctx context.Context, tx *sql.Tx, authorID string) (bool, error) {
	var exists int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM authors WHERE id = ?`, authorID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, fmt.Errorf("check author target %s: %w", authorID, err)
	}
	return false, nil
}

func keepOrFill(existing, candidate string) string {
	if existing != "" {
		return existing
	}
	return candidate
}
