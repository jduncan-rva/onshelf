package metadata

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/library"
)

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
	if err := r.fetchJSON(ctx, http.MethodGet, u, nil, nil, &payload); err != nil {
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
