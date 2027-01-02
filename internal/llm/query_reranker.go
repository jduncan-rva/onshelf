package llm

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/binary"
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
// implements library.Reranker and library.RerankAvailability.
type QueryReranker struct {
	settings *RerankerStore
	familyID string
	cache    *RerankCache
	timeout  time.Duration
}

// RerankCache holds bounded scores independent of request-scoped stores.
type RerankCache struct {
	now   func() time.Time
	mu    sync.Mutex
	order *list.List // most recent first; values are *cachedScores
	byKey map[string]*list.Element
}

type cachedScores struct {
	key     string
	scores  []float64
	expires time.Time
}

// NewRerankCache creates a bounded cache suitable for sharing across requests.
func NewRerankCache() *RerankCache {
	return &RerankCache{now: time.Now, order: list.New(), byKey: map[string]*list.Element{}}
}

// NewCachedQueryReranker binds current settings to a shared score cache.
func NewCachedQueryReranker(settings *RerankerStore, familyID string, cache *RerankCache) *QueryReranker {
	return &QueryReranker{settings: settings, familyID: familyID, cache: cache, timeout: queryRerankTimeout}
}

// CheckRerank reports library.ErrRerankOff while the reranker is disabled or
// unconfigured, caller-context errors as-is, and redacted settings errors
// otherwise. It lets SearchWorks skip ranking and passage loading when off.
func (q *QueryReranker) CheckRerank(ctx context.Context) error {
	_, err := q.config(ctx)
	return err
}

func (q *QueryReranker) config(ctx context.Context) (RerankerConfig, error) {
	cfg, err := q.settings.Config(ctx)
	switch {
	case ctx.Err() != nil:
		return RerankerConfig{}, ctx.Err()
	case errors.Is(err, ErrRerankerDecrypt):
		return RerankerConfig{}, err
	case err != nil:
		return RerankerConfig{}, errors.New("reranker settings could not be loaded")
	}
	if !cfg.Enabled || cfg.BaseURL == "" || cfg.ModelID == "" {
		return RerankerConfig{}, library.ErrRerankOff
	}
	return cfg, nil
}

// Rerank returns library.ErrRerankOff while the reranker is disabled or
// unconfigured. Other failures carry only redacted, human-readable text.
func (q *QueryReranker) Rerank(ctx context.Context, query string, cands []library.RerankCandidate) ([]float64, error) {
	cfg, err := q.config(ctx)
	if err != nil {
		return nil, err
	}
	key := rerankCacheKey(q.familyID, cfg, query, cands)
	if scores, ok := q.cache.get(key); ok {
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
		q.cache.put(key, scores)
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

// rerankCacheKey hashes the family, effective settings and ordered candidates.
// Settings storage already normalizes BaseURL, so it is used as-is.
func rerankCacheKey(familyID string, cfg RerankerConfig, query string, cands []library.RerankCandidate) string {
	h := sha256.New()
	field := func(s string) {
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(s)))
		h.Write(size[:])
		h.Write([]byte(s))
	}
	field(familyID)
	field(cfg.BaseURL)
	field(cfg.ModelID)
	field(cfg.apiKey)
	field(strings.ToLower(strings.Join(strings.Fields(query), " ")))
	for _, c := range cands {
		field(c.WorkID)
		field(c.Text)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (q *RerankCache) get(key string) ([]float64, bool) {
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

func (q *RerankCache) put(key string, scores []float64) {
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
