package library

import (
	"fmt"
	"math"
	"strings"
)

// Canonical per-work lengths, shared by summaries, length filters, and manual
// page_count writes. Pages come from the first positive page_count among
// non-audiobook editions in primary-edition order; duration from the first
// positive duration_seconds, preferring audiobook editions, ordered by id (as
// statsListening does).
const (
	canonicalPageOrderSQL = `(CASE WHEN e.isbn13 != '' THEN 0 WHEN e.isbn10 != '' THEN 1 ELSE 2 END), e.created_at ASC, e.id ASC`
	canonicalPagesSQL     = `(SELECT e.page_count FROM editions e
		WHERE e.work_id = w.id AND e.format != 'audiobook' AND e.page_count > 0
		ORDER BY ` + canonicalPageOrderSQL + ` LIMIT 1)`
	canonicalDurationSQL = `(SELECT e.duration_seconds FROM editions e
		WHERE e.work_id = w.id AND e.duration_seconds > 0
		ORDER BY (CASE WHEN e.format = 'audiobook' THEN 0 ELSE 1 END), e.id ASC LIMIT 1)`
)

// intRange is an inclusive integer range; a nil bound is open.
type intRange struct{ lo, hi *int }

func ptr(v int) *int { return &v }

// lengthBuckets are half-open ranges expressed as inclusive integer ranges:
// pages 1–299 / 300–499 / ≥500; duration <8h / 8h–<15h / ≥15h in seconds.
var lengthBuckets = map[string]struct{ pages, seconds intRange }{
	"short":  {intRange{ptr(1), ptr(299)}, intRange{ptr(1), ptr(480*60 - 1)}},
	"medium": {intRange{ptr(300), ptr(499)}, intRange{ptr(480 * 60), ptr(900*60 - 1)}},
	"long":   {intRange{ptr(500), nil}, intRange{ptr(900 * 60), nil}},
}

func (r intRange) clause(expr string) (string, []any) {
	switch {
	case r.lo != nil && r.hi != nil:
		return expr + ` BETWEEN ? AND ?`, []any{*r.lo, *r.hi}
	case r.lo != nil:
		return expr + ` >= ?`, []any{*r.lo}
	default:
		return expr + ` <= ?`, []any{*r.hi}
	}
}

func minutesToSeconds(v *int) *int {
	if v == nil {
		return nil
	}
	return ptr(*v * 60)
}

// Search and filter bounds; documented in openapi.yaml.
const (
	maxQueryRunes   = 256
	maxQueryTerms   = 16
	maxFilterValues = 20
)

// boundQuery truncates a query to maxQueryRunes characters and maxQueryTerms
// whitespace-separated terms.
func boundQuery(q string) string {
	if r := []rune(q); len(r) > maxQueryRunes {
		q = string(r[:maxQueryRunes])
	}
	return strings.Join(firstN(strings.Fields(q), maxQueryTerms), " ")
}

func firstN[T any](v []T, n int) []T {
	if len(v) > n {
		return v[:n]
	}
	return v
}

func normalizeStructuredFilters(f ListFilter) (ListFilter, error) {
	f.Query = boundQuery(f.Query)
	f.Title, f.Author = strings.TrimSpace(f.Title), strings.TrimSpace(f.Author)
	f.Genres, f.Tags = cleanTerms(f.Genres), cleanTerms(f.Tags)
	if len(f.Genres) > maxFilterValues || len(f.Tags) > maxFilterValues {
		return f, fmt.Errorf("%w: at most %d genre and %d tag filters are allowed", ErrInvalidInput, maxFilterValues, maxFilterValues)
	}
	f.Length = strings.ToLower(strings.TrimSpace(f.Length))
	if _, ok := lengthBuckets[f.Length]; f.Length != "" && !ok {
		return f, fmt.Errorf("%w: invalid length filter %q (expected short, medium, or long)", ErrInvalidInput, f.Length)
	}
	if err := validateIntBounds("pages", f.MinPages, f.MaxPages); err != nil {
		return f, err
	}
	if err := validateIntBounds("duration_minutes", f.MinDurationMinutes, f.MaxDurationMinutes); err != nil {
		return f, err
	}
	for _, v := range []*int{f.MinDurationMinutes, f.MaxDurationMinutes} {
		if v != nil && *v > math.MaxInt/60 {
			return f, fmt.Errorf("%w: duration_minutes bound exceeds maximum %d", ErrInvalidInput, math.MaxInt/60)
		}
	}
	return f, validateRatingFilters(f)
}

