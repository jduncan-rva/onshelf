package library

import (
	"context"
	"fmt"
	"slices"
)

// OfflineWork is the minimal projection needed for a previously synced bookstore check.
type OfflineWork struct {
	ID                string      `json:"id"`
	Title             string      `json:"title"`
	Authors           []AuthorRef `json:"authors"`
	Series            []SeriesRef `json:"series"`
	OwnedCopies       int         `json:"owned_copies"`
	OwnedFormats      []string    `json:"owned_formats"`
	AudiobookshelfURL string      `json:"audiobookshelf_url,omitempty"`
	UserStatus        string      `json:"user_status"`
	ISBN10s           []string    `json:"isbn10s"`
	ISBN13s           []string    `json:"isbn13s"`
	Verdict           string      `json:"verdict"`
	Headline          string      `json:"headline"`
}

// OfflineWorks lists the caller's entire visible library, without upstream lookups.
// It uses a fixed number of set-oriented queries independent of catalog size and
// closes each result set before executing the next query.
func (s *Store) OfflineWorks(ctx context.Context, userID string) ([]OfflineWork, error) {
	out, index, err := s.loadOfflineWorks(ctx, userID)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return out, nil
	}
	if err := s.loadOfflineAuthors(ctx, userID, out, index); err != nil {
		return nil, err
	}
	if err := s.loadOfflineSeries(ctx, userID, out, index); err != nil {
		return nil, err
	}
	if err := s.loadOfflineISBNs(ctx, userID, out, index); err != nil {
		return nil, err
	}
	copiesByIdx, err := s.loadOfflineCopies(ctx, userID, index)
	if err != nil {
		return nil, err
	}
	for i := range out {
		if copies := copiesByIdx[i]; len(copies) > 0 {
			out[i].OwnedCopies, out[i].OwnedFormats, out[i].AudiobookshelfURL = deriveOwnership(copies)
		}
		out[i].ISBN10s = sortAndCompact(out[i].ISBN10s)
		out[i].ISBN13s = sortAndCompact(out[i].ISBN13s)
		out[i].Verdict, out[i].Headline = verdictForOwnership(out[i].OwnedCopies > 0, out[i].OwnedFormats, out[i].UserStatus)
	}
	return out, nil
}

