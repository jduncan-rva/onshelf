package metadata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jduncan-rva/onshelf/internal/library"
)

const maxJSONBytes = 4 << 20

type Config struct {
	OpenLibraryBase string
	GoogleBooksBase string
	GoogleBooksKey  string
	HardcoverURL    string
	HardcoverToken  string
	WikidataBase    string
	WikipediaBase   string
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
	if cfg.WikidataBase == "" {
		cfg.WikidataBase = "https://www.wikidata.org"
	}
	if cfg.WikipediaBase == "" {
		cfg.WikipediaBase = "https://en.wikipedia.org"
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

func (r *Resolver) fetchJSON(ctx context.Context, method, target string, body io.Reader, headers map[string]string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", r.cfg.UserAgent)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("upstream 404 for %s: %w", req.URL.Redacted(), errNotFound)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("upstream %d for %s", resp.StatusCode, req.URL.Redacted())
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJSONBytes)).Decode(dst); err != nil {
		return fmt.Errorf("decode %s: %w", req.URL.Redacted(), err)
	}
	return nil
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

func extractYear(raw string) int {
	for i := 0; i+4 <= len(raw); i++ {
		chunk := raw[i : i+4]
		if y, err := strconv.Atoi(chunk); err == nil && y >= 1400 && y <= 2100 {
			return y
		}
	}
	return 0
}
