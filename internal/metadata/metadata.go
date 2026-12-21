package metadata

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jduncan-rva/onshelf/internal/library"
)

const maxCoverBytes = 5 << 20 // 5 MB

type Config struct {
	OpenLibraryBase string
	GoogleBooksBase string
	GoogleBooksKey  string
	HardcoverURL    string
	HardcoverToken  string
	CoversDir       string
	UserAgent       string
	Disabled        bool
	HTTPClient      *http.Client
}

type Resolver struct {
	cfg          Config
	client       *http.Client
	coverAllowed func(netip.Addr) bool
	coverClient  *http.Client
}

func NewResolver(cfg Config) *Resolver {
	if cfg.OpenLibraryBase == "" {
		cfg.OpenLibraryBase = "https://openlibrary.org"
	}
	if cfg.GoogleBooksBase == "" {
		cfg.GoogleBooksBase = "https://www.googleapis.com"
	}
	if cfg.HardcoverURL == "" {
		cfg.HardcoverURL = "https://api.hardcover.app/v1/graphql"
	}
	if cfg.UserAgent == "" {
		cfg.UserAgent = "OnShelf/0.1 (https://onshelf.cc)"
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 8 * time.Second}
	}
	return &Resolver{cfg: cfg, client: client, coverAllowed: library.PublicCoverAddr, coverClient: newCoverClient(library.PublicCoverAddr)}
}

func (r *Resolver) Enabled() bool { return !r.cfg.Disabled }

func (r *Resolver) getJSON(ctx context.Context, target string, dst any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", r.cfg.UserAgent)
	resp, err := r.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return resp.StatusCode, fmt.Errorf("upstream 404 for %s: %w", req.URL.Redacted(), errNotFound)
	}
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, fmt.Errorf("upstream %d for %s", resp.StatusCode, req.URL.Redacted())
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(dst); err != nil {
		return resp.StatusCode, fmt.Errorf("decode %s: %w", req.URL.Redacted(), err)
	}
	return resp.StatusCode, nil
}

// LookupISBN resolves an ISBN through Open Library -> Google Books -> optional Hardcover catalog.
func (r *Resolver) LookupISBN(ctx context.Context, rawISBN string) (*library.CandidateBook, error) {
	if r.cfg.Disabled {
		return nil, nil
	}
	i10, i13, ok := library.NormalizeISBN(rawISBN)
	if !ok {
		return nil, fmt.Errorf("invalid ISBN %q", rawISBN)
	}
	isbn := i13
	if isbn == "" {
		isbn = i10
	}

	// Provider failures only matter when no provider produced a candidate; a genuine no-match
	// (Open Library 404, empty Google items, empty Hardcover editions) is not an error.
	var failures []error
	cand, err := r.lookupOpenLibraryISBN(ctx, isbn, i10, i13)
	if err != nil {
		if !errors.Is(err, errNotFound) {
			failures = append(failures, fmt.Errorf("open library: %w", err))
		}
		cand = nil
	}
	if cand == nil {
		gb, err := r.lookupGoogleBooksISBN(ctx, isbn, i10, i13)
		if err != nil {
			failures = append(failures, fmt.Errorf("google books: %w", err))
		}
		cand = gb
	}
	if r.cfg.HardcoverToken != "" {
		hc, err := r.lookupHardcoverISBN(ctx, isbn)
		switch {
		case err != nil && cand != nil:
			log.Printf("metadata: hardcover lookup failed for %s: %v", isbn, r.redact(err))
		case err != nil:
			failures = append(failures, fmt.Errorf("hardcover: %w", err))
		case hc != nil:
			cand = mergeHardcover(cand, hc)
		}
	}
	if cand == nil && len(failures) > 0 {
		return nil, r.redact(fmt.Errorf("isbn lookup %s: %w", isbn, errors.Join(failures...)))
	}
	return cand, nil
}

// errNotFound marks an upstream 404 (a genuine no-match for Open Library ISBN lookups).
var errNotFound = errors.New("not found")

// redactedError hides provider credentials in Error() while keeping the cause for errors.Is.
type redactedError struct {
	msg string
	err error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.err }

// redact strips configured provider credentials (raw and URL-escaped) from err's message.
func (r *Resolver) redact(err error) error {
	msg := err.Error()
	for _, secret := range []string{r.cfg.GoogleBooksKey, r.cfg.HardcoverToken} {
		if secret == "" {
			continue
		}
		msg = strings.ReplaceAll(msg, secret, "[REDACTED]")
		msg = strings.ReplaceAll(msg, url.QueryEscape(secret), "[REDACTED]")
	}
	return &redactedError{msg: msg, err: err}
}