// cleanTerms trims values and drops empty ones.
func cleanTerms(values []string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func validateIntBounds(name string, lo, hi *int) error {
	if (lo != nil && *lo < 0) || (hi != nil && *hi < 0) {
		return fmt.Errorf("%w: min_%s and max_%s must be non-negative integers", ErrInvalidInput, name, name)
	}
	if lo != nil && hi != nil && *lo > *hi {
		return fmt.Errorf("%w: min_%s %d exceeds max_%s %d", ErrInvalidInput, name, *lo, name, *hi)
	}
	return nil
}

func validateRatingFilters(f ListFilter) error {
	for _, r := range []*float64{f.MinRating, f.MaxRating} {
		if r != nil && (math.IsNaN(*r) || *r < 0.25 || *r > 5 || math.Mod(*r*4, 1) != 0) {
			return fmt.Errorf("%w: rating bound %v must be 0.25 to 5 in quarter steps", ErrInvalidInput, *r)
		}
	}
	if f.MinRating != nil && f.MaxRating != nil && *f.MinRating > *f.MaxRating {
		return fmt.Errorf("%w: min_rating %v exceeds max_rating %v", ErrInvalidInput, *f.MinRating, *f.MaxRating)
	}
	if f.Rated != nil && !*f.Rated && (f.MinRating != nil || f.MaxRating != nil) {
		return fmt.Errorf("%w: rated=false cannot be combined with min_rating or max_rating", ErrInvalidInput)
	}
	return nil
}

// structuredFilterClauses returns the ANDed text, genre, tag, length and
// caller-rating predicates, each a correlated predicate on w.
func structuredFilterClauses(userID string, f ListFilter) ([]string, []any) {
	var clauses []string
	var args []any
	add := func(clause string, a ...any) {
		clauses = append(clauses, clause)
		args = append(args, a...)
	}
	if f.Title != "" {
		add(`instr(onshelf_lower(w.title), onshelf_lower(?)) > 0`, f.Title)
	}
	if f.Author != "" {
		add(`EXISTS (SELECT 1 FROM work_authors wa JOIN authors a ON a.id = wa.author_id
			WHERE wa.work_id = w.id AND instr(onshelf_lower(a.name), onshelf_lower(?)) > 0)`, f.Author)
	}
	if len(f.Genres) > 0 {
		in := strings.TrimSuffix(strings.Repeat("onshelf_lower(?),", len(f.Genres)), ",")
		_, genres := idList(f.Genres)
		add(`EXISTS (SELECT 1 FROM json_each(w.genres_json) g WHERE onshelf_lower(trim(g.value)) IN (`+in+`))`, genres...)
	}
	for _, tag := range f.Tags {
		add(`(EXISTS (SELECT 1 FROM json_each(w.index_tags_json) t WHERE onshelf_lower(trim(t.value)) = onshelf_lower(?))
			OR EXISTS (SELECT 1 FROM user_books ub, json_each(ub.tags_json) tag
			WHERE ub.work_id = w.id AND ub.user_id = ? AND onshelf_lower(trim(tag.value)) = onshelf_lower(?)))`, tag, userID, tag)
	}
	lengthClauses, lengthArgs := lengthFilterClauses(f)
	clauses, args = append(clauses, lengthClauses...), append(args, lengthArgs...)
	ratingClauses, ratingArgs := ratingFilterClauses(userID, f)
	return append(clauses, ratingClauses...), append(args, ratingArgs...)
}

// lengthFilterClauses ANDs a length bucket (pages OR duration, unless format
// selects the unit) with inclusive page and duration bounds. Unknown lengths
// are NULL and never match.
func lengthFilterClauses(f ListFilter) ([]string, []any) {
	var clauses []string
	var args []any
	if b, ok := lengthBuckets[f.Length]; ok {
		pages, pageArgs := b.pages.clause(canonicalPagesSQL)
		seconds, secondArgs := b.seconds.clause(canonicalDurationSQL)
		switch f.Format {
		case "physical", "ebook":
			clauses, args = append(clauses, pages), append(args, pageArgs...)
		case "audiobook":
			clauses, args = append(clauses, seconds), append(args, secondArgs...)
		default:
			clauses, args = append(clauses, "("+pages+" OR "+seconds+")"), append(append(args, pageArgs...), secondArgs...)
		}
	}
	for _, bound := range []struct {
		r    intRange
		expr string
	}{
		{intRange{f.MinPages, f.MaxPages}, canonicalPagesSQL},
		{intRange{minutesToSeconds(f.MinDurationMinutes), minutesToSeconds(f.MaxDurationMinutes)}, canonicalDurationSQL},
	} {
		if bound.r.lo != nil || bound.r.hi != nil {
			clause, a := bound.r.clause(bound.expr)
			clauses, args = append(clauses, clause), append(args, a...)
		}
	}
	return clauses, args
}

func ratingFilterClauses(userID string, f ListFilter) ([]string, []any) {
	const rated = `EXISTS (SELECT 1 FROM user_books ub WHERE ub.user_id = ? AND ub.work_id = w.id AND ub.rating IS NOT NULL`
	var clauses []string
	var args []any
	if f.Rated != nil && !*f.Rated {
		return []string{"NOT " + rated + ")"}, []any{userID}
	}
	if f.Rated != nil || f.MinRating != nil || f.MaxRating != nil {
		clause := rated
		args = append(args, userID)
		if f.MinRating != nil {
			clause += ` AND ub.rating >= ?`
			args = append(args, *f.MinRating)
		}
		if f.MaxRating != nil {
			clause += ` AND ub.rating <= ?`
			args = append(args, *f.MaxRating)
		}
		clauses = append(clauses, clause+")")
	}
	return clauses, args
}
