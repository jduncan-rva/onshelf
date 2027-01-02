package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jduncan-rva/onshelf/internal/openwarnings/taxonomy"
)

var (
	ErrWorkLimit    = errors.New("family work limit reached")
	ErrNotFound     = errors.New("not found")
	ErrInvalidInput = errors.New("invalid input")
	ErrConflict     = errors.New("another household member has reading history on this book")
)

type Store struct {
	db                                *sql.DB
	coversDir                         string
	maxWorks                          atomic.Int64
	now                               func() time.Time
	taxonomyMu                        sync.RWMutex
	taxonomyProvider                  func() *taxonomy.Taxonomy
	openWarningsMu                    sync.RWMutex
	openWarningsLookup                OpenWarningsLookup
	openWarningsContributionAvailable func(context.Context) (bool, error)
	llmEnabledMu                      sync.RWMutex
	llmEnabled                        LLMEnabledFunc
}

func NewStore(conn *sql.DB, coversDir string) *Store {
	return &Store{
		db:        conn,
		coversDir: coversDir,
		now:       time.Now,
	}
}

// SetMaxWorks sets the family catalog limit for new works. Zero is unlimited.
func (s *Store) SetMaxWorks(max int) {
	s.maxWorks.Store(int64(max))
}

// MaxWorks returns the configured family work limit.
func (s *Store) MaxWorks() int {
	return int(s.maxWorks.Load())
}

// LLMEnabledFunc reports whether household LLM features are enabled, reading
// through the supplied transaction so the check sees the caller's snapshot.
type LLMEnabledFunc func(ctx context.Context, tx *sql.Tx) (bool, error)

// SetLLMEnabledLookup injects the LLM-enabled check used when queueing
// automatic reflection extraction and work tag indexing. Unset means disabled.
func (s *Store) SetLLMEnabledLookup(fn LLMEnabledFunc) {
	s.llmEnabledMu.Lock()
	s.llmEnabled = fn
	s.llmEnabledMu.Unlock()
}

// SetTaxonomyProvider configures an optional dynamic taxonomy supplier used for
// vocabulary listing, searching, and domain resolution. When unset or returning
// nil, Store falls back to the embedded OpenWarnings taxonomy.
func (s *Store) SetTaxonomyProvider(fn func() *taxonomy.Taxonomy) {
	s.taxonomyMu.Lock()
	s.taxonomyProvider = fn
	s.taxonomyMu.Unlock()
}

func (s *Store) activeTaxonomy() *taxonomy.Taxonomy {
	s.taxonomyMu.RLock()
	fn := s.taxonomyProvider
	s.taxonomyMu.RUnlock()
	if fn != nil {
		if tax := fn(); tax != nil {
			return tax
		}
	}
	return taxonomy.Embedded()
}

// SetOpenWarningsLookup configures an optional read-only OpenWarnings dataset
// lookup provider used to overlay warnings at read time without importing
// internal/openwarnings.
func (s *Store) SetOpenWarningsLookup(lookup OpenWarningsLookup) {
	s.openWarningsMu.Lock()
	s.openWarningsLookup = lookup
	s.openWarningsMu.Unlock()
}

func (s *Store) activeOpenWarningsLookup() OpenWarningsLookup {
	s.openWarningsMu.RLock()
	lookup := s.openWarningsLookup
	s.openWarningsMu.RUnlock()
	return lookup
}

// SetOpenWarningsContributionAvailable configures an optional check for whether
// direct OpenWarnings contribution intake is available. When unset,
// WorkDetail.OpenWarningsContributionEligible defaults to false.
func (s *Store) SetOpenWarningsContributionAvailable(fn func(context.Context) (bool, error)) {
	s.openWarningsMu.Lock()
	s.openWarningsContributionAvailable = fn
	s.openWarningsMu.Unlock()
}

func (s *Store) activeOpenWarningsContributionAvailable() func(context.Context) (bool, error) {
	s.openWarningsMu.RLock()
	fn := s.openWarningsContributionAvailable
	s.openWarningsMu.RUnlock()
	return fn
}

// Resolver is satisfied by metadata.Resolver so CheckBook can resolve unknown
// ISBNs, ASINs, and missed text queries to upstream catalog candidates.
type Resolver interface {
	LookupISBN(ctx context.Context, isbn string) (*CandidateBook, error)
	LookupASIN(ctx context.Context, asin string) (*CandidateBook, error)
	Search(ctx context.Context, query string) ([]CandidateBook, error)
}

func normalizeStringSlice(items []string) []string {
	seen := make(map[string]struct{}, len(items))
	clean := make([]string, 0, len(items))
	for _, it := range items {
		t := strings.TrimSpace(it)
		if t == "" {
			continue
		}
		k := strings.ToLower(t)
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		clean = append(clean, t)
	}
	return clean
}

func encodeStringSlice(items []string) string {
	b, _ := json.Marshal(normalizeStringSlice(items))
	return string(b)
}

func decodeStringSlice(raw string) []string {
	if raw == "" || raw == "[]" {
		return []string{}
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil || out == nil {
		return []string{}
	}
	return out
}

func formatPositionLabel(pos *float64) string {
	if pos == nil {
		return ""
	}
	v := *pos
	if v == 0 {
		return "0"
	}
	if math.Trunc(v) == v {
		return strconv.FormatFloat(v, 'f', 0, 64)
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}

type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}
