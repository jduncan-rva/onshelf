package metadata

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/jduncan-rva/onshelf/internal/library"
)

// Enricher runs a lightweight background loop enriching pending works.
type Enricher struct {
	store       *library.Store
	resolver    *Resolver
	wake        chan struct{}
	ctx         context.Context
	cancel      context.CancelFunc
	wg          sync.WaitGroup
	workTimeout time.Duration
	// OnCatalogEnriched, when set before Start, is called after a successful
	// enrichment commits so the tag indexer picks up refreshed catalog metadata.
	OnCatalogEnriched func()
}

func NewEnricher(store *library.Store, resolver *Resolver) *Enricher {
	ctx, cancel := context.WithCancel(context.Background())
	return &Enricher{
		ctx:         ctx,
		cancel:      cancel,
		workTimeout: 8 * time.Second,
		store:       store,
		resolver:    resolver,
		wake:        make(chan struct{}, 1),
	}
}

func (e *Enricher) Start() {
	if e.resolver == nil || !e.resolver.Enabled() {
		return
	}
	e.wg.Add(1)
	go e.loop()
}

func (e *Enricher) Stop() {
	e.cancel()
	e.wg.Wait()
}

func (e *Enricher) Notify() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

func (e *Enricher) loop() {
	defer e.wg.Done()
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	e.processOnce()
	for {
		select {
		case <-e.ctx.Done():
			return
		case <-e.wake:
			e.processOnce()
		case <-ticker.C:
			e.processOnce()
		}
	}
}

func (e *Enricher) processOnce() {
	ctx, cancel := context.WithTimeout(e.ctx, 30*time.Second)
	defer cancel()
	pending, err := e.store.ListPendingEnrichment(ctx, 10)
	if err != nil {
		log.Printf("enricher: list pending failed: %v", err)
		return
	}
	for _, p := range pending {
		if ctx.Err() != nil {
			return
		}
		e.enrichWork(ctx, p)
	}
	authors, err := e.store.ListPendingAuthorEnrichment(ctx, 10)
	if err != nil {
		log.Printf("enricher: list pending authors failed: %v", err)
		return
	}
	for _, a := range authors {
		if ctx.Err() != nil {
			return
		}
		e.enrichAuthor(ctx, a)
	}
}

func (e *Enricher) enrichAuthor(ctx context.Context, p library.PendingAuthor) {
	networkCtx, cancel := context.WithTimeout(ctx, e.workTimeout)
	cand, err := e.resolver.LookupAuthor(networkCtx, p.Name, p.OpenLibraryAuthorKey)
	lookupErr := ""
	if err != nil {
		lookupErr = err.Error()
	}
	photoFile := ""
	if !p.HasPhoto && cand != nil && cand.PhotoURL != "" {
		if f, err := e.resolver.DownloadCover(networkCtx, "author-"+p.ID, cand.PhotoURL); err == nil {
			photoFile = f
		}
	}
	if errors.Is(networkCtx.Err(), context.DeadlineExceeded) {
		lookupErr = "author enrichment network timeout"
	}
	cancel()

	dbCtx, dbCancel := context.WithTimeout(e.ctx, 5*time.Second)
	defer dbCancel()
	committed, applyErr := e.store.ApplyAuthorEnrichment(dbCtx, p, cand, photoFile, lookupErr)
	if applyErr != nil && e.ctx.Err() == nil {
		log.Printf("enricher: apply author failed for %s: %v", p.ID, applyErr)
	}
	if !committed && photoFile != "" {
		if err := os.Remove(filepath.Join(e.resolver.cfg.CoversDir, photoFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("enricher: remove uncommitted author photo for %s: %v", p.ID, err)
		}
	}
}

// enrichWork resolves one pending work and persists the outcome.
func (e *Enricher) enrichWork(ctx context.Context, p library.PendingWork) {
	networkCtx, cancel := context.WithTimeout(ctx, e.workTimeout)
	cand, lookupErr := e.lookupCandidate(networkCtx, p)
	coverFile := e.fetchCover(networkCtx, p, cand)
	if errors.Is(networkCtx.Err(), context.DeadlineExceeded) {
		lookupErr = "enrichment network timeout"
	}
	cancel()
	e.persistResult(p, cand, coverFile, lookupErr)
}

// Persist even when the network deadline expired, but never record shutdown as a failure.
func (e *Enricher) persistResult(p library.PendingWork, cand *library.CandidateBook, coverFile, lookupErr string) {
	dbCtx, cancel := context.WithTimeout(e.ctx, 5*time.Second)
	defer cancel()
	committed, err := e.store.ApplyEnrichment(dbCtx, p, cand, coverFile, lookupErr)
	if err != nil && e.ctx.Err() == nil {
		log.Printf("enricher: apply failed for %s: %v", p.ID, err)
	}
	if committed && lookupErr == "" && e.OnCatalogEnriched != nil {
		e.OnCatalogEnriched()
	}
	if !committed && coverFile != "" {
		if err := os.Remove(filepath.Join(e.resolver.cfg.CoversDir, coverFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("enricher: remove uncommitted cover for %s: %v", p.ID, err)
		}
	}
}

// lookupCandidate uses ISBN-13 then ISBN-10 when present (no title fallback), else title + primary author search.
func (e *Enricher) lookupCandidate(ctx context.Context, p library.PendingWork) (*library.CandidateBook, string) {
	isbn := p.ISBN13
	if isbn == "" {
		isbn = p.ISBN10
	}
	if isbn != "" {
		c, err := e.resolver.LookupISBN(ctx, isbn)
		if err != nil {
			return nil, err.Error()
		}
		return c, ""
	}
	if p.Title == "" {
		return nil, ""
	}
	q := p.Title
	if p.PrimaryAuthor != "" {
		q += " " + p.PrimaryAuthor
	}
	matches, err := e.resolver.Search(ctx, q)
	if err != nil {
		return nil, err.Error()
	}
	if len(matches) == 0 {
		return nil, ""
	}
	return &matches[0], ""
}

// fetchCover downloads a cover unless one exists; CoverSourceURL wins over the candidate's URL.
func (e *Enricher) fetchCover(ctx context.Context, p library.PendingWork, cand *library.CandidateBook) string {
	if p.HasCover {
		return ""
	}
	coverURL := p.CoverSourceURL
	if coverURL == "" && cand != nil {
		coverURL = cand.CoverURL
	}
	if coverURL == "" {
		return ""
	}
	f, err := e.resolver.DownloadCover(ctx, fmt.Sprintf("%s-%d", p.ID, p.Generation), coverURL)
	if err != nil {
		return ""
	}
	return f
}
