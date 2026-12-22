package metadata

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/library"
)

var skippedAuthorLinkHosts = []string{
	"amazon.", "goodreads.com", "bookshop.org", "barnesandnoble.com",
	"twitter.com", "x.com", "facebook.com", "instagram.com", "tiktok.com",
	"wikipedia.org", "wikidata.org", "openlibrary.org",
}

// LookupAuthor resolves an author profile through Open Library -> Wikidata/Wikipedia -> optional Hardcover.
// Returns (nil, nil) on a genuine no-match.
func (r *Resolver) LookupAuthor(ctx context.Context, name, olKey string) (*library.CandidateAuthor, error) {
	if r.cfg.Disabled {
		return nil, nil
	}
	trimmedName := strings.TrimSpace(name)
	trimmedKey := normalizeOLAuthorKey(olKey)
	if trimmedName == "" && trimmedKey == "" {
		return nil, nil
	}

	var failures []error
	cand := &library.CandidateAuthor{Name: trimmedName}
	matched := false

	// Stage 1: Open Library author lookup.
	olCand, err := r.lookupOpenLibraryAuthor(ctx, trimmedName, trimmedKey)
	if err != nil {
		if !errors.Is(err, errNotFound) {
			failures = append(failures, fmt.Errorf("open library author: %w", err))
		}
	} else if olCand != nil {
		mergeAuthor(cand, olCand)
		matched = true
	}

	// Stage 2: Wikidata + Wikipedia REST summary (using Wikidata ID from OL when known).
	if cand.WikidataID != "" {
		wikiCand, err := r.lookupWikidataAndWikipedia(ctx, cand.WikidataID)
		if err != nil {
			if !errors.Is(err, errNotFound) {
				failures = append(failures, fmt.Errorf("wikidata/wikipedia: %w", err))
			}
		} else if wikiCand != nil {
			// Prefer Wikipedia's clean extract/description/portrait over raw OL markdown.
			if wikiCand.Bio != "" {
				cand.Bio = wikiCand.Bio
			}
			if wikiCand.ShortDescription != "" {
				cand.ShortDescription = wikiCand.ShortDescription
			}
			if wikiCand.PhotoURL != "" {
				cand.PhotoURL = wikiCand.PhotoURL
			}
			if wikiCand.WikipediaURL != "" {
				cand.WikipediaURL = wikiCand.WikipediaURL
			}
			if wikiCand.WebsiteURL != "" {
				cand.WebsiteURL = wikiCand.WebsiteURL
			}
			matched = true
		}
	} else if trimmedName != "" && (cand.Bio == "" || cand.PhotoURL == "") {
		// Fallback directly to Wikipedia title lookup when Open Library lacked a Wikidata ID.
		wpCand, err := r.lookupWikipediaSummary(ctx, trimmedName)
		if err != nil {
			if !errors.Is(err, errNotFound) {
				failures = append(failures, fmt.Errorf("wikipedia: %w", err))
			}
		} else if wpCand != nil {
			if cand.Bio == "" && wpCand.Bio != "" {
				cand.Bio = wpCand.Bio
			}
			if cand.ShortDescription == "" && wpCand.ShortDescription != "" {
				cand.ShortDescription = wpCand.ShortDescription
			}
			if cand.PhotoURL == "" && wpCand.PhotoURL != "" {
				cand.PhotoURL = wpCand.PhotoURL
			}
			if cand.WikipediaURL == "" && wpCand.WikipediaURL != "" {
				cand.WikipediaURL = wpCand.WikipediaURL
			}
			matched = true
		}
	}

	// Stage 3: Optional Hardcover author lookup fills missing bio or headshot.
	if r.cfg.HardcoverToken != "" && trimmedName != "" && (!matched || cand.Bio == "" || cand.PhotoURL == "") {
		hcCand, err := r.lookupHardcoverAuthor(ctx, trimmedName)
		switch {
		case err != nil && matched:
			log.Printf("metadata: hardcover author lookup failed for %q: %v", trimmedName, r.redact(err))
		case err != nil:
			failures = append(failures, fmt.Errorf("hardcover author: %w", err))
		case hcCand != nil:
			mergeAuthor(cand, hcCand)
			matched = true
		}
	}

	if !matched {
		if len(failures) > 0 {
			return nil, r.redact(fmt.Errorf("author lookup %q: %w", trimmedName, errors.Join(failures...)))
		}
		return nil, nil
	}
	cand.WikipediaURL = sanitizeExternalURL(cand.WikipediaURL)
	cand.WebsiteURL = sanitizeExternalURL(cand.WebsiteURL)
	cand.PhotoURL = sanitizeExternalURL(cand.PhotoURL)
	return cand, nil
}