func (r *Resolver) Search(ctx context.Context, query string) ([]library.CandidateBook, error) {
	if r.cfg.Disabled || strings.TrimSpace(query) == "" {
		return []library.CandidateBook{}, nil
	}
	target := strings.TrimRight(r.cfg.OpenLibraryBase, "/") + "/search.json?q=" + url.QueryEscape(strings.TrimSpace(query)) + "&limit=8"
	var payload struct {
		Docs []struct {
			Key              string   `json:"key"`
			Title            string   `json:"title"`
			AuthorName       []string `json:"author_name"`
			FirstPublishYear int      `json:"first_publish_year"`
			ISBN             []string `json:"isbn"`
			NumberPages      int      `json:"number_of_pages_median"`
			CoverI           int      `json:"cover_i"`
		} `json:"docs"`
	}
	if _, err := r.getJSON(ctx, target, &payload); err != nil {
		return nil, err
	}
	out := make([]library.CandidateBook, 0, len(payload.Docs))
	for _, d := range payload.Docs {
		var i10, i13 string
		for _, raw := range d.ISBN {
			if a, b, ok := library.NormalizeISBN(raw); ok {
				i10, i13 = a, b
				break
			}
		}
		cb := library.CandidateBook{
			Title:              d.Title,
			Authors:            d.AuthorName,
			OpenLibraryWorkKey: d.Key,
			ISBN10:             i10,
			ISBN13:             i13,
			Source:             "openlibrary",
		}
		if d.FirstPublishYear > 0 {
			y := d.FirstPublishYear
			cb.FirstPublishedYear = &y
		}
		if d.NumberPages > 0 {
			p := d.NumberPages
			cb.PageCount = &p
		}
		if d.CoverI > 0 {
			cb.CoverURL = fmt.Sprintf("https://covers.openlibrary.org/b/id/%d-L.jpg?default=false", d.CoverI)
		}
		out = append(out, cb)
	}
	return out, nil
}

type olEdition struct {
	Title         string   `json:"title"`
	NumberOfPages int      `json:"number_of_pages"`
	Publishers    []string `json:"publishers"`
	PublishDate   string   `json:"publish_date"`
	PhysicalFmt   string   `json:"physical_format"`
	Covers        []int    `json:"covers"`
	Works         []struct {
		Key string `json:"key"`
	} `json:"works"`
	Authors []struct {
		Key string `json:"key"`
	} `json:"authors"`
}

type olWork struct {
	Title       string   `json:"title"`
	Description any      `json:"description"`
	Covers      []int    `json:"covers"`
	Subjects    []string `json:"subjects"`
	Authors     []struct {
		Author struct {
			Key string `json:"key"`
		} `json:"author"`
	} `json:"authors"`
}

func olCoverURL(id int) string {
	return fmt.Sprintf("https://covers.openlibrary.org/b/id/%d-L.jpg?default=false", id)
}

// lookupOpenLibraryISBN runs the stages: edition (fatal) -> work (optional) -> authors (optional) -> ISBN cover fallback.
func (r *Resolver) lookupOpenLibraryISBN(ctx context.Context, isbn, i10, i13 string) (*library.CandidateBook, error) {
	base := strings.TrimRight(r.cfg.OpenLibraryBase, "/")
	var ed olEdition
	if _, err := r.getJSON(ctx, base+"/isbn/"+url.PathEscape(isbn)+".json", &ed); err != nil {
		return nil, err
	}
	cand := candidateFromOLEdition(&ed, i10, i13)
	authorKeys := make([]string, 0)
	for _, a := range ed.Authors {
		if a.Key != "" {
			authorKeys = append(authorKeys, a.Key)
		}
	}
	if len(ed.Works) > 0 && ed.Works[0].Key != "" {
		cand.OpenLibraryWorkKey = ed.Works[0].Key
		var work olWork
		if _, err := r.getJSON(ctx, base+cand.OpenLibraryWorkKey+".json", &work); err == nil {
			authorKeys = mergeOLWork(cand, &work, authorKeys)
		}
	}
	for _, ak := range authorKeys {
		var author struct {
			Name string `json:"name"`
		}
		if _, err := r.getJSON(ctx, base+ak+".json", &author); err == nil && author.Name != "" {
			cand.Authors = append(cand.Authors, author.Name)
		}
	}
	if cand.CoverURL == "" && i13 != "" {
		cand.CoverURL = fmt.Sprintf("https://covers.openlibrary.org/b/isbn/%s-L.jpg?default=false", i13)
	}
	return cand, nil
}

