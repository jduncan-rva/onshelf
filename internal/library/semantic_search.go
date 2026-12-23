package library

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
)

// Search modes reported with every SearchWorks result.
const (
	SearchModeLexical  = "lexical"  // FTS5 only: empty/ISBN query or embeddings off
	SearchModeHybrid   = "hybrid"   // FTS5 fused with semantic similarity
	SearchModeDegraded = "degraded" // embeddings enabled but the query could not be embedded
)

const (
	// semanticFloor is the minimum cosine similarity for a semantic-only hit.
	semanticFloor = 0.35
	// maxSemanticHits caps semantic-only candidates so a vague query never returns the whole library.
	maxSemanticHits = 50
	// rrfK is the reciprocal rank fusion constant.
	rrfK = 60
)

// ErrSemanticSearchOff reports that embeddings are disabled or unconfigured;
// search is then plain lexical with no warning.
var ErrSemanticSearchOff = errors.New("semantic search is not configured")

// QueryEmbedder embeds free-text search queries. Errors other than
// ErrSemanticSearchOff degrade search to lexical, and their text is shown to
// the caller, so it must be redacted and human-readable.
type QueryEmbedder interface {
	EmbedQuery(ctx context.Context, query string) (modelID string, vector []float32, err error)
}

// SearchResult is one page of a works listing with how its query was matched.
type SearchResult struct {
	Works         []WorkSummary `json:"works"`
	Total         int           `json:"total"`
	SearchMode    string        `json:"search_mode"`
	SearchWarning string        `json:"search_warning,omitempty"`
}

// SearchWorks lists works for userID. A free-text query with emb configured
// fuses FTS5 matches with cosine similarity over the eligible works' vectors,
// after visibility and every structured filter are applied, so total and
// pagination cover the fused set. Empty and ISBN queries never embed.
func (s *Store) SearchWorks(ctx context.Context, userID string, f ListFilter, emb QueryEmbedder) (SearchResult, error) {
	if f.Limit <= 0 {
		f.Limit = 200
	}
	f.Limit = min(f.Limit, 500)
	return s.searchWorks(ctx, userID, f, emb)
}

func (s *Store) searchWorks(ctx context.Context, userID string, f ListFilter, emb QueryEmbedder) (SearchResult, error) {
	f, err := normalizeListFilter(f)
	if err != nil {
		return SearchResult{}, err
	}
	m := newSearchMatch(userID, f.Query)
	if f.Sort == "" {
		switch {
		case f.ReadingState == "up_next":
			f.Sort = "up_next"
		case m.text != "":
			f.Sort = "relevance"
		}
	}
	res := SearchResult{SearchMode: SearchModeLexical}
	if m.text != "" && emb != nil {
		fused, warning, err := s.hybridMatch(ctx, userID, f, m, emb)
		switch {
		case err != nil:
			return SearchResult{}, err
		case fused != nil:
			res.SearchMode = SearchModeHybrid
			res.Works, res.Total, err = s.queryWorks(ctx, userID, f, *fused)
			return res, err
		case warning != "":
			res.SearchMode, res.SearchWarning = SearchModeDegraded, warning
		}
	}
	res.Works, res.Total, err = s.lexicalWorks(ctx, userID, f, m)
	return res, err
}

// hybridMatch returns the fused id-list match, or nil with a warning when the
// query cannot be embedded (nil and no warning when embeddings are off).
func (s *Store) hybridMatch(ctx context.Context, userID string, f ListFilter, m searchMatch, emb QueryEmbedder) (*searchMatch, string, error) {
	modelID, qv, err := emb.EmbedQuery(ctx, m.text)
	if errors.Is(err, ErrSemanticSearchOff) {
		return nil, "", nil
	}
	if ctx.Err() != nil {
		return nil, "", ctx.Err()
	}
	if err == nil {
		qv, err = NormalizeEmbedding(qv)
	}
	var semantic []rankedWork
	if err == nil {
		semantic, err = s.semanticRanking(ctx, userID, f, modelID, qv)
		if err != nil && !errors.Is(err, ErrInvalidEmbedding) {
			return nil, "", err
		}
	}
	if err != nil {
		log.Printf("search: semantic search degraded to keyword matching: %v", err)
		return nil, fmt.Sprintf("Semantic search is unavailable (%v); showing keyword matches only.", err), nil
	}
	lexical, err := s.lexicalRanking(ctx, userID, f, m)
	if err != nil {
		return nil, "", err
	}
	match, err := idListMatch(m.text, fuseRankings(m.text, lexical, semantic))
	return &match, "", err
}

