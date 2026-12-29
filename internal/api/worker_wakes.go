package api

import "context"

type workerWakeKey struct{}

// WithWorkerWake returns ctx carrying the family-scoped wake hook.
// Bound per request to a family ID, it must not retain the request lease or start a standalone worker.
func WithWorkerWake(ctx context.Context, fn func()) context.Context {
	return context.WithValue(ctx, workerWakeKey{}, fn)
}

// wake invokes the request-context wake hook; unbound requests are ignored.
func (s *Server) wake(ctx context.Context) {
	if fn, ok := ctx.Value(workerWakeKey{}).(func()); ok && fn != nil {
		fn()
	}
}
