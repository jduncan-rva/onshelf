package metadata

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/llm"
)

// Each queue read gets its own bound, and each work or author gets its own network budget, so time
// spent on earlier items never shortens a later item's lookup or starves the author phase.
const (
	enrichPhaseLimit = 10
	queueReadTimeout = 5 * time.Second
	persistTimeout   = 5 * time.Second
)

// Enricher runs a background loop enriching pending works, authors, and series.
type Enricher struct {
	store       *library.Store
	resolver    *Resolver
	wake        chan struct{}
	ctx         context.Context
	cancel      context.CancelFunc
	wg          sync.WaitGroup
	workTimeout time.Duration
	auditLogger *slog.Logger
	// OnCatalogEnriched, when set before Start, is called after an enrichment
	// succeeds, changes catalog data, or queues a newly eligible work for tags.
	OnCatalogEnriched func()
	// SeriesSettings, when set before Start, supplies household LLM settings for series fallback.
	SeriesSettings *llm.Store
}

func NewEnricher(store *library.Store, resolver *Resolver) *Enricher {
	ctx, cancel := context.WithCancel(context.Background())
	return &Enricher{
		ctx:         ctx,
		cancel:      cancel,
		workTimeout: 8 * time.Second,
		auditLogger: slog.New(slog.NewJSONHandler(os.Stderr, nil)),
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

func (e *Enricher) queueHardcoverBackfill(parent context.Context) {
	if e.resolver.cfg.HardcoverToken == "" {
		return
	}
	ctx, cancel := context.WithTimeout(parent, queueReadTimeout)
	defer cancel()
	n, err := e.store.QueueHardcoverSeriesBackfill(ctx)
	if err != nil {
		if parent.Err() == nil {
			log.Printf("enricher: queue hardcover series backfill failed: %v", e.resolver.redact(err))
		}
		return
	}
	if n > 0 {
		log.Printf("enricher: queued %d work(s) for hardcover series backfill", n)
	}
}

func (e *Enricher) processOnce() {
	e.RunOnce(e.ctx)
}

// RunOnce processes one batch of pending enrichment using the caller context.
func (e *Enricher) RunOnce(ctx context.Context) {
	if e.resolver == nil || !e.resolver.Enabled() || ctx.Err() != nil {
		return
	}
	e.queueHardcoverBackfill(ctx)
	pending, err := listPending(ctx, e.store.ListPendingEnrichment)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("enricher: list pending failed: %v", err)
		}
		return
	}
	for _, p := range pending {
		if ctx.Err() != nil {
			return
		}
		e.enrichWork(ctx, p)
	}
	authors, err := listPending(ctx, e.store.ListPendingAuthorEnrichment)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("enricher: list pending authors failed: %v", err)
		}
		return
	}
	for _, a := range authors {
		if ctx.Err() != nil {
			return
		}
		e.enrichAuthorContext(ctx, a)
	}
	e.processSeriesContext(ctx)
}

// listPending reads one phase of the queue under its own bounded context.
func listPending[T any](parent context.Context, list func(context.Context, int) ([]T, error)) ([]T, error) {
	ctx, cancel := context.WithTimeout(parent, queueReadTimeout)
	defer cancel()
	return list(ctx, enrichPhaseLimit)
}

func (e *Enricher) enrichAuthor(p library.PendingAuthor) { e.enrichAuthorContext(e.ctx, p) }

