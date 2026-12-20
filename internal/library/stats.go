package library

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// Dated aggregates include only runs with a recognizable year and month.
const statsDated = `substr(r.finished_at, 1, 7) GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]' AND substr(r.finished_at, 6, 2) BETWEEN '01' AND '12'`

// Explicit zero remains zero; invalid negative values never contribute.
const statsListening = `CASE WHEN r.format = 'audiobook' THEN MAX(0, COALESCE(r.duration_seconds,
 (SELECT e.duration_seconds FROM editions e WHERE e.id = r.edition_id AND e.work_id = r.work_id AND e.duration_seconds > 0),
 (SELECT e.duration_seconds FROM editions e WHERE e.work_id = r.work_id AND e.format = 'audiobook' AND e.duration_seconds > 0 ORDER BY e.id LIMIT 1), 0)) ELSE 0 END`

const statsPages = `COALESCE(r.pages_read, (SELECT e.page_count FROM editions e WHERE e.work_id = r.work_id AND e.page_count IS NOT NULL LIMIT 1), 0)`

func (s *Store) Stats(ctx context.Context, userID, year string) (*StatsResponse, error) {
	if strings.TrimSpace(year) == "" {
		year = s.now().Format("2006")
	} else if !validGoalYear(year) {
		return nil, fmt.Errorf("%w: year must be four digits", ErrInvalidInput)
	}
	resp := &StatsResponse{Year: year, BooksByMonth: make([]MonthBucket, 12), BooksByYear: []YearBucket{}, FormatBreakdown: []LabelCount{}, RatingDistribution: []LabelCount{}, LengthDistribution: emptyScoped(), GenreBreakdown: emptyScoped(), TagBreakdown: emptyScoped(), RatingByFormat: ScopedFormatRatings{Year: []FormatRating{}, AllTime: []FormatRating{}}, RecentRuns: []RecentRun{}}
	for i := range resp.BooksByMonth {
		resp.BooksByMonth[i].Month = fmt.Sprintf("%s-%02d", year, i+1)
	}
	for _, load := range []func() error{
		func() error { return s.statsSummary(ctx, userID, &resp.Summary) },
		func() error { return s.statsListeningTotal(ctx, userID, &resp.Summary) },
		func() error { return s.statsUnownedTBR(ctx, userID, &resp.Summary) },
		func() error { return s.statsMonthlyFinished(ctx, userID, resp) },
		func() error { return s.statsMonthlyAdded(ctx, userID, resp) },
		func() error { return s.statsYearly(ctx, userID, resp) },
		func() error { return s.statsAvailableYears(ctx, userID, resp) },
		func() error { return s.statsFormats(ctx, userID, resp) },
		func() error { return s.statsRatings(ctx, userID, resp) },
		func() error { return s.statsLengths(ctx, userID, resp) },
		func() error {
			return s.statsLabelBreakdown(ctx, userID, resp.Year, `works w ON w.id = r.work_id`, `w.genres_json`, &resp.GenreBreakdown)
		},
		func() error {
			return s.statsLabelBreakdown(ctx, userID, resp.Year, `user_books ub ON ub.user_id = r.user_id AND ub.work_id = r.work_id`, `ub.tags_json`, &resp.TagBreakdown)
		},
		func() error { return s.statsFormatRatings(ctx, userID, resp) },
		func() error { return s.statsRecent(ctx, userID, resp) },
		func() error { return s.statsDNF(ctx, userID, resp) },
	} {
		if err := load(); err != nil {
			return nil, err
		}
	}
	var err error
	resp.Goal, err = s.readingGoal(ctx, userID, resp.Year)
	if err != nil {
		return nil, err
	}
	return resp, nil
}

func (s *Store) statsListeningTotal(ctx context.Context, userID string, summary *StatsSummary) error {
	return s.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(`+statsListening+`), 0) FROM read_runs r WHERE r.user_id = ? AND r.status = 'finished'`, userID).Scan(&summary.ListeningSecondsTotal)
}

// statsUnownedTBR counts the caller's tbr works that have no household copy; a current snapshot independent of year.
func (s *Store) statsUnownedTBR(ctx context.Context, userID string, summary *StatsSummary) error {
	return s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM user_books ub WHERE ub.user_id = ? AND ub.status = 'tbr' AND NOT EXISTS (SELECT 1 FROM copies c WHERE c.work_id = ub.work_id)`, userID).Scan(&summary.UnownedTBR)
}