// rankedWork is one ranked hit; title is set only for lexical hits.
type rankedWork struct{ id, title string }

// semanticRanking scores every work passing visibility and all non-query
// filters that has a modelID vector, keeping the best hits above the floor.
func (s *Store) semanticRanking(ctx context.Context, userID string, f ListFilter, modelID string, q []float32) ([]rankedWork, error) {
	f.Query = ""
	whereSQL, args := listWorksWhere(userID, f, searchMatch{})
	var eligible []string
	err := s.eachRow(ctx, `SELECT w.id FROM works w WHERE `+whereSQL, args, func(r *sql.Rows) error {
		var id string
		if err := r.Scan(&id); err != nil {
			return err
		}
		eligible = append(eligible, id)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("semantic search: %w", err)
	}
	vectors, err := s.WorkEmbeddings(ctx, modelID, eligible)
	if err != nil {
		return nil, err
	}
	type hit struct {
		id  string
		sim float64
	}
	var hits []hit
	for id, v := range vectors {
		if len(v) != len(q) {
			return nil, fmt.Errorf("%w: query vector has %d dimensions but the catalog index has %d", ErrInvalidEmbedding, len(q), len(v))
		}
		h := hit{id: id}
		for i, x := range v {
			h.sim += float64(x) * float64(q[i])
		}
		if h.sim >= semanticFloor {
			hits = append(hits, h)
		}
	}
	slices.SortFunc(hits, func(a, b hit) int {
		return cmp.Or(cmp.Compare(b.sim, a.sim), strings.Compare(a.id, b.id))
	})
	out := make([]rankedWork, 0, min(len(hits), maxSemanticHits))
	for _, h := range hits[:min(len(hits), maxSemanticHits)] {
		out = append(out, rankedWork{id: h.id})
	}
	return out, nil
}

// lexicalRanking returns every FTS5 match in relevance order, or the typo
// fallback's matches when strict matching found none.
func (s *Store) lexicalRanking(ctx context.Context, userID string, f ListFilter, m searchMatch) ([]rankedWork, error) {
	ranked, err := s.rankedWorks(ctx, userID, f, m)
	if err != nil || len(ranked) > 0 {
		return ranked, err
	}
	fuzzy, err := s.typoMatch(ctx, userID, f, m.text)
	if err != nil || fuzzy == nil {
		return nil, err
	}
	return s.rankedWorks(ctx, userID, f, *fuzzy)
}

func (s *Store) rankedWorks(ctx context.Context, userID string, f ListFilter, m searchMatch) ([]rankedWork, error) {
	whereSQL, args := listWorksWhere(userID, f, m)
	orderSQL, orderArgs := listWorksOrder(userID, "relevance", m)
	var out []rankedWork
	err := s.eachRow(ctx, `SELECT w.id, w.title FROM works w `+m.join+` WHERE `+whereSQL+` ORDER BY `+orderSQL+`, w.id ASC`,
		append(append(append([]any{}, m.joinArgs...), args...), orderArgs...), func(r *sql.Rows) error {
			var w rankedWork
			if err := r.Scan(&w.id, &w.title); err != nil {
				return err
			}
			out = append(out, w)
			return nil
		})
	if err != nil {
		return nil, fmt.Errorf("rank lexical matches: %w", err)
	}
	return out, nil
}

// fuseRankings merges rankings by reciprocal rank fusion. Exact title matches
// stay first so precise lookups are never outranked by looser semantic hits.
func fuseRankings(q string, rankings ...[]rankedWork) []string {
	score := map[string]float64{}
	exact := map[string]bool{}
	for _, ranking := range rankings {
		for i, w := range ranking {
			score[w.id] += 1 / float64(rrfK+i+1)
			exact[w.id] = exact[w.id] || strings.EqualFold(strings.TrimSpace(w.title), q)
		}
	}
	ids := make([]string, 0, len(score))
	for id := range score {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b string) int {
		if exact[a] != exact[b] {
			if exact[a] {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(score[b], score[a]), strings.Compare(a, b))
	})
	return ids
}
