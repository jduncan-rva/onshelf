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
	// queryEmbeddingTimeout bounds interactive searches; on expiry search degrades to lexical.
	queryEmbeddingTimeout = 8 * time.Second
	queryCacheSize        = 256
)

// QueryEmbedder embeds search queries with the household embedding settings,
// caching recent vectors by family, embedding space (normalized base URL and
// model) and normalized query so paging and filter changes never re-embed. It
// implements library.QueryEmbedder.
type QueryEmbedder struct {
	settings *EmbeddingStore
	familyID string
	cache    *QueryEmbedCache
}

// QueryEmbedCache holds bounded query vectors independent of request-scoped stores.
type QueryEmbedCache struct {
	mu    sync.Mutex
	order *list.List // most recent first; values are *cachedQuery
	byKey map[string]*list.Element
}

type cachedQuery struct {
	key    string
	vector []float32
}

// NewQueryEmbedCache creates a bounded LRU cache suitable for sharing across requests.
func NewQueryEmbedCache() *QueryEmbedCache {
	return &QueryEmbedCache{order: list.New(), byKey: map[string]*list.Element{}}
}

// NewQueryEmbedder builds a QueryEmbedder with its own local cache.
func NewQueryEmbedder(settings *EmbeddingStore) *QueryEmbedder {
	return NewCachedQueryEmbedder(settings, "", NewQueryEmbedCache())
}

// NewCachedQueryEmbedder binds current settings and family ID to a shared vector cache.
func NewCachedQueryEmbedder(settings *EmbeddingStore, familyID string, cache *QueryEmbedCache) *QueryEmbedder {
	return &QueryEmbedder{settings: settings, familyID: familyID, cache: cache}
}

// EmbedQuery returns library.ErrSemanticSearchOff while embeddings are disabled
// or unconfigured. Other failures carry only redacted, human-readable text.
func (q *QueryEmbedder) EmbedQuery(ctx context.Context, query string) (string, []float32, error) {
	cfg, err := q.settings.Config(ctx)
	if errors.Is(err, ErrEmbeddingDecrypt) {
		return "", nil, err
	}
	if err != nil {
		return "", nil, errors.New("embedding settings could not be loaded")
	}
	if !cfg.Enabled || cfg.BaseURL == "" || cfg.ModelID == "" {
		return "", nil, library.ErrSemanticSearchOff
	}
	spaceID := EmbeddingSpaceID(cfg.BaseURL, cfg.ModelID)
	key := queryEmbedCacheKey(q.familyID, spaceID, query)
	if v, ok := q.cache.get(key); ok {
		return spaceID, v, nil
	}
	ectx, cancel := context.WithTimeout(ctx, queryEmbeddingTimeout)
	defer cancel()
	v, err := NewEmbeddingClient(cfg).EmbedQuery(ectx, query)
	switch {
	case err == nil:
		q.cache.put(key, v)
		return spaceID, v, nil
	case ctx.Err() != nil:
		return "", nil, ctx.Err()
	case errors.Is(err, context.DeadlineExceeded):
		return "", nil, newError(KindUnreachable, "embedding server timed out after %s", queryEmbeddingTimeout)
	}
	if _, ok := errors.AsType[*Error](err); ok {
		return "", nil, err
	}
	return "", nil, errors.New("embedding request failed")
}

// queryEmbedCacheKey hashes family ID, embedding space, and normalized query
// with length prefixes so delimiters cannot collide.
func queryEmbedCacheKey(familyID, spaceID, query string) string {
	h := sha256.New()
	field := func(s string) {
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(s)))
		h.Write(size[:])
		h.Write([]byte(s))
	}
	field(familyID)
	field(spaceID)
	field(strings.ToLower(strings.Join(strings.Fields(query), " ")))
	return hex.EncodeToString(h.Sum(nil))
}

func (q *QueryEmbedCache) get(key string) ([]float32, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	el, ok := q.byKey[key]
	if !ok {
		return nil, false
	}
	q.order.MoveToFront(el)
	return el.Value.(*cachedQuery).vector, true
}

func (q *QueryEmbedCache) put(key string, v []float32) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if el, ok := q.byKey[key]; ok {
		q.order.MoveToFront(el)
		el.Value.(*cachedQuery).vector = v
		return
	}
	q.byKey[key] = q.order.PushFront(&cachedQuery{key: key, vector: v})
	if q.order.Len() > queryCacheSize {
		oldest := q.order.Back()
		q.order.Remove(oldest)
		delete(q.byKey, oldest.Value.(*cachedQuery).key)
	}
}