func (s *Store) statsMonthlyFinished(ctx context.Context, userID string, resp *StatsResponse) error {
	rows, err := s.db.QueryContext(ctx, `SELECT substr(r.finished_at, 1, 7), COUNT(1), SUM(`+statsPages+`), SUM(`+statsListening+`) FROM read_runs r WHERE r.user_id = ? AND r.status = 'finished' AND substr(r.finished_at, 1, 4) = ? AND `+statsDated+` GROUP BY 1`, userID, resp.Year)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var month string
		var books, pages, seconds int
		if err := rows.Scan(&month, &books, &pages, &seconds); err != nil {
			return err
		}
		if n, err := strconv.Atoi(strings.TrimPrefix(month, resp.Year+"-")); err == nil && n >= 1 && n <= 12 && len(month) == 7 {
			resp.BooksByMonth[n-1].Books = books
			resp.BooksByMonth[n-1].Pages = pages
			resp.Summary.ReadThisYear += books
			resp.Summary.PagesThisYear += pages
			resp.Summary.ListeningSecondsThisYear += seconds
		}
	}
	return rows.Err()
}
func (s *Store) statsMonthlyAdded(ctx context.Context, userID string, resp *StatsResponse) error {
	rows, err := s.db.QueryContext(ctx, `SELECT substr(date_added, 1, 7), COUNT(1) FROM user_books WHERE user_id = ? AND substr(date_added, 1, 4) = ? GROUP BY 1`, userID, resp.Year)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var month string
		var added int
		if err := rows.Scan(&month, &added); err != nil {
			return err
		}
		if n, err := strconv.Atoi(strings.TrimPrefix(month, resp.Year+"-")); err == nil && n >= 1 && n <= 12 && len(month) == 7 {
			resp.BooksByMonth[n-1].Added = added
		}
	}
	return rows.Err()
}
func (s *Store) statsYearly(ctx context.Context, userID string, resp *StatsResponse) error {
	rows, err := s.db.QueryContext(ctx, `SELECT substr(r.finished_at, 1, 4), COUNT(1), SUM(`+statsPages+`), SUM(`+statsListening+`) FROM read_runs r WHERE r.user_id = ? AND r.status = 'finished' AND `+statsDated+` GROUP BY 1 ORDER BY 1`, userID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var b YearBucket
		if err := rows.Scan(&b.Year, &b.Books, &b.Pages, &b.ListeningSeconds); err != nil {
			return err
		}
		resp.BooksByYear = append(resp.BooksByYear, b)
	}
	return rows.Err()
}

// statsAvailableYears lists the caller's own history years plus the current and selected year, newest first.
func (s *Store) statsAvailableYears(ctx context.Context, userID string, resp *StatsResponse) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT substr(r.finished_at, 1, 4) FROM read_runs r WHERE r.user_id = ? AND r.status IN ('finished', 'dnf') AND `+statsDated+`
		UNION
		SELECT substr(date_added, 1, 4) FROM user_books WHERE user_id = ? AND substr(date_added, 1, 4) GLOB '[0-9][0-9][0-9][0-9]'`, userID, userID)
	if err != nil {
		return err
	}
	defer rows.Close()
	seen := map[string]bool{s.now().Format("2006"): true, resp.Year: true}
	for rows.Next() {
		var year string
		if err := rows.Scan(&year); err != nil {
			return err
		}
		seen[year] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	resp.AvailableYears = make([]string, 0, len(seen))
	for year := range seen {
		resp.AvailableYears = append(resp.AvailableYears, year)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(resp.AvailableYears)))
	return nil
}
func (s *Store) statsFormats(ctx context.Context, userID string, resp *StatsResponse) error {
	rows, err := s.db.QueryContext(ctx, `SELECT CASE WHEN r.format != '' THEN r.format ELSE 'unknown' END AS fmt, COUNT(1) FROM read_runs r WHERE r.user_id = ? AND r.status = 'finished' GROUP BY fmt ORDER BY COUNT(1) DESC`, userID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var b LabelCount
		if err := rows.Scan(&b.Label, &b.Count); err != nil {
			return err
		}
		resp.FormatBreakdown = append(resp.FormatBreakdown, b)
	}
	return rows.Err()
}
func (s *Store) statsRatings(ctx context.Context, userID string, resp *StatsResponse) error {
	rows, err := s.db.QueryContext(ctx, `SELECT rating FROM user_books WHERE user_id = ? AND rating IS NOT NULL`, userID)
	if err != nil {
		return err
	}
	defer rows.Close()
	buckets := make(map[string]int)
	for rows.Next() {
		var rating float64
		if err := rows.Scan(&rating); err != nil {
			return err
		}
		rounded := math.Max(1, math.Min(5, math.Round(rating*2)/2))
		buckets[strconv.FormatFloat(rounded, 'f', -1, 64)]++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, k := range []string{"1", "1.5", "2", "2.5", "3", "3.5", "4", "4.5", "5"} {
		resp.RatingDistribution = append(resp.RatingDistribution, LabelCount{Label: k, Count: buckets[k]})
	}
	return nil
}

func emptyScoped() ScopedCounts { return ScopedCounts{Year: []LabelCount{}, AllTime: []LabelCount{}} }

// statsLabelBreakdown counts the caller's finished runs per distinct genre or tag for the selected year and all time.
// join and column are trusted constants; the tag join binds ub.user_id to the run owner so only the caller's tags count.
func (s *Store) statsLabelBreakdown(ctx context.Context, userID, year, join, column string, out *ScopedCounts) error {
	var err error
	if out.Year, err = s.statsLabelCounts(ctx, userID, join, column, ` AND `+statsDated+` AND substr(r.finished_at, 1, 4) = ?`, year); err != nil {
		return err
	}
	out.AllTime, err = s.statsLabelCounts(ctx, userID, join, column, "")
	return err
}

func (s *Store) statsLabelCounts(ctx context.Context, userID, join, column, filter string, args ...any) ([]LabelCount, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT MIN(trim(je.value)), COUNT(DISTINCT r.id)
 FROM read_runs r JOIN `+join+`, json_each(CASE WHEN json_valid(`+column+`) AND json_type(`+column+`) = 'array' THEN `+column+` ELSE '[]' END) je
 WHERE r.user_id = ? AND r.status = 'finished' AND je.type = 'text' AND trim(je.value) != ''`+filter+`
 GROUP BY lower(trim(je.value)) ORDER BY COUNT(DISTINCT r.id) DESC, lower(MIN(trim(je.value))) ASC LIMIT 10`, append([]any{userID}, args...)...)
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
		out = append(out, b)
	}
	return out, rows.Err()
}