func (s *Store) loadOfflineWorks(ctx context.Context, userID string) ([]OfflineWork, map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT w.id, w.title, COALESCE(ub.status, 'none')
		FROM works w
		LEFT JOIN user_books ub ON ub.work_id = w.id AND ub.user_id = ?
		WHERE `+visibleWork+`
		ORDER BY w.sort_title ASC, w.id ASC
	`, userID, userID, userID, userID)
	if err != nil {
		return nil, nil, fmt.Errorf("list offline works: %w", err)
	}
	defer rows.Close()

	out := make([]OfflineWork, 0)
	index := make(map[string]int)
	for rows.Next() {
		w := OfflineWork{
			Authors:      []AuthorRef{},
			Series:       []SeriesRef{},
			OwnedFormats: []string{},
			ISBN10s:      []string{},
			ISBN13s:      []string{},
		}
		if err := rows.Scan(&w.ID, &w.Title, &w.UserStatus); err != nil {
			return nil, nil, fmt.Errorf("scan offline work: %w", err)
		}
		index[w.ID] = len(out)
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate offline works: %w", err)
	}
	return out, index, nil
}

func (s *Store) loadOfflineAuthors(ctx context.Context, userID string, out []OfflineWork, index map[string]int) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT wa.work_id, a.id, a.name, wa.role
		FROM work_authors wa
		JOIN authors a ON a.id = wa.author_id
		JOIN works w ON w.id = wa.work_id
		WHERE `+visibleWork+`
		ORDER BY wa.work_id ASC, wa.position ASC, wa.author_id ASC, wa.role ASC
	`, userID, userID, userID)
	if err != nil {
		return fmt.Errorf("load offline authors: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var workID string
		var a AuthorRef
		if err := rows.Scan(&workID, &a.ID, &a.Name, &a.Role); err != nil {
			return fmt.Errorf("scan offline author: %w", err)
		}
		if idx, ok := index[workID]; ok {
			out[idx].Authors = append(out[idx].Authors, a)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate offline authors: %w", err)
	}
	return nil
}

func (s *Store) loadOfflineSeries(ctx context.Context, userID string, out []OfflineWork, index map[string]int) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT ws.work_id, se.id, se.name, ws.position, ws.position_label
		FROM work_series ws
		JOIN series se ON se.id = ws.series_id
		JOIN works w ON w.id = ws.work_id
		WHERE `+visibleWork+`
		ORDER BY ws.work_id ASC, se.name ASC, se.id ASC
	`, userID, userID, userID)
	if err != nil {
		return fmt.Errorf("load offline series: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var workID string
		var sr SeriesRef
		if err := rows.Scan(&workID, &sr.ID, &sr.Name, &sr.Position, &sr.PositionLabel); err != nil {
			return fmt.Errorf("scan offline series: %w", err)
		}
		if sr.PositionLabel == "" {
			sr.PositionLabel = formatPositionLabel(sr.Position)
		}
		if idx, ok := index[workID]; ok {
			out[idx].Series = append(out[idx].Series, sr)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate offline series: %w", err)
	}
	return nil
}

func (s *Store) loadOfflineISBNs(ctx context.Context, userID string, out []OfflineWork, index map[string]int) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT e.work_id, e.isbn10, e.isbn13
		FROM editions e
		JOIN works w ON w.id = e.work_id
		WHERE `+visibleWork+`
		  AND (e.isbn10 != '' OR e.isbn13 != '')
	`, userID, userID, userID)
	if err != nil {
		return fmt.Errorf("load offline editions: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var workID, isbn10, isbn13 string
		if err := rows.Scan(&workID, &isbn10, &isbn13); err != nil {
			return fmt.Errorf("scan offline edition: %w", err)
		}
		if idx, ok := index[workID]; ok {
			appendOfflineISBN(&out[idx], isbn10, isbn13)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate offline editions: %w", err)
	}
	return nil
}

func (s *Store) loadOfflineCopies(ctx context.Context, userID string, index map[string]int) (map[int][]Copy, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT c.work_id, c.format, c.quantity, c.audiobookshelf_url
		FROM copies c
		JOIN works w ON w.id = c.work_id
		WHERE `+visibleWork+`
	`, userID, userID, userID)
	if err != nil {
		return nil, fmt.Errorf("load offline copies: %w", err)
	}
	defer rows.Close()

	copiesByIdx := make(map[int][]Copy)
	for rows.Next() {
		var workID string
		var c Copy
		if err := rows.Scan(&workID, &c.Format, &c.Quantity, &c.AudiobookshelfURL); err != nil {
			return nil, fmt.Errorf("scan offline copy: %w", err)
		}
		if idx, ok := index[workID]; ok {
			copiesByIdx[idx] = append(copiesByIdx[idx], c)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate offline copies: %w", err)
	}
	return copiesByIdx, nil
}

// Include every stored identifier and its equivalent ISBN form when available.
func appendOfflineISBN(w *OfflineWork, isbn10, isbn13 string) {
	if isbn10 != "" {
		w.ISBN10s = append(w.ISBN10s, isbn10)
	}
	if isbn13 != "" {
		w.ISBN13s = append(w.ISBN13s, isbn13)
	}
	for _, raw := range []string{isbn10, isbn13} {
		i10, i13, ok := NormalizeISBN(raw)
		if !ok {
			continue
		}
		if i10 != "" {
			w.ISBN10s = append(w.ISBN10s, i10)
		}
		w.ISBN13s = append(w.ISBN13s, i13)
	}
}

func sortAndCompact(vals []string) []string {
	if len(vals) == 0 {
		return []string{}
	}
	slices.Sort(vals)
	return slices.Compact(vals)
}
