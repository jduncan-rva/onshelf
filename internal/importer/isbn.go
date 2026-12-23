package importer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"

	"github.com/jduncan-rva/onshelf/internal/library"
)

// ErrInvalidFormat is returned when a bulk ISBN import format is not paperback or hardcover.
var ErrInvalidFormat = errors.New("format must be paperback or hardcover")

// ISBNSummary reports the outcome of a bulk ISBN import.
type ISBNSummary struct {
	Added             int      `json:"added"`
	Matched           int      `json:"matched"`
	Invalid           []string `json:"invalid"`
	Errors            []string `json:"errors,omitempty"`
	EnrichmentPending bool     `json:"-"`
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

// ParseISBNList strips a UTF-8 BOM, splits on newlines/whitespace/commas/semicolons,
// unwraps quoted and Excel ="..." tokens, normalizes via library.NormalizeISBN, and
// deduplicates valid ISBN-13 values and invalid tokens while preserving order.
func ParseISBNList(raw []byte) (valid []string, invalid []string) {
	text := string(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}))
	fields := strings.FieldsFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || r == ',' || r == ';'
	})
	seenValid := make(map[string]bool)
	seenInvalid := make(map[string]bool)
	invalid = []string{}
	for _, f := range fields {
		tok := unwrapISBNToken(f)
		if tok == "" {
			continue
		}
		if _, i13, ok := library.NormalizeISBN(tok); ok {
			if !seenValid[i13] {
				seenValid[i13] = true
				valid = append(valid, i13)
			}
			continue
		}
		if !seenInvalid[tok] {
			seenInvalid[tok] = true
			invalid = append(invalid, tok)
		}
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
	raw, err := io.ReadAll(io.LimitReader(r, MaxCSVBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read isbn list: %w", err)
	}
	if len(raw) > MaxCSVBytes {
		return nil, ErrCSVTooLarge
	}
	valid, invalid := ParseISBNList(raw)
	sum := &ISBNSummary{Invalid: invalid}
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
		sum.Errors = append(sum.Errors, fmt.Sprintf("%s: %v", isbn13, err))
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