// statsLengthLabels is the fixed order of page-length buckets; every bucket is always returned.
var statsLengthLabels = []string{"under_200", "200_349", "350_499", "500_plus", "unknown"}

// statsLengths fills the caller's finished-run page-length distribution for the selected year and all time.
func (s *Store) statsLengths(ctx context.Context, userID string, resp *StatsResponse) error {
	var err error
	if resp.LengthDistribution.Year, err = s.statsLengthCounts(ctx, userID, ` AND `+statsDated+` AND substr(r.finished_at, 1, 4) = ?`, resp.Year); err != nil {
		return err
	}
	resp.LengthDistribution.AllTime, err = s.statsLengthCounts(ctx, userID, "")
	return err
}

// statsLengthCounts groups finished runs by page length; extra filters are appended after the user_id predicate.
func (s *Store) statsLengthCounts(ctx context.Context, userID, filter string, args ...any) ([]LabelCount, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT CASE WHEN pages <= 0 THEN 'unknown' WHEN pages < 200 THEN 'under_200' WHEN pages < 350 THEN '200_349' WHEN pages < 500 THEN '350_499' ELSE '500_plus' END AS bucket, COUNT(1)
 FROM (SELECT `+statsPages+` AS pages FROM read_runs r WHERE r.user_id = ? AND r.status = 'finished'`+filter+`) GROUP BY bucket`, append([]any{userID}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := make(map[string]int, len(statsLengthLabels))
	for rows.Next() {
		var label string
		var count int
		if err := rows.Scan(&label, &count); err != nil {
			return nil, err
		}
		counts[label] = count
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]LabelCount, 0, len(statsLengthLabels))
	for _, label := range statsLengthLabels {
		out = append(out, LabelCount{Label: label, Count: counts[label]})
	}
	return out, nil
}

func (s *Store) statsRecent(ctx context.Context, userID string, resp *StatsResponse) error {
	rows, err := s.db.QueryContext(ctx, `SELECT r.id, r.work_id, w.title, w.cover_path, r.format, r.status, r.started_at, r.finished_at, r.pages_read, r.source,
 COALESCE((SELECT group_concat(name, ', ') FROM (SELECT a.name FROM work_authors wa JOIN authors a ON a.id = wa.author_id WHERE wa.work_id = r.work_id ORDER BY wa.position)), '')
 FROM read_runs r JOIN works w ON w.id = r.work_id WHERE r.user_id = ? ORDER BY COALESCE(NULLIF(r.finished_at, ''), NULLIF(r.started_at, ''), '0000') DESC, r.created_at DESC LIMIT 15`, userID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var rr RecentRun
		var cover string
		var pages sql.NullInt64
		if err := rows.Scan(&rr.RunID, &rr.WorkID, &rr.Title, &cover, &rr.Format, &rr.Status, &rr.StartedAt, &rr.FinishedAt, &pages, &rr.Source, &rr.Authors); err != nil {
			return err
		}
		rr.HasCover = cover != ""
		if rr.HasCover {
			rr.CoverURL = "/api/v1/covers/" + rr.WorkID
		}
		if pages.Valid {
			v := int(pages.Int64)
			rr.PagesRead = &v
		}
		resp.RecentRuns = append(resp.RecentRuns, rr)
	}
	return rows.Err()
}

// statsSummary collects visible catalog totals and the caller's scalar metrics.
func (s *Store) statsSummary(ctx context.Context, userID string, summary *StatsSummary) error {
	if err := s.visibleCatalogTotals(ctx, userID, summary); err != nil {
		return err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT work_id), COALESCE(SUM(quantity), 0) FROM copies`).Scan(&summary.OwnedWorks, &summary.OwnedCopies); err != nil {
		return err
	}
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(DISTINCT c.work_id) FROM copies c
		WHERE COALESCE((SELECT ub.status FROM user_books ub WHERE ub.user_id = ? AND ub.work_id = c.work_id), 'none') IN ('none', 'tbr')
	`, userID).Scan(&summary.OwnedUnread); err != nil {
		return err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM user_books WHERE user_id = ? AND status = 'tbr'`, userID).Scan(&summary.TBRCount); err != nil {
		return err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM user_books WHERE user_id = ? AND status = 'reading'`, userID).Scan(&summary.ReadingCount); err != nil {
		return err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM user_books WHERE user_id = ? AND status = 'read'`, userID).Scan(&summary.ReadWorks); err != nil {
		return err
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM read_runs WHERE user_id = ? AND status = 'finished'`, userID).Scan(&summary.ReadRunsTotal); err != nil {
		return err
	}

	var avg sql.NullFloat64
	if err := s.db.QueryRowContext(ctx, `SELECT AVG(rating) FROM user_books WHERE user_id = ? AND rating IS NOT NULL`, userID).Scan(&avg); err != nil {
		return err
	}
	if avg.Valid {
		v := math.Round(avg.Float64*100) / 100
		summary.AverageRating = &v
	}

	return nil
}

// statsFormatRatings fills the caller's average rating per run format for the selected year and all time.
func (s *Store) statsFormatRatings(ctx context.Context, userID string, resp *StatsResponse) error {
	var err error
	if resp.RatingByFormat.Year, err = s.statsFormatRatingRows(ctx, userID, ` AND `+statsDated+` AND substr(r.finished_at, 1, 4) = ?`, resp.Year); err != nil {
		return err
	}
	resp.RatingByFormat.AllTime, err = s.statsFormatRatingRows(ctx, userID, "")
	return err
}

// statsFormatRatingRows averages the caller's current ratings over distinct rated works per format.
func (s *Store) statsFormatRatingRows(ctx context.Context, userID, filter string, args ...any) ([]FormatRating, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT fmt, ROUND(AVG(rating), 2), COUNT(1) FROM (
 SELECT DISTINCT CASE WHEN r.format != '' THEN r.format ELSE 'unknown' END AS fmt, r.work_id, ub.rating
 FROM read_runs r JOIN user_books ub ON ub.user_id = r.user_id AND ub.work_id = r.work_id
 WHERE r.user_id = ? AND r.status = 'finished' AND ub.rating IS NOT NULL`+filter+`)
 GROUP BY fmt ORDER BY COUNT(1) DESC, fmt ASC`, append([]any{userID}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FormatRating{}
	for rows.Next() {
		var f FormatRating
		if err := rows.Scan(&f.Label, &f.Average, &f.Count); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// statsDNF counts the caller's logged DNF attempts (one per run) for the selected year and all time,
// plus works currently marked dnf; the snapshot is independent of logged runs.
func (s *Store) statsDNF(ctx context.Context, userID string, resp *StatsResponse) error {
	d := &resp.DNFSummary
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1), COALESCE(SUM(`+statsDated+` AND substr(r.finished_at, 1, 4) = ?), 0) FROM read_runs r WHERE r.user_id = ? AND r.status = 'dnf'`, resp.Year, userID).Scan(&d.AllTime, &d.Year); err != nil {
		return err
	}
	return s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM user_books WHERE user_id = ? AND status = 'dnf'`, userID).Scan(&d.CurrentWorks)
}
