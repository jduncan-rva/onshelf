package library

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/jduncan-rva/onshelf/internal/db"
	"modernc.org/sqlite"
)

// Register before any SQLite connections are opened.
func init() {
	sqlite.MustRegisterDeterministicScalarFunction("onshelf_search_title", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		if args[0] == nil {
			return nil, nil
		}
		value, ok := args[0].(string)
		if !ok {
			return nil, fmt.Errorf("onshelf_search_title: expected text, got %T", args[0])
		}
		return normalizedSearchTitle(value), nil
	})
}

// searchMatch is the query-text part of a works listing: WHERE clauses plus the
// relevance ranking used when no explicit sort is requested. Ranking joins a
// derived table aliased rel whose score sorts ascending (best first).
type searchMatch struct {
	text      string // non-empty only for a non-ISBN, non-ASIN text query
	where     []string
	args      []any
	join      string
	joinArgs  []any
	order     string
	orderArgs []any
}

// bm25 weights for works_fts columns: work_id, title, authors, series, isbns, genres, index_tags, description.
const relevanceJoin = `LEFT JOIN (SELECT work_id, bm25(works_fts, 0.0, 10.0, 4.0, 2.0, 1.0, 2.0, 3.0, 1.0) AS score
	FROM works_fts WHERE works_fts MATCH ?) rel ON rel.work_id = w.id`

func newSearchMatch(userID, raw string) searchMatch {
	q := strings.TrimSpace(raw)
	if q == "" {
		return searchMatch{}
	}
	if i10, i13, ok := NormalizeISBN(q); ok {
		// A 979 ISBN-13 has no ISBN-10; never let '' match identifierless editions.
		return searchMatch{
			where: []string{`EXISTS (SELECT 1 FROM editions e WHERE e.work_id = w.id AND (e.isbn13 = ? OR (? != '' AND e.isbn10 = ?)))`},
			args:  []any{i13, i10, i10},
		}
	}
	if asin, ok := NormalizeASIN(q); ok {
		return searchMatch{
			where: []string{`EXISTS (SELECT 1 FROM editions e WHERE e.work_id = w.id AND e.asin = ?)`},
			args:  []any{asin},
		}
	}
	terms := firstN(strings.Fields(db.FTSQuery(q)), maxQueryTerms)
	if len(terms) == 0 {
		return searchMatch{}
	}
	where, args := textSearchClauses(userID, q)
	title := strings.Join(firstN(searchTokens(q), maxQueryTerms), " ")
	return searchMatch{
		text:     q,
		where:    where,
		args:     args,
		join:     relevanceJoin,
		joinArgs: []any{strings.Join(terms, " OR ")},
		// Exact title, then title prefix, then weighted full-text score.
		order: `CASE WHEN lower(trim(w.title)) = ? THEN 0 WHEN substr(onshelf_search_title(w.title), 1, ?) = ? THEN 1 ELSE 2 END ASC,
			COALESCE(rel.score, 0) ASC`,
		orderArgs: []any{strings.ToLower(q), len([]rune(title)), title},
	}
}

// withTypoFallback runs fetch for m and retries once with typoMatch only when
// m is a free-text query with zero eligible strict hits under f's non-text
// filters (never based on current page length).
func withTypoFallback[T any](
	ctx context.Context,
	s *Store,
	userID string,
	f ListFilter,
	m searchMatch,
	fetch func(searchMatch) (T, int, error),
) (T, int, error) {
	items, total, err := fetch(m)
	if err != nil || total > 0 || m.text == "" {
		return items, total, err
	}
	fuzzy, err := s.typoMatch(ctx, userID, f, m.text)
	if err != nil || fuzzy == nil {
		return items, total, err
	}
	return fetch(*fuzzy)
}

// typoMatch is the conservative fallback used only when strict prefix
// matching found no eligible work: every query term must prefix-match or be
// within a small edit distance of a title or author word of a work that
// passes the caller's visibility boundary and all other filters. Tags are not
// consulted. A nil result means nothing matched.
func (s *Store) typoMatch(ctx context.Context, userID string, f ListFilter, q string) (*searchMatch, error) {
	terms := firstN(searchTokens(q), maxQueryTerms)
	if !slices.ContainsFunc(terms, func(t string) bool { return typoBudget(t) > 0 }) {
		return nil, nil
	}
	hits, err := s.typoHits(ctx, userID, f, terms)
	if err != nil || len(hits) == 0 {
		return nil, err
	}
	slices.SortFunc(hits, compareTypoHits)
	ids := make([]string, len(hits))
	for i, h := range hits {
		ids[i] = h.id
	}
	match := idListMatch(ids)
	return &match, nil
}