func (r *Resolver) lookupOpenLibraryAuthor(ctx context.Context, name, olKey string) (*library.CandidateAuthor, error) {
	base := strings.TrimRight(r.cfg.OpenLibraryBase, "/")
	if olKey == "" && name != "" {
		target := base + "/search/authors.json?q=" + url.QueryEscape(name) + "&limit=5"
		var payload struct {
			Docs []struct {
				Key  string `json:"key"`
				Name string `json:"name"`
			} `json:"docs"`
		}
		if err := r.fetchJSON(ctx, http.MethodGet, target, nil, nil, &payload); err != nil {
			return nil, err
		}
		want := normalizeAuthorMatchKey(name)
		for _, doc := range payload.Docs {
			if normalizeAuthorMatchKey(doc.Name) == want {
				olKey = normalizeOLAuthorKey(doc.Key)
				break
			}
		}
	}
	if olKey == "" {
		return nil, nil
	}

	var raw struct {
		Name      string `json:"name"`
		Bio       any    `json:"bio"`
		BirthDate string `json:"birth_date"`
		DeathDate string `json:"death_date"`
		Photos    []int  `json:"photos"`
		Links     []struct {
			Title string `json:"title"`
			URL   string `json:"url"`
		} `json:"links"`
		RemoteIDs struct {
			Wikidata string `json:"wikidata"`
		} `json:"remote_ids"`
	}
	if err := r.fetchJSON(ctx, http.MethodGet, base+"/authors/"+url.PathEscape(olKey)+".json", nil, nil, &raw); err != nil {
		return nil, err
	}
	cand := &library.CandidateAuthor{
		Name:                 strings.TrimSpace(raw.Name),
		OpenLibraryAuthorKey: olKey,
		Bio:                  extractOLDescription(raw.Bio),
		BirthDate:            strings.TrimSpace(raw.BirthDate),
		DeathDate:            strings.TrimSpace(raw.DeathDate),
		WikidataID:           strings.TrimSpace(raw.RemoteIDs.Wikidata),
		Source:               "openlibrary",
	}
	for _, id := range raw.Photos {
		if id > 0 {
			cand.PhotoURL = fmt.Sprintf("https://covers.openlibrary.org/a/id/%d-M.jpg?default=false", id)
			break
		}
	}
	for _, link := range raw.Links {
		safe := sanitizeExternalURL(link.URL)
		if safe != "" && !isSkippedAuthorLink(safe) {
			cand.WebsiteURL = safe
			break
		}
	}
	return cand, nil
}

func (r *Resolver) lookupWikidataAndWikipedia(ctx context.Context, wikidataID string) (*library.CandidateAuthor, error) {
	wdBase := strings.TrimRight(r.cfg.WikidataBase, "/")
	target := wdBase + "/w/api.php?action=wbgetentities&ids=" + url.QueryEscape(wikidataID) + "&props=sitelinks|claims&sitefilter=enwiki&format=json"
	var payload struct {
		Entities map[string]struct {
			Sitelinks struct {
				Enwiki struct {
					Title string `json:"title"`
				} `json:"enwiki"`
			} `json:"sitelinks"`
			Claims map[string][]struct {
				Mainsnak struct {
					Datavalue struct {
						Value any `json:"value"`
					} `json:"datavalue"`
				} `json:"mainsnak"`
			} `json:"claims"`
		} `json:"entities"`
	}
	if err := r.fetchJSON(ctx, http.MethodGet, target, nil, nil, &payload); err != nil {
		return nil, err
	}
	ent, ok := payload.Entities[wikidataID]
	if !ok {
		return nil, nil
	}
	cand := &library.CandidateAuthor{WikidataID: wikidataID, Source: "wikidata"}
	for _, claim := range ent.Claims["P856"] {
		if s, ok := claim.Mainsnak.Datavalue.Value.(string); ok {
			if safe := sanitizeExternalURL(s); safe != "" {
				cand.WebsiteURL = safe
				break
			}
		}
	}
	if title := strings.TrimSpace(ent.Sitelinks.Enwiki.Title); title != "" {
		wp, err := r.lookupWikipediaSummary(ctx, title)
		if err != nil && !errors.Is(err, errNotFound) {
			if cand.WebsiteURL == "" {
				return nil, err
			}
		} else if wp != nil {
			cand.Bio = wp.Bio
			cand.ShortDescription = wp.ShortDescription
			cand.PhotoURL = wp.PhotoURL
			cand.WikipediaURL = wp.WikipediaURL
			cand.Source = "wikipedia"
		}
	}
	if cand.Bio == "" && cand.ShortDescription == "" && cand.PhotoURL == "" && cand.WikipediaURL == "" && cand.WebsiteURL == "" {
		return nil, nil
	}
	return cand, nil
}

