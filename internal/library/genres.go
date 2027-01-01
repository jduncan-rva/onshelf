package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"unicode/utf8"
)

const (
	maxGenres      = 10
	maxGenreLength = 40
)

// NormalizeGenres trims, collapses internal whitespace, drops empty values and
// labels longer than 40 characters, deduplicates case-insensitively keeping the
// first spelling, and caps the result at 10 genres. Always returns a non-nil slice.
func NormalizeGenres(items []string) []string {
	out := make([]string, 0, min(len(items), maxGenres))
	seen := make(map[string]struct{}, len(items))
	for _, raw := range items {
		label := strings.Join(strings.Fields(raw), " ")
		if label == "" || utf8.RuneCountInString(label) > maxGenreLength {
			continue
		}
		key := strings.ToLower(label)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, label)
		if len(out) >= maxGenres {
			break
		}
	}
	return out
}

func encodeGenres(items []string) string {
	b, _ := json.Marshal(NormalizeGenres(items))
	return string(b)
}

func (s *Store) editGenresTx(ctx context.Context, tx *sql.Tx, workID string, overrides map[string]bool, genres *[]string) error {
	if genres == nil {
		return nil
	}
	overrides["genres"] = true
	_, err := tx.ExecContext(ctx, `UPDATE works SET genres_json = ? WHERE id = ?`, encodeGenres(*genres), workID)
	return err
}

func (s *Store) fillGenresTx(ctx context.Context, tx *sql.Tx, workID string, overrides map[string]bool, genres []string) (bool, error) {
	if overrides["genres"] {
		return false, nil
	}
	clean := NormalizeGenres(genres)
	if len(clean) == 0 {
		return false, nil
	}
	b, _ := json.Marshal(clean)
	return rowsChanged(tx.ExecContext(ctx, `UPDATE works SET genres_json = ?1 WHERE id = ?2 AND genres_json != ?1`, string(b), workID))
}

// FacetScope optionally restricts genre and tag facet counts using the same
// ownership and reading_state axes as ListWorks.
type FacetScope struct {
	Ownership    string
	ReadingState string
}

func scopedVisibleWorkClauses(userID string, scope []FacetScope) (string, []any, error) {
	var f FacetScope
	if len(scope) > 0 {
		f = scope[0]
	}
	ownership, err := normalizeOwnershipFilter(f.Ownership)
	if err != nil {
		return "", nil, err
	}
	readingState, err := normalizeReadingStateFilter(f.ReadingState)
	if err != nil {
		return "", nil, err
	}
	clauses := []string{visibleWork}
	args := []any{userID, userID, userID, userID}
	axisClauses, axisArgs := axisFilterClauses(userID, ownership, readingState)
	clauses = append(clauses, axisClauses...)
	args = append(args, axisArgs...)
	return strings.Join(clauses, " AND "), args, nil
}

// ListGenres returns shared catalog genre counts across the caller's visible
// works (optionally scoped by ownership and reading_state), ordered by
// descending count then ascending label.
func (s *Store) ListGenres(ctx context.Context, userID string, scope ...FacetScope) ([]LabelCount, error) {
	where, args, err := scopedVisibleWorkClauses(userID, scope)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT MIN(trim(g.value)) AS label, COUNT(DISTINCT w.id) AS count
		FROM works w, json_each(w.genres_json) g
		WHERE `+where+` AND trim(g.value) != ''
		GROUP BY onshelf_lower(trim(g.value))
		ORDER BY count DESC, onshelf_lower(MIN(trim(g.value))) ASC
	`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]LabelCount, 0)
	for rows.Next() {
		var lc LabelCount
		if err := rows.Scan(&lc.Label, &lc.Count); err != nil {
			return nil, err
		}
		out = append(out, lc)
	}
	return out, rows.Err()
}
