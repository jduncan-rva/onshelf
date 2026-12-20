package library

import (
	"context"
	"fmt"
	"sort"
)

// statsYearCandidate yields the four-digit year of a column holding an exact
// year ("2026") or a date with a valid month prefix ("2026-03...").
func statsYearCandidate(col string) string {
	return `SELECT substr(` + col + `, 1, 4) AS y FROM %s WHERE user_id = ? AND (` + col + ` GLOB '[0-9][0-9][0-9][0-9]' OR (substr(` + col + `, 1, 7) GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]' AND substr(` + col + `, 6, 2) BETWEEN '01' AND '12'))`
}

// statsAvailableYears returns the caller's discoverable years, newest first,
// always including the current and selected years.
func (s *Store) statsAvailableYears(ctx context.Context, userID, selected string) ([]string, error) {
	query := fmt.Sprintf(statsYearCandidate("started_at"), "read_runs") + ` UNION ` +
		fmt.Sprintf(statsYearCandidate("finished_at"), "read_runs") + ` UNION ` +
		fmt.Sprintf(statsYearCandidate("date_added"), "user_books") + ` UNION ` +
		`SELECT year FROM reading_goals WHERE user_id = ?`
	rows, err := s.db.QueryContext(ctx, query, userID, userID, userID, userID)
	if err != nil {
		return nil, fmt.Errorf("list stats years: %w", err)
	}
	defer rows.Close()
	seen := map[string]bool{selected: true, s.now().Format("2006"): true}
	for rows.Next() {
		var y string
		if err := rows.Scan(&y); err != nil {
			return nil, fmt.Errorf("scan stats year: %w", err)
		}
		seen[y] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list stats years: %w", err)
	}
	years := make([]string, 0, len(seen))
	for y := range seen {
		years = append(years, y)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(years)))
	return years, nil
}