func (e *Enricher) enrichAuthorContext(ctx context.Context, p library.PendingAuthor) {
	networkCtx, cancel := context.WithTimeout(ctx, e.workTimeout)
	cand, err := e.resolver.LookupAuthor(networkCtx, p.Name, p.OpenLibraryAuthorKey)
	lookupErr := ""
	if err != nil {
		lookupErr = err.Error()
	}
	// Only a lookup timeout is a failure; a slow best-effort photo download is not.
	lookupTimedOut := ctx.Err() == nil && errors.Is(networkCtx.Err(), context.DeadlineExceeded)
	photoFile := ""
	if ctx.Err() == nil && networkCtx.Err() == nil && !p.HasPhoto && cand != nil && cand.PhotoURL != "" {
		photoFile = e.downloadAsset(networkCtx, "author photo", p.ID, "author-"+p.ID, cand.PhotoURL)
	}
	if lookupTimedOut {
		lookupErr = "author enrichment network timeout"
	}
	cancel()

	dbCtx, dbCancel := context.WithTimeout(ctx, persistTimeout)
	defer dbCancel()
	committed, applyErr := e.store.ApplyAuthorEnrichment(dbCtx, p, cand, photoFile, lookupErr)
	if applyErr != nil && ctx.Err() == nil {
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
	// Only a lookup timeout is a failure; a slow best-effort cover download is not.
	lookupTimedOut := ctx.Err() == nil && errors.Is(networkCtx.Err(), context.DeadlineExceeded)
	coverFile := e.fetchCover(networkCtx, p, cand)
	if lookupTimedOut {
		lookupErr = "enrichment network timeout"
	}
	cancel()
	e.persistResultContext(ctx, p, cand, coverFile, lookupErr)
}

// Persist even when the network deadline expired, but never record shutdown as a failure.
func (e *Enricher) persistResult(p library.PendingWork, cand *library.CandidateBook, coverFile, lookupErr string) {
	e.persistResultContext(e.ctx, p, cand, coverFile, lookupErr)
}

func (e *Enricher) persistResultContext(ctx context.Context, p library.PendingWork, cand *library.CandidateBook, coverFile, lookupErr string) {
	dbCtx, cancel := context.WithTimeout(ctx, persistTimeout)
	defer cancel()
	committed, notifyIndexer, err := e.store.ApplyEnrichment(dbCtx, p, cand, coverFile, lookupErr)
	if err != nil && ctx.Err() == nil {
		log.Printf("enricher: apply failed for %s: %v", p.ID, err)
	}
	if notifyIndexer && e.OnCatalogEnriched != nil {
		e.OnCatalogEnriched()
	}
	if !committed && coverFile != "" {
		if err := os.Remove(filepath.Join(e.resolver.cfg.CoversDir, coverFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("enricher: remove uncommitted cover for %s: %v", p.ID, err)
		}
	}
}

// lookupCandidate runs the primary lookup (ISBN-13 then ISBN-10, else title + primary author
// search), then falls back to Hardcover (ASIN, then strict title+author) when no Hardcover
// match was found. When a primary candidate exists but Hardcover failed (during the ISBN
// lookup with no fallback match, or in the fallback itself), it returns the candidate with the
// scrubbed error so its metadata persists while the work is marked failed and retried.
func (e *Enricher) lookupCandidate(ctx context.Context, p library.PendingWork) (*library.CandidateBook, string) {
	cand, hcErr, err := e.lookupPrimary(ctx, p)
	if err != nil {
		return nil, err.Error()
	}
	if cand != nil && cand.HardcoverBookID != nil {
		return cand, ""
	}
	title, author := fallbackIdentity(p, cand)
	hc, err := e.resolver.LookupHardcoverFallback(ctx, p.ASIN, title, author)
	if err != nil {
		return cand, e.resolver.scrub(err.Error())
	}
	if hc != nil {
		return mergeHardcover(cand, hc), ""
	}
	if hcErr != nil {
		return cand, hcErr.Error()
	}
	return cand, ""
}

// lookupPrimary returns the primary candidate, the swallowed Hardcover ISBN error (if any), and
// the lookup error.
func (e *Enricher) lookupPrimary(ctx context.Context, p library.PendingWork) (*library.CandidateBook, error, error) {
	isbn := p.ISBN13
	if isbn == "" {
		isbn = p.ISBN10
	}
	if isbn != "" {
		return e.resolver.lookupISBN(ctx, isbn)
	}
	if p.Title == "" {
		return nil, nil, nil
	}
	q := p.Title
	if p.PrimaryAuthor != "" {
		q += " " + p.PrimaryAuthor
	}
	matches, err := e.resolver.Search(ctx, q)
	if err != nil || len(matches) == 0 {
		return nil, nil, err
	}
	return &matches[0], nil, nil
}

func fallbackIdentity(p library.PendingWork, cand *library.CandidateBook) (title, author string) {
	title, author = p.Title, p.PrimaryAuthor
	if cand != nil {
		if cand.Title != "" {
			title = cand.Title
		}
		if len(cand.Authors) > 0 && cand.Authors[0] != "" {
			author = cand.Authors[0]
		}
	}
	return title, author
}

// fetchCover downloads a cover unless one exists; CoverSourceURL wins over the candidate's URL.
func (e *Enricher) fetchCover(ctx context.Context, p library.PendingWork, cand *library.CandidateBook) string {
	if ctx.Err() != nil || p.HasCover {
		return ""
	}
	coverURL := p.CoverSourceURL
	if coverURL == "" && cand != nil {
		coverURL = cand.CoverURL
	}
	if coverURL == "" {
		return ""
	}
	return e.downloadAsset(ctx, "cover", p.ID, fmt.Sprintf("%s-%d", p.ID, p.Generation), coverURL)
}

// downloadAsset is best-effort: a failure is logged with the entity ID and a credential-safe
// cause, and yields no file. Shutdown cancellation is not reported as a failure.
func (e *Enricher) downloadAsset(ctx context.Context, kind, entityID, name, assetURL string) string {
	f, err := e.resolver.DownloadCover(ctx, name, assetURL)
	if errors.Is(err, ErrCoverLimit) {
		idField := "work_id"
		if kind == "author photo" {
			idField = "author_id"
		}
		e.auditLogger.Info("audit", "event", "family_limit", "outcome", "denied",
			"limit", "cover_bytes", "max", e.resolver.cfg.MaxCoverBytes,
			"family_id", e.resolver.cfg.FamilyID, idField, entityID)
		return ""
	}
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("enricher: %s download failed for %s: %s", kind, entityID, e.resolver.scrub(safeAssetError(err)))
		}
		return ""
	}
	return f
}

// safeAssetError renders err with every embedded *url.Error URL reduced to scheme, host and path,
// dropping userinfo, query and fragment, which may carry signed tokens or credentials.
func safeAssetError(err error) string {
	var ue *url.Error
	if !errors.As(err, &ue) {
		return err.Error()
	}
	safe := ue.Op + " " + safeAssetURL(ue.URL) + ": " + safeAssetError(ue.Err)
	return strings.Replace(err.Error(), ue.Error(), safe, 1)
}

func safeAssetURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "[unparseable URL]"
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String()
}
