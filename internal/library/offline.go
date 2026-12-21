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
func (s *Store) OfflineWorks(ctx context.Context, userID string) ([]OfflineWork, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT w.id FROM works w WHERE `+visibleWork+`
		ORDER BY w.sort_title ASC, w.id ASC
	`, userID, userID, userID)
	if err != nil {
		return nil, fmt.Errorf("list offline works: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]OfflineWork, 0, len(ids))
	for _, id := range ids {
		w, err := s.GetWork(ctx, userID, id)
		if err != nil {
			return nil, fmt.Errorf("load offline work %s: %w", id, err)
		}
		verdict, headline := s.computeVerdict(w)
		i10, i13 := offlineISBNs(w.Editions)
		out = append(out, OfflineWork{
			ID: w.ID, Title: w.Title, Authors: w.Authors, Series: w.Series,
			OwnedCopies: w.OwnedCopies, OwnedFormats: w.OwnedFormats,
			AudiobookshelfURL: w.AudiobookshelfURL, UserStatus: w.UserStatus,
			ISBN10s: i10, ISBN13s: i13, Verdict: verdict, Headline: headline,
		})
	}
	return out, nil
}

// Include every stored identifier and its equivalent ISBN form when available.
func offlineISBNs(editions []Edition) ([]string, []string) {
	i10s, i13s := []string{}, []string{}
	for _, ed := range editions {
		if ed.ISBN10 != "" {
			i10s = append(i10s, ed.ISBN10)
		}
		if ed.ISBN13 != "" {
			i13s = append(i13s, ed.ISBN13)
		}
		for _, raw := range []string{ed.ISBN10, ed.ISBN13} {
			i10, i13, ok := NormalizeISBN(raw)
			if !ok {
				continue
			}
			if i10 != "" {
				i10s = append(i10s, i10)
			}
			i13s = append(i13s, i13)
		}
	}
	slices.Sort(i10s)
	slices.Sort(i13s)
	return slices.Compact(i10s), slices.Compact(i13s)
}
