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
	SearchModeLexical  = "lexical"  // FTS5 only: empty/ISBN/ASIN query or embeddings off
	SearchModeHybrid   = "hybrid"   // FTS5 fused with semantic similarity
	SearchModeDegraded = "degraded" // the embedding or rerank provider failed; see SearchWarning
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
	Reranked      bool          `json:"reranked"`
}

func (r *SearchResult) degrade(warning string) {
	r.SearchMode = SearchModeDegraded
	r.SearchWarning = strings.TrimSpace(r.SearchWarning + " " + warning)
}

// SearchWorks lists works for userID. A free-text query with an embedder
// configured fuses FTS5 matches with cosine similarity over the eligible
// works' vectors, after visibility and every structured filter are applied, so
// total and pagination cover the fused set. A relevance-sorted free-text query
// with a reranker configured then rescores the top of that order. Empty, ISBN,
// and ASIN queries never call either provider.
func (s *Store) SearchWorks(ctx context.Context, userID string, f ListFilter, p SearchProviders) (SearchResult, error) {
	if f.Limit <= 0 {
		f.Limit = 200
	}
	f.Limit = min(f.Limit, 500)
	return s.searchWorks(ctx, userID, f, p)
}

func (s *Store) searchWorks(ctx context.Context, userID string, f ListFilter, p SearchProviders) (SearchResult, error) {
	f, err := normalizeListFilter(f)
	if err != nil {
		return SearchResult{}, err
	}
	m := newSearchMatch(userID, f.Query)
	f.Sort = effectiveSort(f, m)
	res := SearchResult{SearchMode: SearchModeLexical}
	var ranked []string // pre-rerank id order, when known
	if m.text != "" && p.Embedder != nil {
		var warning string
		if ranked, warning, err = s.hybridMatch(ctx, userID, f, m, p.Embedder); err != nil {
			return SearchResult{}, err
		}
		if ranked != nil {
			res.SearchMode = SearchModeHybrid
		} else if warning != "" {
			res.degrade(warning)
		}
	}
	if m.text != "" && f.Sort == "relevance" && p.Reranker != nil {
		if ranked, err = s.rerankStage(ctx, userID, f, m, ranked, p.Reranker, &res); err != nil {
			return SearchResult{}, err
		}
	}
	if ranked == nil {
		res.Works, res.Total, err = s.lexicalWorks(ctx, userID, f, m)
		return res, err
	}
	res.Works, res.Total, err = s.queryWorks(ctx, userID, f, idListMatch(ranked))
	return res, err
}

// effectiveSort defaults to queue order for Up Next and relevance for text queries.
func effectiveSort(f ListFilter, m searchMatch) string {
	switch {
	case f.Sort != "":
		return f.Sort
	case f.ReadingState == "up_next":
		return "up_next"
	case m.text != "":
		return "relevance"
	}
	return ""
}

// rerankStage reranks the pre-rerank order (the fused list, else the lexical
// or typo-fallback ranking) and records the outcome on res. When rr implements
// RerankAvailability and reports ErrRerankOff, it returns ranked unchanged so
// lexical searches stay on the paginated lexical path. It returns nil when
// there is nothing to rank, leaving the plain lexical listing.
func (s *Store) rerankStage(ctx context.Context, userID string, f ListFilter, m searchMatch, ranked []string, rr Reranker, res *SearchResult) ([]string, error) {
	if probe, ok := rr.(RerankAvailability); ok {
		err := probe.CheckRerank(ctx)
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case errors.Is(err, ErrRerankOff):
			return ranked, nil
		case err != nil:
			res.degrade(rerankUnavailableWarning(err))
			return ranked, nil
		}
	}
	if ranked == nil {
		lexical, err := s.lexicalRanking(ctx, userID, f, m)
		if err != nil || len(lexical) == 0 {
			return nil, err
		}
		for _, w := range lexical {
			ranked = append(ranked, w.id)
		}
	}
	out, err := s.rerankIDs(ctx, m.text, ranked, rr)
	if err != nil {
		return nil, err
	}
	res.Reranked = out.reranked
	if out.warning != "" {
		res.degrade(out.warning)
	}
	return out.ids, nil
}

// hybridMatch returns the fused id order, or nil with a warning when the
// query cannot be embedded (nil and no warning when embeddings are off).
func (s *Store) hybridMatch(ctx context.Context, userID string, f ListFilter, m searchMatch, emb QueryEmbedder) ([]string, string, error) {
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
	return fuseRankings(m.text, lexical, semantic), "", nil
}

// rankedWork is one ranked hit; title is set only for lexical hits.
type rankedWork struct{ id, title string }

// semanticRanking scores every work passing visibility and all non-query
// filters that has a modelID vector, keeping the best hits above the floor.
func (s *Store) semanticRanking(ctx context.Context, userID string, f ListFilter, modelID string, q []float32) ([]rankedWork, error) {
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

// lexicalRanking returns every FTS5 match in relevance order through the
// shared strict-first typo fallback.
func (s *Store) lexicalRanking(ctx context.Context, userID string, f ListFilter, m searchMatch) ([]rankedWork, error) {
	ranked, _, err := withTypoFallback(ctx, s, userID, f, m, func(match searchMatch) ([]rankedWork, int, error) {
		items, err := s.rankedWorks(ctx, userID, f, match)
		return items, len(items), err
	})
	return ranked, err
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
