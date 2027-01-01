package metadata

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/library"
)

const (
	maxHardcoverGenres = 5
	hcBookFields       = `id title description release_year cached_tags image { url } book_series(limit: 1) { position series { name } }`
)

type hcContribution struct {
	Author *struct {
		Name string `json:"name"`
	} `json:"author"`
}

type hcEdition struct {
	ISBN10 string `json:"isbn_10"`
	ISBN13 string `json:"isbn_13"`
	Book   hcBook `json:"book"`
}

type hcBook struct {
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
	Contributions []hcContribution `json:"contributions"`
}

func (r *Resolver) lookupHardcoverISBN(ctx context.Context, isbn string) (*library.CandidateBook, error) {
	query := `query($isbn: String!) { editions(where: {isbn_13: {_eq: $isbn}}, limit: 1) { book { pages ` + hcBookFields + ` } } }`
	ed, err := r.lookupHardcoverEdition(ctx, query, map[string]any{"isbn": isbn})
	if err != nil || ed == nil {
		return nil, err
	}
	return candidateFromHardcover(&ed.Book), nil
}

func (r *Resolver) lookupHardcoverASIN(ctx context.Context, asin string) (*library.CandidateBook, error) {
	query := `query($asin: String!) { editions(where: {asin: {_eq: $asin}}, limit: 1) { isbn_10 isbn_13 book { pages ` + hcBookFields + ` contributions { author { name } } } } }`
	ed, err := r.lookupHardcoverEdition(ctx, query, map[string]any{"asin": asin})
	if err != nil || ed == nil {
		return nil, err
	}
	cand := candidateFromHardcover(&ed.Book)
	for _, raw := range []string{ed.ISBN13, ed.ISBN10} {
		if a, b, ok := library.NormalizeISBN(raw); ok {
			if cand.ISBN10 == "" {
				cand.ISBN10 = a
			}
			if cand.ISBN13 == "" {
				cand.ISBN13 = b
			}
		}
	}
	return cand, nil
}

// LookupHardcoverFallback resolves a Hardcover book when the primary lookup
// produced no Hardcover match: first by valid ASIN, then by strict exact
// normalized title and contributor-author match. Book-level PageCount is
// cleared so callers never persist another edition's page count onto an
// ISBN-bearing lookup edition.
func (r *Resolver) LookupHardcoverFallback(ctx context.Context, asin, title, author string) (*library.CandidateBook, error) {
	if r.cfg.Disabled || r.cfg.HardcoverToken == "" {
		return nil, nil
	}
	if normASIN, ok := library.NormalizeASIN(asin); ok {
		cand, err := r.lookupHardcoverASIN(ctx, normASIN)
		if err != nil {
			return nil, r.redact(err)
		}
		if cand != nil {
			cand.PageCount = nil
			return cand, nil
		}
	}
	cand, err := r.lookupHardcoverTitleAuthor(ctx, title, author)
	if err != nil {
		return nil, r.redact(err)
	}
	if cand != nil {
		cand.PageCount = nil
	}
	return cand, nil
}

func (r *Resolver) lookupHardcoverTitleAuthor(ctx context.Context, title, author string) (*library.CandidateBook, error) {
	normTitle := library.NormalizeText(title)
	normAuthor := library.NormalizeText(author)
	if normTitle == "" || normAuthor == "" {
		return nil, nil
	}
	query := `query($title: String!) { books(where: {title: {_ilike: $title}}, limit: 20) { ` + hcBookFields + ` contributions { author { name } } } }`
	var data struct {
		Books *[]hcBook `json:"books"`
	}
	if err := r.queryHardcover(ctx, query, map[string]any{"title": strings.TrimSpace(title)}, &data); err != nil {
		return nil, err
	}
	if data.Books == nil {
		return nil, errors.New("hardcover response missing books")
	}
	match := selectHardcoverBookMatch(*data.Books, normTitle, normAuthor)
	if match == nil {
		return nil, nil
	}
	return candidateFromHardcover(match), nil
}

func selectHardcoverBookMatch(books []hcBook, normTitle, normAuthor string) *hcBook {
	var match *hcBook
	for i := range books {
		b := &books[i]
		if library.NormalizeText(b.Title) != normTitle {
			continue
		}
		if !hasNormalizedAuthor(b.Contributions, normAuthor) {
			continue
		}
		if match == nil {
			match = b
			continue
		}
		if b.ID == 0 || match.ID == 0 || b.ID != match.ID {
			return nil
		}
	}
	return match
}

