package importer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jduncan-rva/onshelf/internal/library"
)

const (
	MaxISBNTokens     = 10000
	MaxSummaryInvalid = 100
	maxISBNTokenBytes = 256
)

var (
	// ErrInvalidFormat is returned when a bulk ISBN import format is not paperback or hardcover.
	ErrInvalidFormat = errors.New("format must be paperback or hardcover")
	ErrTooManyISBNs  = errors.New("ISBN list exceeds token limit")
)

// ISBNSummary reports the outcome of a bulk ISBN import.
type ISBNSummary struct {
	Added             int      `json:"added"`
	Matched           int      `json:"matched"`
	Invalid           []string `json:"invalid"`
	InvalidOmitted    int      `json:"invalid_omitted,omitempty"`
	Errors            []string `json:"errors,omitempty"`
	ErrorsOmitted     int      `json:"errors_omitted,omitempty"`
	EnrichmentPending bool     `json:"-"`
	WorkLimitDenied   bool     `json:"-"`
}

func (s *ISBNSummary) addError(msg string) {
	s.Errors = appendCapped(s.Errors, &s.ErrorsOmitted, MaxSummaryErrors, msg)
}

// NormalizeISBNImportFormat validates and normalizes the copy format for bulk
// ISBN imports. An empty value defaults to paperback.
func NormalizeISBNImportFormat(raw string) (string, error) {
	f := strings.ToLower(strings.TrimSpace(raw))
	if f == "" {
		return "paperback", nil
	}
	if f == "paperback" || f == "hardcover" {
		return f, nil
	}
	return "", fmt.Errorf("%w: got %q", ErrInvalidFormat, raw)
}

func unwrapISBNToken(raw string) string {
	s := strings.TrimSpace(raw)
	if after, ok := strings.CutPrefix(s, "="); ok {
		s = strings.TrimSpace(after)
	}
	for len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			s = strings.TrimSpace(s[1 : len(s)-1])
			continue
		}
		break
	}
	return s
}

type isbnListParser struct {
	seenValid      map[string]bool
	seenInvalid    map[string]bool
	valid          []string
	invalid        []string
	invalidOmitted int
	tokens         int
	buf            []byte
	overflow       bool
}

func newISBNListParser() *isbnListParser {
	return &isbnListParser{
		seenValid:   make(map[string]bool),
		seenInvalid: make(map[string]bool),
		invalid:     []string{},
	}
}

func (p *isbnListParser) addRune(r rune) {
	if len(p.buf) < maxISBNTokenBytes {
		p.buf = utf8.AppendRune(p.buf, r)
		return
	}
	p.overflow = true
}

func (p *isbnListParser) flush() error {
	if len(p.buf) == 0 && !p.overflow {
		return nil
	}
	tok := unwrapISBNToken(string(p.buf))
	p.buf = p.buf[:0]
	wasOverflow := p.overflow
	p.overflow = false
	if tok == "" && !wasOverflow {
		return nil
	}
	p.tokens++
	if p.tokens > MaxISBNTokens {
		return fmt.Errorf("%w (%d)", ErrTooManyISBNs, MaxISBNTokens)
	}
	if !wasOverflow && p.recordValid(tok) {
		return nil
	}
	if !p.seenInvalid[tok] {
		p.seenInvalid[tok] = true
		p.invalid = appendCapped(p.invalid, &p.invalidOmitted, MaxSummaryInvalid, tok)
	}
	return nil
}

func (p *isbnListParser) recordValid(tok string) bool {
	_, i13, ok := library.NormalizeISBN(tok)
	if !ok {
		return false
	}
	if !p.seenValid[i13] {
		p.seenValid[i13] = true
		p.valid = append(p.valid, i13)
	}
	return true
}

func parseISBNListStream(r io.Reader) ([]string, []string, int, error) {
	br := skipUTF8BOM(r)
	p := newISBNListParser()
	for {
		rn, _, err := br.ReadRune()
		if err == io.EOF {
			if ferr := p.flush(); ferr != nil {
				return nil, nil, 0, ferr
			}
			return p.valid, p.invalid, p.invalidOmitted, nil
		}
		if err != nil {
			return nil, nil, 0, fmt.Errorf("read isbn list: %w", err)
		}
		if unicode.IsSpace(rn) || rn == ',' || rn == ';' {
			if ferr := p.flush(); ferr != nil {
				return nil, nil, 0, ferr
			}
			continue
		}
		p.addRune(rn)
	}
}

// ParseISBNList strips a UTF-8 BOM, splits on newlines/whitespace/commas/semicolons,
// unwraps quoted and Excel ="..." tokens, normalizes via library.NormalizeISBN, and
// deduplicates valid ISBN-13 values and invalid tokens while preserving order.
// Invalid tokens beyond MaxSummaryInvalid are capped.
func ParseISBNList(raw []byte) (valid []string, invalid []string) {
	valid, invalid, _, err := parseISBNListStream(bytes.NewReader(raw))
	if err != nil {
		return nil, []string{}
	}
	return valid, invalid
}

// ImportISBNs idempotently imports bare ISBN-10/13 values as caller-owned copies.
// It matches existing works/editions by ISBN without creating duplicates and
// never performs upstream metadata lookups. A newly added print copy puts an
// unset reading status on TBR (library acquisition seam); matched copies change nothing.
func ImportISBNs(ctx context.Context, store *library.Store, userID, format string, r io.Reader) (*ISBNSummary, error) {
	copyFormat, err := NormalizeISBNImportFormat(format)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	stream, cleanup, err := openBoundedReader(r)
	if err != nil {
		return nil, fmt.Errorf("read isbn list: %w", err)
	}
	defer cleanup()
	valid, invalid, invalidOmitted, err := parseISBNListStream(stream)
	if err != nil {
		return nil, err
	}
	sum := &ISBNSummary{Invalid: invalid, InvalidOmitted: invalidOmitted}
	for _, isbn13 := range valid {
		if err := ctx.Err(); err != nil {
			return sum, err
		}
		if err := importOneISBN(ctx, store, userID, copyFormat, isbn13, sum); err != nil {
			return sum, err
		}
	}
	return sum, nil
}

func importOneISBN(ctx context.Context, store *library.Store, userID, copyFormat, isbn13 string, sum *ISBNSummary) error {
	report := func(_ string, err error) {
		if errors.Is(err, library.ErrWorkLimit) {
			sum.WorkLimitDenied = true
		}
		sum.addError(fmt.Sprintf("%s: %v", isbn13, err))
	}
	// Pass empty userID so catalog matching never touches personal state; the copy seam owns TBR.
	res, err := store.CommitWork(ctx, "", library.CreateWorkInput{
		Title:            library.ISBNPlaceholderTitle(isbn13),
		ISBN:             isbn13,
		Format:           copyFormat,
		EnrichmentStatus: "pending",
	})
	if err != nil {
		return reportOrCancel(ctx, "", err, report)
	}
	sum.EnrichmentPending = sum.EnrichmentPending || res.EnrichmentPending
	_, added, err := store.EnsureOwnedCopies(ctx, userID, res.WorkID, 1, library.CopyInput{
		EditionID: res.EditionID,
		Format:    copyFormat,
		Source:    "isbn_import",
	})
	if err != nil {
		return reportOrCancel(ctx, "", err, report)
	}
	if added {
		sum.Added++
	} else {
		sum.Matched++
	}
	return nil
}
