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

const (
	maxJSONBytes = 4 << 20
	userAgent    = "OnShelf/0.1 (https://onshelf.cc)"
)

type Config struct {
	OpenLibraryBase string
	GoogleBooksBase string
	GoogleBooksKey  string
	HardcoverURL    string
	HardcoverToken  string
	WikidataBase    string
	WikipediaBase   string
	CoversDir       string
	MaxCoverBytes   int64 // Zero means unlimited.
	FamilyID        string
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
	var client http.Client
	if cfg.HTTPClient == nil {
		client = http.Client{Timeout: 8 * time.Second, Transport: NewGuardedTransport(library.PublicCoverAddr)}
	} else {
		client = *cfg.HTTPClient
	}
	client.CheckRedirect = metadataRedirectPolicy
	return &Resolver{cfg: cfg, client: &client, coverAllowed: library.PublicCoverAddr, coverClient: newCoverClient(library.PublicCoverAddr)}
}

func (r *Resolver) Enabled() bool { return !r.cfg.Disabled }

func (r *Resolver) fetchJSON(ctx context.Context, method, target string, body io.Reader, headers map[string]string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", userAgent)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			cause := ue.Err
			if r.scrub(cause.Error()) != cause.Error() {
				cause = errors.New(r.scrub(cause.Error()))
			}
			return fmt.Errorf("%s %s: %w", ue.Op, r.scrub(ue.URL), cause)
		}
		return errors.New(r.scrub(err.Error()))
	}
	defer resp.Body.Close()
	safeURL := r.scrub(req.URL.Redacted())
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("upstream 404 for %s: %w", safeURL, errNotFound)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("upstream %d for %s", resp.StatusCode, safeURL)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJSONBytes)).Decode(dst); err != nil {
		return fmt.Errorf("decode %s: %s", safeURL, r.scrub(err.Error()))
	}
	return nil
}

// LookupISBN resolves an ISBN through Open Library -> Google Books -> optional Hardcover catalog.
// A Hardcover failure is only logged when another provider produced a candidate.
func (r *Resolver) LookupISBN(ctx context.Context, rawISBN string) (*library.CandidateBook, error) {
	cand, hcErr, err := r.lookupISBN(ctx, rawISBN)
	if hcErr != nil {
		log.Printf("metadata: %v", hcErr)
	}
	return cand, err
}

// lookupISBN is LookupISBN that also returns the redacted Hardcover error swallowed because
// another provider produced a candidate, so the enricher can schedule a retry.
func (r *Resolver) lookupISBN(ctx context.Context, rawISBN string) (cand *library.CandidateBook, hcErr, err error) {
	if r.cfg.Disabled {
		return nil, nil, nil
	}
	i10, i13, ok := library.NormalizeISBN(rawISBN)
	if !ok {
		return nil, nil, fmt.Errorf("invalid ISBN %q", rawISBN)
	}
	isbn := i13
	if isbn == "" {
		isbn = i10
	}

	// Provider failures only matter when no provider produced a candidate; a genuine no-match
	// (Open Library 404, empty Google items, empty Hardcover editions) is not an error.
	var failures []error
	cand, err = r.lookupOpenLibraryISBN(ctx, isbn, i10, i13)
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
			hcErr = r.redact(fmt.Errorf("hardcover isbn lookup %s: %w", isbn, err))
		case err != nil:
			failures = append(failures, fmt.Errorf("hardcover: %w", err))
		case hc != nil:
			cand = mergeHardcover(cand, hc)
		}
	}
	if cand == nil && len(failures) > 0 {
		return nil, nil, r.redact(fmt.Errorf("isbn lookup %s: %w", isbn, errors.Join(failures...)))
	}
	return cand, hcErr, nil
}

// LookupASIN resolves a Kindle ASIN through Open Library search (id_amazon) and optional Hardcover catalog.
// It never calls Google Books or Amazon.
func (r *Resolver) LookupASIN(ctx context.Context, rawASIN string) (*library.CandidateBook, error) {
	if r.cfg.Disabled {
		return nil, nil
	}
	asin, ok := library.NormalizeASIN(rawASIN)
	if !ok {
		return nil, fmt.Errorf("invalid ASIN %q", rawASIN)
	}

	// Provider failures only matter when no provider produced a candidate; a genuine no-match
	// (empty Open Library docs / 404, empty Hardcover editions) is not an error.
	var failures []error
	cand, err := r.lookupOpenLibraryASIN(ctx, asin)
	if err != nil {
		if !errors.Is(err, errNotFound) {
			failures = append(failures, fmt.Errorf("open library: %w", err))
		}
		cand = nil
	}
	if r.cfg.HardcoverToken != "" {
		hc, err := r.lookupHardcoverASIN(ctx, asin)
		switch {
		case err != nil && cand != nil:
			log.Printf("metadata: hardcover lookup failed for %s: %v", asin, r.redact(err))
		case err != nil:
			failures = append(failures, fmt.Errorf("hardcover: %w", err))
		case hc != nil:
			cand = mergeHardcover(cand, hc)
		}
	}
	if cand == nil {
		if len(failures) > 0 {
			return nil, r.redact(fmt.Errorf("asin lookup %s: %w", asin, errors.Join(failures...)))
		}
		return nil, nil
	}
	cand.ASIN = asin
	if cand.Format == "" {
		cand.Format = "ebook"
	}
	return cand, nil
}

// errNotFound marks an upstream 404 (a genuine no-match for Open Library ISBN lookups).
var errNotFound = errors.New("not found")

// scrub strips configured provider credentials (raw and URL-escaped) from s.
func (r *Resolver) scrub(s string) string {
	for _, secret := range []string{r.cfg.GoogleBooksKey, r.cfg.HardcoverToken} {
		if secret == "" {
			continue
		}
		s = strings.ReplaceAll(s, secret, "[REDACTED]")
		s = strings.ReplaceAll(s, url.QueryEscape(secret), "[REDACTED]")
		s = strings.ReplaceAll(s, url.PathEscape(secret), "[REDACTED]")
	}
	return s
}

// redact flattens err to a credential-free message. Causes below fetchJSON are already scrubbed;
// errNotFound and context errors are preserved for errors.Is and no other cause is exposed.
func (r *Resolver) redact(err error) error {
	out := &redactedError{msg: r.scrub(err.Error())}
	for _, sentinel := range []error{errNotFound, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, sentinel) {
			out.err = sentinel
			break
		}
	}
	return out
}

// redactedError carries a scrubbed message and, at most, the errNotFound sentinel.
type redactedError struct {
	msg string
	err error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.err }

const maxMetadataRedirects = 3

// metadataRedirectPolicy never follows redirects on credentialed requests and otherwise only
// follows a few redirects that stay on the original scheme and host.
func metadataRedirectPolicy(req *http.Request, via []*http.Request) error {
	first := via[0]
	if first.Header.Get("Authorization") != "" || first.URL.Query().Has("key") {
		return errors.New("redirect refused for credentialed request")
	}
	if len(via) > maxMetadataRedirects {
		return errors.New("too many redirects")
	}
	if req.URL.Scheme != first.URL.Scheme || req.URL.Host != first.URL.Host {
		return errors.New("cross-origin redirect refused")
	}
	return nil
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
