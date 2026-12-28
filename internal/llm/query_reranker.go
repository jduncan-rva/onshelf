package llm

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/jduncan-rva/onshelf/internal/library"
)

const (
	// queryRerankTimeout bounds interactive searches; on expiry search keeps its pre-rerank order.
	queryRerankTimeout = 5 * time.Second
	rerankCacheTTL     = 5 * time.Minute
	rerankCacheSize    = 128
)

// QueryReranker reranks search candidates with the household reranker
// settings, caching scores briefly by model, normalized query, and the ordered
// candidates (ids and passage text) so paging never re-calls the provider. It
// implements library.Reranker.
type QueryReranker struct {
	settings *RerankerStore
	timeout  time.Duration
	now      func() time.Time
	mu       sync.Mutex
	order    *list.List // most recent first; values are *cachedScores
	byKey    map[string]*list.Element
}

type cachedScores struct {
	key     string
	scores  []float64
	expires time.Time
}

func NewQueryReranker(settings *RerankerStore) *QueryReranker {
	return &QueryReranker{settings: settings, timeout: queryRerankTimeout, now: time.Now, order: list.New(), byKey: map[string]*list.Element{}}
}

// Rerank returns library.ErrRerankOff while the reranker is disabled or
// unconfigured. Other failures carry only redacted, human-readable text.
func (q *QueryReranker) Rerank(ctx context.Context, query string, cands []library.RerankCandidate) ([]float64, error) {
	cfg, err := q.settings.Config(ctx)
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.Is(err, ErrRerankerDecrypt):
		return nil, err
	case err != nil:
		return nil, errors.New("reranker settings could not be loaded")
	}
	if !cfg.Enabled || cfg.BaseURL == "" || cfg.ModelID == "" {
		return nil, library.ErrRerankOff
	}
	key := rerankCacheKey(cfg.BaseURL, cfg.ModelID, query, cands)
	if scores, ok := q.get(key); ok {
		return scores, nil
	}
	docs := make([]string, len(cands))
	for i, c := range cands {
		docs[i] = c.Text
	}
	rctx, cancel := context.WithTimeout(ctx, q.timeout)
	defer cancel()
	scores, err := NewRerankClient(cfg).Rerank(rctx, query, docs)
	switch {
	case err == nil:
		q.put(key, scores)
		return scores, nil
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.Is(err, context.DeadlineExceeded):
		return nil, newError(KindUnreachable, "reranker server timed out after %s", q.timeout)
	}
	if _, ok := errors.AsType[*Error](err); ok {
		return nil, err
	}
	return nil, errors.New("reranker request failed")
}

// rerankCacheKey hashes the endpoint, model, normalized query, and ordered
// candidates. Settings storage already normalizes BaseURL, so it is used as-is.
func rerankCacheKey(baseURL, modelID, query string, cands []library.RerankCandidate) string {
	h := sha256.New()
	field := func(s string) {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	field(baseURL)
	field(modelID)
	field(strings.ToLower(strings.Join(strings.Fields(query), " ")))
	for _, c := range cands {
		field(c.WorkID)
		field(c.Text)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (q *QueryReranker) get(key string) ([]float64, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	el, ok := q.byKey[key]
	if !ok {
		return nil, false
	}
	c := el.Value.(*cachedScores)
	if !q.now().Before(c.expires) {
		q.order.Remove(el)
		delete(q.byKey, key)
		return nil, false
	}
	q.order.MoveToFront(el)
	return c.scores, true
}

func (q *QueryReranker) put(key string, scores []float64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if el, ok := q.byKey[key]; ok {
		q.order.Remove(el)
	}
	q.byKey[key] = q.order.PushFront(&cachedScores{key: key, scores: scores, expires: q.now().Add(rerankCacheTTL)})
	if q.order.Len() > rerankCacheSize {
		oldest := q.order.Back()
		q.order.Remove(oldest)
		delete(q.byKey, oldest.Value.(*cachedScores).key)
	}
}
