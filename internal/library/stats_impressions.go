package library

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

type ImpressionRating struct {
	Label         string   `json:"label"`
	Count         int      `json:"count"`
	AverageRating *float64 `json:"average_rating"`
}

type ScopedImpressionRatings struct {
	Year    []ImpressionRating `json:"year"`
	AllTime []ImpressionRating `json:"all_time"`
}

type DNFReasonBreakdown struct {
	ScopedCounts
	CurrentWorks []LabelCount `json:"current_works"`
}

type ImpressionBreakdowns struct {
	MoodBreakdown      ScopedImpressionRatings `json:"mood_breakdown"`
	PaceBreakdown      ScopedImpressionRatings `json:"pace_breakdown"`
	WorkedBreakdown    ScopedImpressionRatings `json:"worked_breakdown"`
	DraggedBreakdown   ScopedImpressionRatings `json:"dragged_breakdown"`
	DNFReasonBreakdown DNFReasonBreakdown      `json:"dnf_reason_breakdown"`
}

type ImpressionStatsResponse struct {
	Year string `json:"year"`
	ImpressionBreakdowns
}

func (s *Store) statsYear(year string) (string, error) {
	if strings.TrimSpace(year) == "" {
		return s.now().Format("2006"), nil
	}
	if !validGoalYear(year) {
		return "", fmt.Errorf("%w: year must be four digits", ErrInvalidInput)
	}
	return year, nil
}

func (s *Store) ImpressionStats(ctx context.Context, userID, year string) (*ImpressionStatsResponse, error) {
	year, err := s.statsYear(year)
	if err != nil {
		return nil, err
	}
	out := &ImpressionStatsResponse{Year: year}
	if err := s.statsImpressions(ctx, userID, year, &out.ImpressionBreakdowns); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) statsImpressions(ctx context.Context, userID, year string, out *ImpressionBreakdowns) error {
	targets := map[string]*ScopedImpressionRatings{
		"mood": &out.MoodBreakdown, "pace": &out.PaceBreakdown,
		"worked": &out.WorkedBreakdown, "dragged": &out.DraggedBreakdown,
	}
	for _, d := range impressionDimensions(ListFilter{}) {
		if target := targets[d.name]; target != nil {
			if err := s.statsImpressionDimension(ctx, userID, year, d, target); err != nil {
				return fmt.Errorf("stats %s: %w", d.name, err)
			}
		}
	}
	return s.statsDNFReasons(ctx, userID, year, &out.DNFReasonBreakdown)
}

func (s *Store) statsImpressionDimension(ctx context.Context, userID, year string, d impressionDimension, out *ScopedImpressionRatings) error {
	var err error
	out.Year, err = s.statsImpressionRatings(ctx, userID, d, ` AND `+statsDated+` AND substr(r.finished_at, 1, 4) = ?`, year)
	if err != nil {
		return err
	}
	out.AllTime, err = s.statsImpressionRatings(ctx, userID, d, "")
	return err
}

// Group by work first so rereads count individually without double-weighting the current rating.
func (s *Store) statsImpressionRatings(ctx context.Context, userID string, d impressionDimension, filter string, args ...any) ([]ImpressionRating, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT label, SUM(runs), ROUND(AVG(rating), 2) FROM (
		SELECT j.value AS label, COUNT(DISTINCT r.id) AS runs, ub.rating
		FROM read_runs r JOIN user_books ub ON ub.user_id = r.user_id AND ub.work_id = r.work_id,
		json_each(ub.impression_json, ?) j
		WHERE r.user_id = ? AND r.status = 'finished' AND j.type = 'text'`+filter+`
		GROUP BY j.value, r.work_id, ub.rating
	) GROUP BY label ORDER BY SUM(runs) DESC, label`, append([]any{d.path, userID}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ImpressionRating{}
	for rows.Next() {
		var b ImpressionRating
		if err := rows.Scan(&b.Label, &b.Count, &b.AverageRating); err != nil {
			return nil, err
		}
		if slices.Contains(d.allowed, b.Label) {
			out = append(out, b)
		}
	}
	return out, rows.Err()
}

func (s *Store) statsDNFReasons(ctx context.Context, userID, year string, out *DNFReasonBreakdown) error {
	// Reasons are current work-level impressions, not immutable per-run attributes.
	rows, err := s.db.QueryContext(ctx, `SELECT json_extract(ub.impression_json, '$.dnf_reason') AS label,
		COUNT(DISTINCT CASE WHEN `+statsDated+` AND substr(r.finished_at, 1, 4) = ? THEN r.id END),
		COUNT(DISTINCT r.id), COUNT(DISTINCT CASE WHEN ub.status = 'dnf' THEN ub.work_id END)
		FROM user_books ub LEFT JOIN read_runs r ON r.user_id = ub.user_id AND r.work_id = ub.work_id AND r.status = 'dnf'
		WHERE ub.user_id = ? AND json_type(ub.impression_json, '$.dnf_reason') = 'text'
		GROUP BY label ORDER BY label`, year, userID)
	if err != nil {
		return err
	}
	defer rows.Close()
	*out = DNFReasonBreakdown{ScopedCounts: emptyScoped(), CurrentWorks: []LabelCount{}}
	for rows.Next() {
		var label string
		var yr, all, current int
		if err := rows.Scan(&label, &yr, &all, &current); err != nil {
			return err
		}
		if slices.Contains(canonicalDNFReasons, label) {
			out.Year = appendPositiveCount(out.Year, label, yr)
			out.AllTime = appendPositiveCount(out.AllTime, label, all)
			out.CurrentWorks = appendPositiveCount(out.CurrentWorks, label, current)
		}
	}
	return rows.Err()
}

func appendPositiveCount(rows []LabelCount, label string, count int) []LabelCount {
	if count > 0 {
		return append(rows, LabelCount{Label: label, Count: count})
	}
	return rows
}
