package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/jduncan-rva/onshelf/internal/library"
)

const (
	extractionBatch    = 5
	extractionPasses   = 20 // batches per wake; the ticker resumes any remainder
	extractionInterval = time.Minute
	extractionDBTime   = 5 * time.Second
)

const extractionSystemPrompt = `You turn one reader's private reflection on a book into a structured impression.
Use only what the reflection states or clearly implies; leave fields empty or null when it says nothing about them.
disposition is the reader's status (tbr, reading, read, dnf, none). rating (0.25-5 stars or null), format, and genres are context only.
summary: the reader's own takeaway in at most 140 characters, first person, no spoilers beyond the reflection.
moods: up to 3 moods the reader felt. pace: slow, medium, fast, or null.
worked and dragged: up to 3 facets each that the reader praised or criticized; never the same facet in both.
dnf_reason: only when disposition is dnf, otherwise null.
keep: reread, one_and_done, or unhaul only when the reader says so, otherwise null; never reread when disposition is dnf.`

// Extractor is the background impression-extraction worker. It wakes at
// startup, on Notify, and periodically, draining pending jobs in bounded batches.
type Extractor struct {
	lib      *library.Store
	settings *Store
	wake     chan struct{}
	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	interval time.Duration
	// OnTagsIndexed, when set before Start, is called after LLM index tags are
	// committed for a work; it must not block.
	OnTagsIndexed func()
}

func NewExtractor(lib *library.Store, settings *Store) *Extractor {
	ctx, cancel := context.WithCancel(context.Background())
	return &Extractor{lib: lib, settings: settings, wake: make(chan struct{}, 1), ctx: ctx, cancel: cancel, interval: extractionInterval}
}

func (e *Extractor) Start() {
	e.wg.Add(1)
	go e.loop()
}

func (e *Extractor) Stop() {
	e.cancel()
	e.wg.Wait()
}

// Notify wakes the worker without blocking; it is safe on a nil Extractor.
func (e *Extractor) Notify() {
	if e == nil {
		return
	}
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

func (e *Extractor) loop() {
	defer e.wg.Done()
	ticker := time.NewTicker(e.interval)
	defer ticker.Stop()
	e.ProcessPending()
	for {
		select {
		case <-e.ctx.Done():
			return
		case <-e.wake:
			e.ProcessPending()
		case <-ticker.C:
			e.ProcessPending()
		}
	}
}

// ProcessPending drains pending impression-extraction and catalog tag-indexing
// jobs in bounded batches until none remain, the pass cap is reached, or the worker stops.
func (e *Extractor) ProcessPending() {
	for pass := 0; pass < extractionPasses && e.ctx.Err() == nil; pass++ {
		jobs, err := e.lib.ListPendingExtractions(e.ctx, extractionBatch)
		if err != nil {
			if e.ctx.Err() == nil {
				log.Printf("impression extractor: list pending: %v", err)
			}
			break
		}
		if len(jobs) == 0 || !e.processBatch(jobs) {
			break
		}
	}
	e.processTagIndexing()
}

// processBatch handles one batch and reports whether draining should continue.
func (e *Extractor) processBatch(jobs []library.ExtractionJob) bool {
	client, failure, err := e.client()
	if err != nil {
		log.Printf("impression extractor: load llm settings: %v", err)
		return false
	}
	for _, job := range jobs {
		if e.ctx.Err() != nil {
			return false
		}
		if client == nil {
			e.record(job, nil, failure)
			continue
		}
		imp, msg := extract(e.ctx, client, job)
		e.record(job, imp, msg)
	}
	return true
}

// client returns a client for the saved settings, or the redacted failure to
// record on every job when extraction cannot run.
func (e *Extractor) client() (*Client, string, error) {
	cfg, err := e.settings.Config(e.ctx)
	switch {
	case errors.Is(err, ErrDecrypt):
		return nil, err.Error(), nil
	case err != nil:
		return nil, "", err
	case !cfg.Enabled:
		return nil, library.ExtractionDisabledError, nil
	}
	return NewClient(cfg), "", nil
}

// record persists an outcome even after a slow LLM call, but never records shutdown as a failure.
func (e *Extractor) record(job library.ExtractionJob, imp *library.Impression, failure string) {
	if e.ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(e.ctx, extractionDBTime)
	defer cancel()
	var err error
	if failure != "" {
		err = e.lib.FailExtraction(ctx, job, failure)
	} else {
		err = e.lib.ApplyExtraction(ctx, job, imp)
	}
	if err != nil && e.ctx.Err() == nil {
		log.Printf("impression extractor: record %s/%s: %v", job.UserID, job.WorkID, err)
	}
}

// extract returns the model's impression or a redacted failure message.
func extract(ctx context.Context, client *Client, job library.ExtractionJob) (*library.Impression, string) {
	payload, err := json.Marshal(job.Prompt())
	if err != nil {
		return nil, "encode extraction prompt failed"
	}
	res, err := client.Complete(ctx, Request{
		System:     extractionSystemPrompt,
		User:       string(payload),
		SchemaName: "impression",
		Schema:     impressionSchema(),
	})
	var llmErr *Error
	switch {
	case errors.As(err, &llmErr):
		return nil, llmErr.Message
	case err != nil:
		return nil, "llm request failed"
	}
	dec := json.NewDecoder(bytes.NewReader(res.Content))
	dec.DisallowUnknownFields()
	var imp library.Impression
	if err := dec.Decode(&imp); err != nil {
		return nil, "model returned an impression that does not match the schema"
	}
	return &imp, ""
}

func impressionSchema() map[string]any {
	list := func(values []string) map[string]any {
		return map[string]any{"type": "array", "maxItems": 3, "items": map[string]any{"type": "string", "enum": values}}
	}
	nullableEnum := func(values ...string) map[string]any {
		enum := make([]any, 0, len(values)+1)
		for _, v := range values {
			enum = append(enum, v)
		}
		return map[string]any{"type": []string{"string", "null"}, "enum": append(enum, nil)}
	}
	facets := library.ImpressionFacets()
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"summary":    map[string]any{"type": "string", "description": "at most 140 characters"},
			"moods":      list(library.ImpressionMoods()),
			"pace":       nullableEnum("slow", "medium", "fast"),
			"worked":     list(facets),
			"dragged":    list(facets),
			"dnf_reason": nullableEnum("wrong_time", "pacing", "writing", "characters", "narration", "lost_interest", "content"),
			"keep":       nullableEnum("reread", "one_and_done", "unhaul"),
		},
		"required":             []string{"summary", "moods", "pace", "worked", "dragged", "dnf_reason", "keep"},
		"additionalProperties": false,
	}
}
