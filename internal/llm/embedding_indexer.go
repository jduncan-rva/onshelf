package llm

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/jduncan-rva/onshelf/internal/library"
)

const (
	embeddingBatch  = 16
	embeddingPasses = 64 // batches per pass; the next pass resumes any remainder
	embeddingDBTime = 10 * time.Second
)

// EmbeddingIndexer embeds catalog text for works whose content hash or
// embedding space changed. It stops a pass on the first failed batch so an
// unavailable provider is not hammered (failed works back off per work).
type EmbeddingIndexer struct {
	lib      *library.Store
	settings *EmbeddingStore
}

func NewEmbeddingIndexer(lib *library.Store, settings *EmbeddingStore) *EmbeddingIndexer {
	return &EmbeddingIndexer{lib: lib, settings: settings}
}

// RunOnce embeds due works synchronously until drained, canceled, or a batch fails.
// It does nothing while embeddings are disabled or unconfigured, and stops if
// effective settings or provider authority change mid-pass.
func (x *EmbeddingIndexer) RunOnce(ctx context.Context) {
	cfg, ok := x.enabledConfig(ctx)
	if !ok {
		return
	}
	client := NewEmbeddingClient(cfg)
	spaceID := client.SpaceID()
	var after library.EmbeddingCursor
	for pass := 0; pass < embeddingPasses && ctx.Err() == nil; pass++ {
		if pass > 0 && !x.clientCurrent(ctx, client) {
			return
		}
		jobs, err := x.lib.ListWorkEmbeddingJobsAfter(ctx, spaceID, after, embeddingBatch)
		if err != nil {
			x.logf(ctx, "list pending: %v", err)
			return
		}
		if len(jobs) == 0 {
			return
		}
		if saved, ok := x.embedBatch(ctx, client, jobs); !ok || saved == 0 {
			return
		}
		after = jobs[len(jobs)-1].Cursor
	}
}

// enabledConfig loads the effective embedding settings (including provider
// authority) and reports whether embeddings are active.
func (x *EmbeddingIndexer) enabledConfig(ctx context.Context) (EmbeddingConfig, bool) {
	if ctx.Err() != nil {
		return EmbeddingConfig{}, false
	}
	dbCtx, cancel := context.WithTimeout(ctx, embeddingDBTime)
	defer cancel()
	cfg, err := x.settings.Config(dbCtx)
	if err != nil {
		x.logf(ctx, "load settings: %v", err)
		return EmbeddingConfig{}, false
	}
	if !cfg.Enabled || cfg.BaseURL == "" || cfg.ModelID == "" {
		return EmbeddingConfig{}, false
	}
	return cfg, true
}

// clientCurrent reports whether client still matches the current effective
// embedding settings (enabled, authority, space, and credential).
func (x *EmbeddingIndexer) clientCurrent(ctx context.Context, client *EmbeddingClient) bool {
	cfg, ok := x.enabledConfig(ctx)
	return ok && cfg == client.cfg
}

// logf logs unless ctx is done.
func (x *EmbeddingIndexer) logf(ctx context.Context, format string, args ...any) {
	if ctx.Err() == nil {
		log.Printf("embedding indexer: "+format, args...)
	}
}

// embedBatch embeds and records one batch. When the provider rejects the input
// of a multi-work batch it bisects, so only individually rejected works are
// recorded as failed. It returns how many works were saved and whether draining
// may continue (false on settings change, provider-wide failure, cancellation,
// or store error).
func (x *EmbeddingIndexer) embedBatch(ctx context.Context, client *EmbeddingClient, jobs []library.EmbeddingJob) (int, bool) {
	if !x.clientCurrent(ctx, client) {
		return 0, false
	}
	texts := make([]string, len(jobs))
	for i, j := range jobs {
		texts[i] = j.Text
	}
	vecs, err := client.Embed(ctx, texts)
	if ctx.Err() != nil {
		return 0, false // shutdown is never recorded as a failure
	}
	if err == nil {
		return x.saveBatch(ctx, client, jobs, vecs)
	}
	e, _ := errors.AsType[*Error](err)
	rejected := e != nil && e.InputRejected
	if rejected && len(jobs) > 1 {
		return x.bisectBatch(ctx, client, jobs)
	}
	return x.failBatch(ctx, client, jobs, e, rejected)
}

func (x *EmbeddingIndexer) saveBatch(ctx context.Context, client *EmbeddingClient, jobs []library.EmbeddingJob, vecs [][]float32) (int, bool) {
	if !x.clientCurrent(ctx, client) {
		return 0, false
	}
	dbCtx, cancel := context.WithTimeout(ctx, embeddingDBTime)
	defer cancel()
	if err := x.lib.SaveWorkEmbeddings(dbCtx, client.SpaceID(), jobs, vecs); err != nil {
		x.logf(ctx, "save: %v", err)
		return 0, false
	}
	return len(jobs), true
}

func (x *EmbeddingIndexer) bisectBatch(ctx context.Context, client *EmbeddingClient, jobs []library.EmbeddingJob) (int, bool) {
	mid := len(jobs) / 2
	n, ok := x.embedBatch(ctx, client, jobs[:mid])
	if !ok {
		return n, false
	}
	m, ok := x.embedBatch(ctx, client, jobs[mid:])
	return n + m, ok
}

func (x *EmbeddingIndexer) failBatch(ctx context.Context, client *EmbeddingClient, jobs []library.EmbeddingJob, e *Error, rejected bool) (int, bool) {
	if !x.clientCurrent(ctx, client) {
		return 0, false
	}
	msg := "embedding request failed"
	if e != nil {
		msg = e.Message
	}
	dbCtx, cancel := context.WithTimeout(ctx, embeddingDBTime)
	defer cancel()
	if err := x.lib.FailWorkEmbeddings(dbCtx, client.SpaceID(), jobs, msg); err != nil {
		x.logf(ctx, "record failure: %v", err)
		return 0, false
	}
	x.logf(ctx, "%d works failed: %s", len(jobs), msg)
	return 0, rejected
}