func hasNormalizedAuthor(contributions []hcContribution, normAuthor string) bool {
	for _, c := range contributions {
		if c.Author != nil && library.NormalizeText(c.Author.Name) == normAuthor {
			return true
		}
	}
	return false
}

func (r *Resolver) lookupHardcoverEdition(ctx context.Context, query string, variables map[string]any) (*hcEdition, error) {
	var data struct {
		Editions *[]hcEdition `json:"editions"`
	}
	if err := r.queryHardcover(ctx, query, variables, &data); err != nil {
		return nil, err
	}
	if data.Editions == nil {
		return nil, errors.New("hardcover response missing editions")
	}
	if len(*data.Editions) == 0 {
		return nil, nil
	}
	return &(*data.Editions)[0], nil
}

func (r *Resolver) queryHardcover(ctx context.Context, query string, variables map[string]any, data any) error {
	body, err := json.Marshal(map[string]any{
		"query":     query,
		"variables": variables,
	})
	if err != nil {
		return err
	}
	headers := map[string]string{
		"Authorization": "Bearer " + r.cfg.HardcoverToken,
		"Content-Type":  "application/json",
	}
	var payload struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
		Data json.RawMessage `json:"data"`
	}
	if err := r.fetchJSON(ctx, http.MethodPost, r.cfg.HardcoverURL, bytes.NewReader(body), headers, &payload); err != nil {
		return err
	}
	if len(payload.Errors) > 0 {
		msgs := make([]string, 0, len(payload.Errors))
		for _, e := range payload.Errors {
			msgs = append(msgs, e.Message)
		}
		return fmt.Errorf("hardcover graphql errors: %s", r.scrub(strings.Join(msgs, "; ")))
	}
	if len(payload.Data) > 0 {
		if err := json.Unmarshal(payload.Data, data); err != nil {
			return fmt.Errorf("decode hardcover data: %s", r.scrub(err.Error()))
		}
	}
	return nil
}

func candidateFromHardcover(b *hcBook) *library.CandidateBook {
	cand := &library.CandidateBook{
		Title:           b.Title,
		Authors:         extractHardcoverAuthors(b.Contributions),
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
	return cand
}

func extractHardcoverAuthors(contributions []hcContribution) []string {
	if len(contributions) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(contributions))
	var authors []string
	for _, c := range contributions {
		if c.Author == nil {
			continue
		}
		name := strings.TrimSpace(c.Author.Name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		authors = append(authors, name)
	}
	return authors
}

func extractHardcoverGenres(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var grouped map[string][]struct {
		Tag string `json:"tag"`
	}
	if err := json.Unmarshal(raw, &grouped); err != nil {
		return nil
	}
	items := grouped["Genre"]
	if len(items) == 0 {
		return nil
	}
	tags := make([]string, 0, min(len(items), maxHardcoverGenres))
	for _, item := range items {
		t := strings.TrimSpace(item.Tag)
		if t == "" {
			continue
		}
		tags = append(tags, t)
		if len(tags) >= maxHardcoverGenres {
			break
		}
	}
	return cleanSubjects(tags)
}

func mergeHardcover(cand, hc *library.CandidateBook) *library.CandidateBook {
	if cand == nil {
		return hc
	}
	if cand.SeriesName == "" && hc.SeriesName != "" {
		cand.SeriesName = hc.SeriesName
		cand.SeriesPosition = hc.SeriesPosition
	}
	if cand.HardcoverBookID == nil && hc.HardcoverBookID != nil {
		cand.HardcoverBookID = hc.HardcoverBookID
	}
	cand.CoverURL = firstNonEmpty(cand.CoverURL, hc.CoverURL)
	cand.Description = firstNonEmpty(cand.Description, hc.Description)
	if len(hc.Genres) > 0 {
		cand.Genres = hc.Genres
	}
	if len(cand.Authors) == 0 && len(hc.Authors) > 0 {
		cand.Authors = hc.Authors
	}
	cand.ISBN10 = firstNonEmpty(cand.ISBN10, hc.ISBN10)
	cand.ISBN13 = firstNonEmpty(cand.ISBN13, hc.ISBN13)
	return cand
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