func (r *Resolver) lookupWikipediaSummary(ctx context.Context, title string) (*library.CandidateAuthor, error) {
	wpBase := strings.TrimRight(r.cfg.WikipediaBase, "/")
	slug := strings.ReplaceAll(strings.TrimSpace(title), " ", "_")
	target := wpBase + "/api/rest_v1/page/summary/" + url.PathEscape(slug)
	var raw struct {
		Type        string `json:"type"`
		Description string `json:"description"`
		Extract     string `json:"extract"`
		Thumbnail   *struct {
			Source string `json:"source"`
		} `json:"thumbnail"`
		ContentURLs struct {
			Mobile struct {
				Page string `json:"page"`
			} `json:"mobile"`
			Desktop struct {
				Page string `json:"page"`
			} `json:"desktop"`
		} `json:"content_urls"`
	}
	if err := r.fetchJSON(ctx, http.MethodGet, target, nil, nil, &raw); err != nil {
		return nil, err
	}
	if raw.Type == "disambiguation" {
		return nil, nil
	}
	cand := &library.CandidateAuthor{
		ShortDescription: strings.TrimSpace(raw.Description),
		Bio:              strings.TrimSpace(raw.Extract),
		WikipediaURL:     sanitizeExternalURL(raw.ContentURLs.Mobile.Page),
		Source:           "wikipedia",
	}
	if cand.WikipediaURL == "" {
		cand.WikipediaURL = sanitizeExternalURL(raw.ContentURLs.Desktop.Page)
	}
	if raw.Thumbnail != nil {
		cand.PhotoURL = sanitizeExternalURL(raw.Thumbnail.Source)
	}
	if cand.Bio == "" && cand.ShortDescription == "" && cand.PhotoURL == "" && cand.WikipediaURL == "" {
		return nil, nil
	}
	return cand, nil
}

func (r *Resolver) lookupHardcoverAuthor(ctx context.Context, name string) (*library.CandidateAuthor, error) {
	query := `query($name: String!) { authors(where: {name: {_ilike: $name}}, limit: 1) { name bio image { url } } }`
	body, err := json.Marshal(map[string]any{
		"query":     query,
		"variables": map[string]any{"name": name},
	})
	if err != nil {
		return nil, err
	}
	headers := map[string]string{
		"Authorization": "Bearer " + r.cfg.HardcoverToken,
		"Content-Type":  "application/json",
	}
	var payload struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
		Data struct {
			Authors []struct {
				Name  string `json:"name"`
				Bio   string `json:"bio"`
				Image *struct {
					URL string `json:"url"`
				} `json:"image"`
			} `json:"authors"`
		} `json:"data"`
	}
	if err := r.fetchJSON(ctx, http.MethodPost, r.cfg.HardcoverURL, bytes.NewReader(body), headers, &payload); err != nil {
		return nil, err
	}
	if len(payload.Errors) > 0 {
		msgs := make([]string, 0, len(payload.Errors))
		for _, e := range payload.Errors {
			msgs = append(msgs, e.Message)
		}
		return nil, fmt.Errorf("hardcover graphql errors: %s", strings.Join(msgs, "; "))
	}
	if len(payload.Data.Authors) == 0 {
		return nil, nil
	}
	a := payload.Data.Authors[0]
	if normalizeAuthorMatchKey(a.Name) != normalizeAuthorMatchKey(name) {
		return nil, nil
	}
	cand := &library.CandidateAuthor{
		Name:   strings.TrimSpace(a.Name),
		Bio:    strings.TrimSpace(a.Bio),
		Source: "hardcover",
	}
	if a.Image != nil {
		cand.PhotoURL = sanitizeExternalURL(a.Image.URL)
	}
	return cand, nil
}

func mergeAuthor(dst, src *library.CandidateAuthor) {
	if dst.OpenLibraryAuthorKey == "" {
		dst.OpenLibraryAuthorKey = src.OpenLibraryAuthorKey
	}
	if dst.Bio == "" {
		dst.Bio = src.Bio
	}
	if dst.ShortDescription == "" {
		dst.ShortDescription = src.ShortDescription
	}
	if dst.BirthDate == "" {
		dst.BirthDate = src.BirthDate
	}
	if dst.DeathDate == "" {
		dst.DeathDate = src.DeathDate
	}
	if dst.PhotoURL == "" {
		dst.PhotoURL = src.PhotoURL
	}
	if dst.WikidataID == "" {
		dst.WikidataID = src.WikidataID
	}
	if dst.WikipediaURL == "" {
		dst.WikipediaURL = src.WikipediaURL
	}
	if dst.WebsiteURL == "" {
		dst.WebsiteURL = src.WebsiteURL
	}
	if dst.Source == "" {
		dst.Source = src.Source
	}
}

func normalizeOLAuthorKey(raw string) string {
	k := strings.TrimSpace(raw)
	k = strings.TrimPrefix(k, "/authors/")
	k = strings.Trim(k, "/")
	if !strings.HasPrefix(k, "OL") || !strings.HasSuffix(k, "A") {
		return ""
	}
	return k
}

func normalizeAuthorMatchKey(raw string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(raw))), " ")
}

func sanitizeExternalURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return ""
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return ""
	}
	if u.Host == "" {
		return ""
	}
	return u.String()
}

func isSkippedAuthorLink(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return true
	}
	host := strings.ToLower(u.Hostname())
	for _, skip := range skippedAuthorLinkHosts {
		if strings.Contains(host, skip) {
			return true
		}
	}
	return false
}