func candidateFromOLEdition(ed *olEdition, i10, i13 string) *library.CandidateBook {
	cand := &library.CandidateBook{
		Title:   ed.Title,
		ISBN10:  i10,
		ISBN13:  i13,
		Format:  library.NormalizeFormat(ed.PhysicalFmt),
		Source:  "openlibrary",
		Authors: []string{},
	}
	if ed.NumberOfPages > 0 {
		p := ed.NumberOfPages
		cand.PageCount = &p
	}
	if len(ed.Publishers) > 0 {
		cand.Publisher = ed.Publishers[0]
	}
	if y := extractYear(ed.PublishDate); y > 0 {
		cand.FirstPublishedYear = &y
	}
	if len(ed.Covers) > 0 && ed.Covers[0] > 0 {
		cand.CoverURL = olCoverURL(ed.Covers[0])
	}
	return cand
}

// mergeOLWork fills gaps in cand from work (edition title/cover win) and returns the author keys to resolve.
func mergeOLWork(cand *library.CandidateBook, work *olWork, authorKeys []string) []string {
	if cand.Title == "" {
		cand.Title = work.Title
	}
	cand.Description = extractOLDescription(work.Description)
	cand.Genres = cleanSubjects(work.Subjects)
	if cand.CoverURL == "" && len(work.Covers) > 0 && work.Covers[0] > 0 {
		cand.CoverURL = olCoverURL(work.Covers[0])
	}
	if len(authorKeys) > 0 {
		return authorKeys
	}
	for _, wa := range work.Authors {
		if wa.Author.Key != "" {
			authorKeys = append(authorKeys, wa.Author.Key)
		}
	}
	return authorKeys
}

func (r *Resolver) lookupGoogleBooksISBN(ctx context.Context, isbn, i10, i13 string) (*library.CandidateBook, error) {
	u := strings.TrimRight(r.cfg.GoogleBooksBase, "/") + "/books/v1/volumes?q=isbn:" + url.QueryEscape(isbn)
	if r.cfg.GoogleBooksKey != "" {
		u += "&key=" + url.QueryEscape(r.cfg.GoogleBooksKey)
	}
	var payload struct {
		Items []struct {
			VolumeInfo struct {
				Title         string   `json:"title"`
				Authors       []string `json:"authors"`
				Description   string   `json:"description"`
				Publisher     string   `json:"publisher"`
				PublishedDate string   `json:"publishedDate"`
				PageCount     int      `json:"pageCount"`
				Language      string   `json:"language"`
				Categories    []string `json:"categories"`
				ImageLinks    struct {
					Thumbnail string `json:"thumbnail"`
				} `json:"imageLinks"`
			} `json:"volumeInfo"`
		} `json:"items"`
	}
	if _, err := r.getJSON(ctx, u, &payload); err != nil {
		return nil, err
	}
	if len(payload.Items) == 0 {
		return nil, nil
	}
	vi := payload.Items[0].VolumeInfo
	cand := &library.CandidateBook{
		Title:       vi.Title,
		Authors:     vi.Authors,
		Description: vi.Description,
		Publisher:   vi.Publisher,
		Language:    vi.Language,
		Genres:      cleanGoogleCategories(vi.Categories),
		ISBN10:      i10,
		ISBN13:      i13,
		Source:      "google_books",
	}
	if y := extractYear(vi.PublishedDate); y > 0 {
		cand.FirstPublishedYear = &y
	}
	if vi.PageCount > 0 {
		p := vi.PageCount
		cand.PageCount = &p
	}
	if vi.ImageLinks.Thumbnail != "" {
		cand.CoverURL = strings.Replace(vi.ImageLinks.Thumbnail, "http://", "https://", 1)
	}
	return cand, nil
}

