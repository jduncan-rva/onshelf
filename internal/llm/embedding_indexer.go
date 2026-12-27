package llm

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/jduncan-rva/onshelf/internal/library"
)

const (
	embeddingBatch    = 16
	embeddingPasses   = 64 // batches per wake; the ticker resumes any remainder
	embeddingInterval = 5 * time.Minute
	embeddingDBTime   = 10 * time.Second
)

// EmbeddingIndexer is the background catalog embedding worker. It wakes at
// startup, on Notify (settings save, backfill, enrichment and index-tag
// commits), and periodically; it embeds only catalog text for works whose
// content hash or embedding space changed, and stops a wake on the first failed batch so
// an unavailable provider is not hammered (failed works back off per work).
type EmbeddingIndexer struct {
	lib      *library.Store
	settings *EmbeddingStore
	wake     chan struct{}
	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	interval time.Duration
}

func NewEmbeddingIndexer(lib *library.Store, settings *EmbeddingStore) *EmbeddingIndexer {
	ctx, cancel := context.WithCancel(context.Background())
	return &EmbeddingIndexer{lib: lib, settings: settings, wake: make(chan struct{}, 1), ctx: ctx, cancel: cancel, interval: embeddingInterval}
}

func (x *EmbeddingIndexer) Start() {
	x.wg.Add(1)
	go x.loop()
}

func (x *EmbeddingIndexer) Stop() {
	x.cancel()
	x.wg.Wait()
}

// Notify wakes the worker without blocking; it is safe on a nil indexer.
func (x *EmbeddingIndexer) Notify() {
	if x == nil {
		return
	}
	select {
	case x.wake <- struct{}{}:
	default:
	}
}

func (x *EmbeddingIndexer) loop() {
	defer x.wg.Done()
	ticker := time.NewTicker(x.interval)
	defer ticker.Stop()
	x.ProcessPending()
	for {
		select {
		case <-x.ctx.Done():
			return
		case <-x.wake:
			x.ProcessPending()
		case <-ticker.C:
			x.ProcessPending()
		}
	}
}

// ProcessPending embeds due works in bounded batches until none remain, a
// batch fails, the pass cap is reached, or the worker stops. It does nothing
// while embeddings are disabled or unconfigured.
func (x *EmbeddingIndexer) ProcessPending() {
	x.RunOnce(x.ctx)
}

// RunOnce embeds due works synchronously until drained, canceled, or a batch fails.
func (x *EmbeddingIndexer) RunOnce(ctx context.Context) {
	client := x.enabledClient(ctx)
	if client == nil {
		return
	}
	spaceID := client.SpaceID()
	var after library.EmbeddingCursor
	for pass := 0; pass < embeddingPasses && ctx.Err() == nil; pass++ {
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

// enabledClient returns the configured client, or nil while embeddings are
// disabled, unconfigured, or settings cannot be loaded.
func (x *EmbeddingIndexer) enabledClient(ctx context.Context) *EmbeddingClient {
	cfg, err := x.settings.Config(ctx)
	if err != nil {
		x.logf(ctx, "load settings: %v", err)
		return nil
	}
	if !cfg.Enabled || cfg.BaseURL == "" || cfg.ModelID == "" {
		return nil
	}
	return NewEmbeddingClient(cfg)
}

// logf logs unless the worker is shutting down.
func (x *EmbeddingIndexer) logf(ctx context.Context, format string, args ...any) {
	if ctx.Err() == nil {
		log.Printf("embedding indexer: "+format, args...)
	}
}

// embedBatch embeds and records one batch. When the provider rejects the input
// of a multi-work batch it bisects, so only individually rejected works are
// recorded as failed. It returns how many works were saved and whether draining
// may continue (false on provider-wide failure, cancellation, or store error).
func (x *EmbeddingIndexer) embedBatch(ctx context.Context, client *EmbeddingClient, jobs []library.EmbeddingJob) (int, bool) {
	texts := make([]string, len(jobs))
	for i, j := range jobs {
		texts[i] = j.Text
	}
	vecs, err := client.Embed(ctx, texts)
	if ctx.Err() != nil {
		return 0, false // shutdown is never recorded as a failure
	}
	dbCtx, cancel := context.WithTimeout(ctx, embeddingDBTime)
	defer cancel()
	if err == nil {
		if err := x.lib.SaveWorkEmbeddings(dbCtx, client.SpaceID(), jobs, vecs); err != nil {
			x.logf(ctx, "save: %v", err)
			return 0, false
		}
		return len(jobs), true
	}
	e, _ := errors.AsType[*Error](err)
	rejected := e != nil && e.InputRejected
	if rejected && len(jobs) > 1 {
		mid := len(jobs) / 2
		n, ok := x.embedBatch(ctx, client, jobs[:mid])
		if !ok {
			return n, false
		}
		m, ok := x.embedBatch(ctx, client, jobs[mid:])
		return n + m, ok
	}
	msg := "embedding request failed"
	if e != nil {
		msg = e.Message
	}
	if ferr := x.lib.FailWorkEmbeddings(dbCtx, client.SpaceID(), jobs, msg); ferr != nil {
		x.logf(ctx, "record failure: %v", ferr)
		return 0, false
	}
	x.logf(ctx, "%d works failed: %s", len(jobs), msg)
	return 0, rejected
}
