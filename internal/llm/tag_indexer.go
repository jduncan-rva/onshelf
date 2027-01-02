package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"

	"github.com/jduncan-rva/onshelf/internal/library"
)

const tagIndexSystemPrompt = `You index books for a personal library search and research engine.
Given a book's catalog metadata (title, authors, series, publication year, genres, and synopsis), return 5 to 10 concise, lowercase subject/index tags (1 to 3 words each) that improve findability and research.
Focus on concrete themes, subjects, settings, historical eras, tropes, and narrative style (for example: "haunted house", "cold war", "found family", "urban planning", "unreliable narrator").
Do not repeat the title, author name, series name, or broad genres already listed. Do not include spoilers beyond the synopsis.`

// processTagIndexing drains pending catalog tag indexing jobs in bounded batches.
// When an LLM provider is enabled, unindexed unlocked works auto-backfill once
// explicit pending jobs are drained; due failed jobs retry automatically.
func (e *Extractor) processTagIndexing(ctx context.Context) {
	for pass := 0; pass < extractionPasses && ctx.Err() == nil; pass++ {
		if !e.processTagPass(ctx) {
			return
		}
	}
}

func (e *Extractor) processTagPass(ctx context.Context) bool {
	client, failure, err := e.client(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("tag indexer: load llm settings: %v", err)
		}
		return false
	}
	if client == nil && failure == library.ExtractionDisabledError {
		return false
	}
	jobs, err := e.lib.ListPendingWorkTagIndexing(ctx, extractionBatch, client != nil)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("tag indexer: list pending: %v", err)
		}
		return false
	}
	return len(jobs) != 0 && e.processTagBatch(ctx, client, failure, jobs)
}

func (e *Extractor) processTagBatch(ctx context.Context, client *Client, failure string, jobs []library.WorkIndexJob) bool {
	for _, job := range jobs {
		if ctx.Err() != nil {
			return false
		}
		if client == nil {
			if !e.recordTagIndex(ctx, job, nil, failure) {
				return false
			}
			continue
		}
		tags, msg := indexTags(ctx, client, job)
		if !e.recordTagIndex(ctx, job, tags, msg) {
			return false
		}
	}
	return true
}

// recordTagIndex persists an outcome and reports whether draining may continue.
// Cancellation is never recorded as a failure.
func (e *Extractor) recordTagIndex(ctx context.Context, job library.WorkIndexJob, tags []string, failure string) bool {
	if ctx.Err() != nil {
		return false
	}
	dbCtx, cancel := context.WithTimeout(ctx, extractionDBTime)
	defer cancel()
	var err error
	if failure != "" {
		err = e.lib.FailWorkIndexTags(dbCtx, job, failure)
	} else {
		_, err = e.lib.ApplyWorkIndexTags(dbCtx, job, tags)
	}
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("tag indexer: record %s: %v", job.WorkID, err)
		}
		return false
	}
	return true
}

func indexTags(ctx context.Context, client *Client, job library.WorkIndexJob) ([]string, string) {
	payload, err := json.Marshal(job.Prompt())
	if err != nil {
		return nil, "encode tag indexing prompt failed"
	}
	res, err := client.Complete(ctx, Request{
		System:     tagIndexSystemPrompt,
		User:       string(payload),
		SchemaName: "work_index_tags",
		Schema:     workIndexTagsSchema(),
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
	var out struct {
		Tags []string `json:"tags"`
	}
	if err := dec.Decode(&out); err != nil {
		return nil, "model returned tags that do not match the schema"
	}
	clean := library.NormalizeIndexTags(out.Tags)
	if len(clean) == 0 {
		return nil, "model returned no valid index tags"
	}
	return clean, ""
}

func workIndexTagsSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"tags": map[string]any{
				"type":     "array",
				"maxItems": 12,
				"items":    map[string]any{"type": "string"},
			},
		},
		"required":             []string{"tags"},
		"additionalProperties": false,
	}
}