func (r *Resolver) lookupHardcoverISBN(ctx context.Context, isbn string) (*library.CandidateBook, error) {
	query := `query($isbn: String!) { editions(where: {isbn_13: {_eq: $isbn}}, limit: 1) { book { id title description pages release_year cached_tags image { url } book_series(limit: 1) { position series { name } } } } }`
	body, _ := json.Marshal(map[string]any{
		"query":     query,
		"variables": map[string]any{"isbn": isbn},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.cfg.HardcoverURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+r.cfg.HardcoverToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", r.cfg.UserAgent)
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("hardcover status %d", resp.StatusCode)
	}
	var payload struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
		Data struct {
			Editions *[]struct {
				Book struct {
					ID          int             `json:"id"`
					Title       string          `json:"title"`
					Description string          `json:"description"`
					Pages       int             `json:"pages"`
					ReleaseYear int             `json:"release_year"`
					CachedTags  json.RawMessage `json:"cached_tags"`
					Image       *struct {
						URL string `json:"url"`
					} `json:"image"`
					BookSeries []struct {
						Position *float64 `json:"position"`
						Series   struct {
							Name string `json:"name"`
						} `json:"series"`
					} `json:"book_series"`
				} `json:"book"`
			} `json:"editions"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&payload); err != nil {
		return nil, fmt.Errorf("decode hardcover response: %w", err)
	}
	if len(payload.Errors) > 0 {
		msgs := make([]string, 0, len(payload.Errors))
		for _, e := range payload.Errors {
			msgs = append(msgs, e.Message)
		}
		return nil, fmt.Errorf("hardcover graphql errors: %s", strings.Join(msgs, "; "))
	}
	if payload.Data.Editions == nil {
		return nil, errors.New("hardcover response missing editions")
	}
	if len(*payload.Data.Editions) == 0 {
		return nil, nil
	}
	b := (*payload.Data.Editions)[0].Book
	cand := &library.CandidateBook{
		Title:           b.Title,
		Description:     b.Description,
		HardcoverBookID: &b.ID,
		Genres:          extractHardcoverGenres(b.CachedTags),
		Source:          "hardcover",
	}
	if b.Pages > 0 {
		p := b.Pages
		cand.PageCount = &p
	}
	if b.ReleaseYear > 0 {
		y := b.ReleaseYear
		cand.FirstPublishedYear = &y
	}
	if b.Image != nil && b.Image.URL != "" {
		cand.CoverURL = b.Image.URL
	}
	if len(b.BookSeries) > 0 && b.BookSeries[0].Series.Name != "" {
		cand.SeriesName = b.BookSeries[0].Series.Name
		cand.SeriesPosition = b.BookSeries[0].Position
	}
	return cand, nil
}

// DownloadCover validates MIME type and size, saves to coversDir, and returns the filename.
func (r *Resolver) DownloadCover(ctx context.Context, workID, coverURL string) (string, error) {
	if r.cfg.Disabled || strings.TrimSpace(coverURL) == "" || r.cfg.CoversDir == "" {
		return "", nil
	}
	u, err := library.CheckCoverURL(strings.TrimSpace(coverURL), r.coverAllowed)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", r.cfg.UserAgent)
	resp, err := r.coverClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("cover status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxCoverBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) == 0 || len(data) > maxCoverBytes {
		return "", fmt.Errorf("cover size %d out of range", len(data))
	}
	mime := http.DetectContentType(data)
	var ext string
	switch mime {
	case "image/jpeg":
		ext = ".jpg"
	case "image/png":
		ext = ".png"
	case "image/webp":
		ext = ".webp"
	default:
		return "", fmt.Errorf("unsupported cover content type %q", mime)
	}
	if err := os.MkdirAll(r.cfg.CoversDir, 0o755); err != nil {
		return "", err
	}
	name := filepath.Base(workID) + ext
	full := filepath.Join(r.cfg.CoversDir, name)
	if err := os.WriteFile(full, data, 0o644); err != nil {
		return "", err
	}
	return name, nil
}

func extractOLDescription(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case map[string]any:
		if s, ok := x["value"].(string); ok {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func extractYear(raw string) int {
	for i := 0; i+4 <= len(raw); i++ {
		chunk := raw[i : i+4]
		if y, err := strconv.Atoi(chunk); err == nil && y >= 1400 && y <= 2100 {
			return y
		}
	}
	return 0
}

// Enricher runs a lightweight background loop enriching pending works.
type Enricher struct {
	store       *library.Store
	resolver    *Resolver
	wake        chan struct{}
	ctx         context.Context
	cancel      context.CancelFunc
	wg          sync.WaitGroup
	workTimeout time.Duration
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
