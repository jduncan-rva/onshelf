package library

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
)

const (
	// rerankPoolSize bounds how many top pre-rerank results are rescored.
	rerankPoolSize = 40
	// maxRerankDescription keeps passages compact for cross-encoder context windows.
	maxRerankDescription = 1000
)

// ErrRerankOff reports that the reranker is disabled or unconfigured; search
// then keeps its pre-rerank order with no warning.
var ErrRerankOff = errors.New("reranking is not configured")

// RerankCandidate is one work's compact shared catalog passage.
type RerankCandidate struct {
	WorkID string
	Text   string
}

// Reranker scores candidates against a query, returning one relevance score
// per candidate in candidate order. ErrRerankOff is silent, caller-context
// errors propagate, and any other error degrades search; its text is shown to
// the caller, so it must be redacted and human-readable.
type Reranker interface {
	Rerank(ctx context.Context, query string, candidates []RerankCandidate) ([]float64, error)
}

// RerankAvailability is an optional Reranker extension that reports whether
// reranking is configured before SearchWorks materializes the full lexical
// ranking or loads candidate passages. Returning ErrRerankOff skips reranking
// silently; caller-context errors propagate; any other error degrades search.
type RerankAvailability interface {
	CheckRerank(ctx context.Context) error
}

// SearchProviders are SearchWorks' optional model stages; nil disables each.
type SearchProviders struct {
	Embedder QueryEmbedder
	Reranker Reranker
}

// rerankOutcome is the result of the rerank stage over a pre-rerank order.
type rerankOutcome struct {
	ids      []string
	reranked bool
	warning  string
}

// rerankIDs rescores the top rerankPoolSize ids by cross-encoder relevance.
// Exact-title pins stay first; ties and works beyond the pool keep their
// pre-rerank order, so the candidate set is unchanged.
func (s *Store) rerankIDs(ctx context.Context, q string, ids []string, rr Reranker) (rerankOutcome, error) {
	keep := rerankOutcome{ids: ids}
	pool := ids[:min(len(ids), rerankPoolSize)]
	pinned, cands, err := s.rerankCandidates(ctx, q, pool)
	if err != nil || len(cands) < 2 {
		return keep, err
	}
	scores, err := rr.Rerank(ctx, q, cands)
	if err == nil && len(scores) != len(cands) {
		err = fmt.Errorf("reranker returned %d scores for %d candidates", len(scores), len(cands))
	}
	switch {
	case errors.Is(err, ErrRerankOff):
		return keep, nil
	case ctx.Err() != nil:
		return rerankOutcome{}, ctx.Err()
	case err != nil:
		keep.warning = rerankUnavailableWarning(err)
		return keep, nil
	}
	order := make([]int, len(cands))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(scores[b], scores[a]) })
	out := make([]string, 0, len(ids))
	out = append(out, pinned...)
	for _, i := range order {
		out = append(out, cands[i].WorkID)
	}
	return rerankOutcome{ids: append(out, ids[len(pool):]...), reranked: true}, nil
}

func rerankUnavailableWarning(err error) string {
	log.Printf("search: reranking degraded to pre-rerank order: %v", err)
	return fmt.Sprintf("Reranking is unavailable (%v); showing results in their original order.", err)
}

// rerankCandidates loads pool's catalog passages in pool order, splitting off
// exact-title matches, which are pinned rather than rescored.
func (s *Store) rerankCandidates(ctx context.Context, q string, pool []string) ([]string, []RerankCandidate, error) {
	idsJSON, err := json.Marshal(pool)
	if err != nil {
		return nil, nil, err
	}
	var pinned []string
	var cands []RerankCandidate
	err = s.eachRow(ctx, `
		SELECT w.id, `+catalogTextColumns+`
		FROM json_each(?) j JOIN works w ON w.id = j.value
		ORDER BY j.key
	`, []any{string(idsJSON)}, func(r *sql.Rows) error {
		var id string
		var c catalogFields
		if err := r.Scan(append([]any{&id}, c.dest()...)...); err != nil {
			return err
		}
		if strings.EqualFold(strings.TrimSpace(c.title), q) {
			pinned = append(pinned, id)
		} else {
			cands = append(cands, RerankCandidate{WorkID: id, Text: c.text(maxRerankDescription)})
		}
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("load rerank passages: %w", err)
	}
	return pinned, cands, nil
}
