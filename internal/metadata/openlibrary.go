package metadata

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/library"
)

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

func (r *Resolver) Search(ctx context.Context, query string) ([]library.CandidateBook, error) {
	if r.cfg.Disabled || strings.TrimSpace(query) == "" {
		return []library.CandidateBook{}, nil
	}
	out, err := r.searchOpenLibrary(ctx, query, 8)
	if err != nil {
		return nil, r.redact(fmt.Errorf("open library search: %w", err))
	}
	return out, nil
}

func (r *Resolver) lookupOpenLibraryASIN(ctx context.Context, asin string) (*library.CandidateBook, error) {
	docs, err := r.searchOpenLibrary(ctx, "id_amazon:"+asin, 1)
	if err != nil || len(docs) == 0 {
		return nil, err
	}
	return &docs[0], nil
}

func (r *Resolver) searchOpenLibrary(ctx context.Context, query string, limit int) ([]library.CandidateBook, error) {
	params := url.Values{
		"q":      {strings.TrimSpace(query)},
		"limit":  {strconv.Itoa(limit)},
		"fields": {"key,title,author_name,first_publish_year,isbn,number_of_pages_median,cover_i"},
	}
	target := strings.TrimRight(r.cfg.OpenLibraryBase, "/") + "/search.json?" + params.Encode()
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
	if err := r.fetchJSON(ctx, http.MethodGet, target, nil, nil, &payload); err != nil {
		return nil, err
	}
	if payload.Docs == nil {
		return nil, errors.New("open library search response missing docs")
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
			cb.CoverURL = olCoverURL(d.CoverI)
		}
		out = append(out, cb)
	}
	return out, nil
}

// lookupOpenLibraryISBN runs the stages: edition (fatal) -> work (optional) -> authors (optional) -> ISBN cover fallback.
func (r *Resolver) lookupOpenLibraryISBN(ctx context.Context, isbn, i10, i13 string) (*library.CandidateBook, error) {
	base := strings.TrimRight(r.cfg.OpenLibraryBase, "/")
	var ed olEdition
	if err := r.fetchJSON(ctx, http.MethodGet, base+"/isbn/"+url.PathEscape(isbn)+".json", nil, nil, &ed); err != nil {
		return nil, err
	}
	cand := candidateFromOLEdition(&ed, i10, i13)
	authorKeys := make([]string, 0)
	for _, a := range ed.Authors {
		if k := normalizeOLAuthorKey(a.Key); k != "" {
			authorKeys = append(authorKeys, k)
		}
	}
	if len(ed.Works) > 0 && olWorkKeyRe.MatchString(ed.Works[0].Key) {
		cand.OpenLibraryWorkKey = ed.Works[0].Key
		var work olWork
		if err := r.fetchJSON(ctx, http.MethodGet, base+cand.OpenLibraryWorkKey+".json", nil, nil, &work); err != nil {
			log.Printf("metadata: optional open library work %s for isbn %s failed: %v", cand.OpenLibraryWorkKey, i13, r.redact(err))
		} else {
			authorKeys = mergeOLWork(cand, &work, authorKeys)
		}
	}
	if len(authorKeys) > maxAuthorKeys {
		authorKeys = authorKeys[:maxAuthorKeys]
	}
	r.appendOLAuthors(ctx, base, cand, authorKeys, i13)
	if cand.CoverURL == "" && i13 != "" {
		cand.CoverURL = fmt.Sprintf("https://covers.openlibrary.org/b/isbn/%s-L.jpg?default=false", i13)
	}
	return cand, nil
}

// appendOLAuthors resolves optional author names; each failed fetch is logged and skipped.
func (r *Resolver) appendOLAuthors(ctx context.Context, base string, cand *library.CandidateBook, authorKeys []string, i13 string) {
	for _, ak := range authorKeys {
		var author struct {
			Name string `json:"name"`
		}
		if err := r.fetchJSON(ctx, http.MethodGet, base+"/authors/"+ak+".json", nil, nil, &author); err != nil {
			log.Printf("metadata: optional open library author %s for isbn %s failed: %v", ak, i13, r.redact(err))
		} else if author.Name != "" {
			cand.Authors = append(cand.Authors, author.Name)
		}
	}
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
		if k := normalizeOLAuthorKey(wa.Author.Key); k != "" {
			authorKeys = append(authorKeys, k)
		}
	}
	return authorKeys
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