// idListMatch restricts a listing to ids, ranked in the given order.
func idListMatch(ids []string) searchMatch {
	idsJSON, _ := json.Marshal(ids) // a []string always marshals
	return searchMatch{
		where:    []string{`w.id IN (SELECT value FROM json_each(?))`},
		args:     []any{string(idsJSON)},
		join:     `LEFT JOIN (SELECT value AS work_id, key AS score FROM json_each(?)) rel ON rel.work_id = w.id`,
		joinArgs: []any{string(idsJSON)},
		order:    `rel.score ASC`,
	}
}

type typoHit struct {
	id, sortTitle    string
	score, titleRank int
}

// typoHits scores every eligible visible work (all filters except the query).
func (s *Store) typoHits(ctx context.Context, userID string, f ListFilter, terms []string) ([]typoHit, error) {
	whereSQL, args := listWorksWhere(userID, f, searchMatch{})
	rows, err := s.db.QueryContext(ctx, `
		SELECT w.id, w.title, w.sort_title,
		       COALESCE((SELECT group_concat(a.name, ' ') FROM work_authors wa JOIN authors a ON a.id = wa.author_id WHERE wa.work_id = w.id), '')
		FROM works w WHERE `+whereSQL, args...)
	if err != nil {
		return nil, fmt.Errorf("typo search: %w", err)
	}
	defer rows.Close()
	var hits []typoHit
	for rows.Next() {
		var id, title, sortTitle, authors string
		if err := rows.Scan(&id, &title, &sortTitle, &authors); err != nil {
			return nil, err
		}
		titleWords := searchTokens(title)
		score, ok := typoScore(terms, append(titleWords, searchTokens(authors)...))
		if !ok {
			continue
		}
		// Prefer works matched by title alone, then shorter titles.
		titleRank := 1000 + len(titleWords)
		if _, inTitle := typoScore(terms, titleWords); inTitle {
			titleRank = len(titleWords)
		}
		hits = append(hits, typoHit{id, strings.ToLower(sortTitle), score, titleRank})
	}
	return hits, rows.Err()
}

// compareTypoHits orders by total edit distance, title rank, sort title, then ID.
func compareTypoHits(a, b typoHit) int {
	if a.score != b.score {
		return a.score - b.score
	}
	if a.titleRank != b.titleRank {
		return a.titleRank - b.titleRank
	}
	if c := strings.Compare(a.sortTitle, b.sortTitle); c != 0 {
		return c
	}
	return strings.Compare(a.id, b.id)
}

// normalizedSearchTitle joins searchTokens with single spaces so title-prefix
// ranking compares query and title under the same punctuation and case rules.
func normalizedSearchTitle(s string) string {
	return strings.Join(searchTokens(s), " ")
}

// searchTokens lowercases and splits on anything but letters and digits,
// mirroring db.FTSQuery's term boundaries.
func searchTokens(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// typoBudget allows no typo in terms under 4 letters, one up to 7, two beyond.
func typoBudget(term string) int {
	switch n := len([]rune(term)); {
	case n < 4:
		return 0
	case n < 8:
		return 1
	default:
		return 2
	}
}

// typoScore sums each term's best distance to a word (0 for a prefix match);
// ok is false when any term has no word within its budget.
func typoScore(terms, words []string) (int, bool) {
	total := 0
	for _, term := range terms {
		best, budget := -1, typoBudget(term)
		for _, w := range words {
			if strings.HasPrefix(w, term) {
				best = 0
				break
			}
			if d := editDistance(term, w); d <= budget && (best < 0 || d < best) {
				best = d
			}
		}
		if best < 0 {
			return 0, false
		}
		total += best
	}
	return total, true
}

// editDistance is the optimal-string-alignment distance (Levenshtein plus
// adjacent transposition) between a and b.
func editDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev2 := make([]int, len(rb)+1)
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			if i > 1 && j > 1 && ra[i-1] == rb[j-2] && ra[i-2] == rb[j-1] {
				cur[j] = min(cur[j], prev2[j-2]+1)
			}
		}
		prev2, prev, cur = prev, cur, prev2
	}
	return prev[len(rb)]
}
