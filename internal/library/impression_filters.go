package library

import (
	"context"
	"fmt"
	"slices"
)

type impressionDimension struct {
	name, path, value string
	allowed           []string
}

func impressionDimensions(f ListFilter) []impressionDimension {
	return []impressionDimension{
		{"mood", "$.moods", f.Mood, canonicalMoods},
		{"pace", "$.pace", f.Pace, canonicalPaces},
		{"worked", "$.worked", f.Worked, canonicalFacets},
		{"dragged", "$.dragged", f.Dragged, canonicalFacets},
		{"dnf_reason", "$.dnf_reason", f.DNFReason, canonicalDNFReasons},
		{"keep", "$.keep", f.Keep, canonicalKeeps},
	}
}

// ImpressionFilterOptions exposes the same enum values used by list validation.
func ImpressionFilterOptions() map[string][]string {
	out := make(map[string][]string)
	for _, d := range impressionDimensions(ListFilter{}) {
		out[d.name] = slices.Clone(d.allowed)
	}
	return out
}

func validateImpressionFilters(f ListFilter) error {
	for _, d := range impressionDimensions(f) {
		if d.value != "" && !slices.Contains(d.allowed, d.value) {
			return fmt.Errorf("%w: invalid %s filter %q", ErrInvalidInput, d.name, d.value)
		}
	}
	return nil
}

func impressionFilterClauses(userID string, f ListFilter) ([]string, []any) {
	var clauses []string
	var args []any
	for _, d := range impressionDimensions(f) {
		if d.value == "" {
			continue
		}
		clauses = append(clauses, `EXISTS (SELECT 1 FROM user_books ub, json_each(ub.impression_json, ?) j
			WHERE ub.user_id = ? AND ub.work_id = w.id AND j.type = 'text' AND j.value = ?)`)
		args = append(args, d.path, userID, d.value)
	}
	return clauses, args
}

// ImpressionFacets counts distinct visible works per current canonical impression label.
// A caller's own user_books row grants visibility, even without a household copy.
func (s *Store) ImpressionFacets(ctx context.Context, userID string) (map[string][]LabelCount, error) {
	out := make(map[string][]LabelCount)
	for _, d := range impressionDimensions(ListFilter{}) {
		counts, err := s.impressionFacetCounts(ctx, userID, d)
		if err != nil {
			return nil, fmt.Errorf("impression facet %s: %w", d.name, err)
		}
		out[d.name] = counts
	}
	return out, nil
}

func (s *Store) impressionFacetCounts(ctx context.Context, userID string, d impressionDimension) ([]LabelCount, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT j.value, COUNT(DISTINCT ub.work_id)
		FROM user_books ub, json_each(ub.impression_json, ?) j
		WHERE ub.user_id = ? AND j.type = 'text'
		GROUP BY j.value ORDER BY COUNT(DISTINCT ub.work_id) DESC, j.value`, d.path, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LabelCount{}
	for rows.Next() {
		var b LabelCount
		if err := rows.Scan(&b.Label, &b.Count); err != nil {
			return nil, err
		}
		if slices.Contains(d.allowed, b.Label) {
			out = append(out, b)
		}
	}
	return out, rows.Err()
}
