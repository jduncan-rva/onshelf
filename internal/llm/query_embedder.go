package llm

import (
	"container/list"
	"context"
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
// caching recent vectors by embedding space (normalized base URL and model) and
// normalized query so paging and filter changes never re-embed. It implements
// library.QueryEmbedder.
type QueryEmbedder struct {
	settings *EmbeddingStore
	mu       sync.Mutex
	order    *list.List // most recent first; values are *cachedQuery
	byKey    map[string]*list.Element
}

type cachedQuery struct {
	key    string
	vector []float32
}

func NewQueryEmbedder(settings *EmbeddingStore) *QueryEmbedder {
	return &QueryEmbedder{settings: settings, order: list.New(), byKey: map[string]*list.Element{}}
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
	key := spaceID + "\x00" + strings.ToLower(strings.Join(strings.Fields(query), " "))
	if v, ok := q.get(key); ok {
		return spaceID, v, nil
	}
	ectx, cancel := context.WithTimeout(ctx, queryEmbeddingTimeout)
	defer cancel()
	v, err := NewEmbeddingClient(cfg).EmbedQuery(ectx, query)
	switch {
	case err == nil:
		q.put(key, v)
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

func (q *QueryEmbedder) get(key string) ([]float32, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	el, ok := q.byKey[key]
	if !ok {
		return nil, false
	}
	q.order.MoveToFront(el)
	return el.Value.(*cachedQuery).vector, true
}

func (q *QueryEmbedder) put(key string, v []float32) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if el, ok := q.byKey[key]; ok {
		q.order.MoveToFront(el)
		return
	}
	q.byKey[key] = q.order.PushFront(&cachedQuery{key: key, vector: v})
	if q.order.Len() > queryCacheSize {
		oldest := q.order.Back()
		q.order.Remove(oldest)
		delete(q.byKey, oldest.Value.(*cachedQuery).key)
	}
}
