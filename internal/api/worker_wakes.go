package api

import (
	"context"
)

// WorkerKind names a background worker a request can wake.
type WorkerKind string

const (
	WorkerEnricher         WorkerKind = "enricher"
	WorkerExtractor        WorkerKind = "extractor"
	WorkerEmbeddingIndexer WorkerKind = "embedding_indexer"
)

// WorkerWakeFunc schedules a wake for kind. Bound per request to a family ID; it must not
// retain the request lease or start a standalone worker.
type WorkerWakeFunc func(WorkerKind)

type workerWakeKey struct{}

// WithWorkerWake returns ctx carrying the family-scoped wake hook.
func WithWorkerWake(ctx context.Context, fn WorkerWakeFunc) context.Context {
	return context.WithValue(ctx, workerWakeKey{}, fn)
}

// wake routes a wake through the request-context hook; unbound requests are ignored.
func (s *Server) wake(ctx context.Context, kind WorkerKind) {
	if fn, ok := ctx.Value(workerWakeKey{}).(WorkerWakeFunc); ok && fn != nil {
		fn(kind)
	}
}
