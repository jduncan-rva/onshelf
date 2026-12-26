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
	cfg, err := x.settings.Config(x.ctx)
	if err != nil {
		if x.ctx.Err() == nil {
			log.Printf("embedding indexer: load settings: %v", err)
		}
		return
	}
	if !cfg.Enabled || cfg.BaseURL == "" || cfg.ModelID == "" {
		return
	}
	client := NewEmbeddingClient(cfg)
	spaceID := client.SpaceID()
	for pass := 0; pass < embeddingPasses && x.ctx.Err() == nil; pass++ {
		jobs, err := x.lib.ListWorkEmbeddingJobs(x.ctx, spaceID, embeddingBatch)
		if err != nil {
			if x.ctx.Err() == nil {
				log.Printf("embedding indexer: list pending: %v", err)
			}
			return
		}
		if len(jobs) == 0 || !x.embedBatch(client, jobs) {
			return
		}
	}
}

// embedBatch embeds and records one batch, reporting whether draining should continue.
func (x *EmbeddingIndexer) embedBatch(client *EmbeddingClient, jobs []library.EmbeddingJob) bool {
	texts := make([]string, len(jobs))
	for i, j := range jobs {
		texts[i] = j.Text
	}
	vecs, err := client.Embed(x.ctx, texts)
	if x.ctx.Err() != nil {
		return false // shutdown is never recorded as a failure
	}
	ctx, cancel := context.WithTimeout(x.ctx, embeddingDBTime)
	defer cancel()
	if err != nil {
		msg := "embedding request failed"
		if e, ok := errors.AsType[*Error](err); ok {
			msg = e.Message
		}
		if ferr := x.lib.FailWorkEmbeddings(ctx, client.SpaceID(), jobs, msg); ferr != nil {
			log.Printf("embedding indexer: record failure: %v", ferr)
		}
		log.Printf("embedding indexer: %d works failed: %s", len(jobs), msg)
		return false
	}
	if err := x.lib.SaveWorkEmbeddings(ctx, client.SpaceID(), jobs, vecs); err != nil {
		log.Printf("embedding indexer: save: %v", err)
		return false
	}
	return true
}
