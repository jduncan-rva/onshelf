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
	"regexp"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/library"
)

var skippedAuthorLinkHosts = []string{
	"amazon.", "goodreads.com", "bookshop.org", "barnesandnoble.com",
	"twitter.com", "x.com", "facebook.com", "instagram.com", "tiktok.com",
	"wikipedia.org", "wikidata.org", "openlibrary.org",
}

type authorMergeMode uint8

const (
	mergeFillMissing       authorMergeMode = iota // Open Library, Hardcover: fill empty fields including Source.
	mergeVerifiedOverride                         // Wikidata-verified profile: non-empty profile/URL fields override OL; Source unchanged.
	mergeFillWithoutSource                        // Unverified direct Wikipedia fallback: fill empty fields; Source unchanged.
)

type authorLookupState struct {
	cand     *library.CandidateAuthor
	matched  bool
	failures []error
}

func (s *authorLookupState) apply(stage string, src *library.CandidateAuthor, err error, mode authorMergeMode) {
	if err != nil && !errors.Is(err, errNotFound) {
		s.failures = append(s.failures, fmt.Errorf("%s: %w", stage, err))
	}
	if src != nil {
		mergeAuthorCandidate(s.cand, src, mode)
		s.matched = true
	}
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

	state := authorLookupState{cand: &library.CandidateAuthor{Name: trimmedName}}

	// Stage 1: Open Library author lookup.
	olCand, err := r.lookupOpenLibraryAuthor(ctx, trimmedName, trimmedKey)
	state.apply("open library author", olCand, err, mergeFillMissing)

	// Stage 2: Wikidata + Wikipedia REST summary (using Wikidata ID from OL when known),
	// or direct Wikipedia title fallback when Open Library lacked a Wikidata ID.
	if state.cand.WikidataID != "" {
		wikiCand, err := r.lookupWikidataAndWikipedia(ctx, state.cand.WikidataID)
		state.apply("wikidata/wikipedia", wikiCand, err, mergeVerifiedOverride)
	} else if trimmedName != "" && (state.cand.Bio == "" || state.cand.PhotoURL == "") {
		wpCand, err := r.lookupWikipediaSummary(ctx, trimmedName)
		state.apply("wikipedia", wpCand, err, mergeFillWithoutSource)
	}

	// Stage 3: Optional Hardcover author lookup fills missing bio or headshot.
	if r.cfg.HardcoverToken != "" && trimmedName != "" && (!state.matched || state.cand.Bio == "" || state.cand.PhotoURL == "") {
		hcCand, err := r.lookupHardcoverAuthor(ctx, trimmedName)
		state.apply("hardcover author", hcCand, err, mergeFillMissing)
	}

	return r.finalizeAuthorLookup(trimmedName, state)
}

func (r *Resolver) finalizeAuthorLookup(name string, state authorLookupState) (*library.CandidateAuthor, error) {
	var partialErr error
	if len(state.failures) > 0 {
		joined := r.redact(fmt.Errorf("author lookup %q: %w", name, errors.Join(state.failures...)))
		if !state.matched {
			return nil, joined
		}
		log.Printf("metadata: partial failure: %v", joined)
		partialErr = joined
	}
	if !state.matched {
		return nil, nil
	}
	state.cand.WikipediaURL = sanitizeExternalURL(state.cand.WikipediaURL)
	state.cand.WebsiteURL = sanitizeExternalURL(state.cand.WebsiteURL)
	state.cand.PhotoURL = sanitizeExternalURL(state.cand.PhotoURL)
	return state.cand, partialErr
}

type openLibraryAuthorProfile struct {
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

func (r *Resolver) lookupOpenLibraryAuthor(ctx context.Context, name, olKey string) (*library.CandidateAuthor, error) {
	base := strings.TrimRight(r.cfg.OpenLibraryBase, "/")
	if olKey == "" && name != "" {
		resolved, err := r.resolveOpenLibraryAuthorKey(ctx, base, name)
		if err != nil {
			return nil, err
		}
		olKey = resolved
	}
	if olKey == "" {
		return nil, nil
	}

	var raw openLibraryAuthorProfile
	if err := r.fetchJSON(ctx, http.MethodGet, base+"/authors/"+olKey+".json", nil, nil, &raw); err != nil {
		return nil, err
	}
	return mapOpenLibraryAuthor(olKey, raw), nil
}

func (r *Resolver) resolveOpenLibraryAuthorKey(ctx context.Context, base, name string) (string, error) {
	target := base + "/search/authors.json?q=" + url.QueryEscape(name) + "&limit=5"
	var payload struct {
		Docs []struct {
			Key  string `json:"key"`
			Name string `json:"name"`
		} `json:"docs"`
	}
	if err := r.fetchJSON(ctx, http.MethodGet, target, nil, nil, &payload); err != nil {
		return "", err
	}
	want := normalizeAuthorMatchKey(name)
	for _, doc := range payload.Docs {
		if normalizeAuthorMatchKey(doc.Name) == want {
			return normalizeOLAuthorKey(doc.Key), nil
		}
	}
	return "", nil
}

func mapOpenLibraryAuthor(olKey string, raw openLibraryAuthorProfile) *library.CandidateAuthor {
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
	return cand
}

type wikidataClaim struct {
	Mainsnak struct {
		Datavalue struct {
			Value any `json:"value"`
		} `json:"datavalue"`
	} `json:"mainsnak"`
}

func (r *Resolver) lookupWikidataAndWikipedia(ctx context.Context, wikidataID string) (*library.CandidateAuthor, error) {
	if !wikidataIDRe.MatchString(wikidataID) {
		return nil, nil
	}
	wdBase := strings.TrimRight(r.cfg.WikidataBase, "/")
	target := wdBase + "/w/api.php?action=wbgetentities&ids=" + url.QueryEscape(wikidataID) + "&props=sitelinks|claims&sitefilter=enwiki&format=json"
	var payload struct {
		Entities map[string]struct {
			Sitelinks struct {
				Enwiki struct {
					Title string `json:"title"`
				} `json:"enwiki"`
			} `json:"sitelinks"`
			Claims map[string][]wikidataClaim `json:"claims"`
		} `json:"entities"`
	}
	if err := r.fetchJSON(ctx, http.MethodGet, target, nil, nil, &payload); err != nil {
		return nil, err
	}
	ent, ok := payload.Entities[wikidataID]
	if !ok {
		return nil, nil
	}
	cand := &library.CandidateAuthor{
		WikidataID: wikidataID,
		WebsiteURL: extractWikidataWebsite(ent.Claims["P856"]),
		Source:     "wikidata",
	}
	var wpErr error
	if title := strings.TrimSpace(ent.Sitelinks.Enwiki.Title); title != "" {
		wp, err := r.lookupWikipediaSummary(ctx, title)
		if err != nil && !errors.Is(err, errNotFound) {
			wpErr = fmt.Errorf("wikipedia: %w", err)
		} else if wp != nil {
			mergeAuthorCandidate(cand, wp, mergeVerifiedOverride)
			cand.Source = "wikipedia"
		}
	}
	if !hasAuthorContent(cand) {
		return nil, wpErr
	}
	return cand, wpErr
}

func extractWikidataWebsite(claims []wikidataClaim) string {
	for _, claim := range claims {
		if s, ok := claim.Mainsnak.Datavalue.Value.(string); ok {
			if safe := sanitizeExternalURL(s); safe != "" {
				return safe
			}
		}
	}
	return ""
}

func hasAuthorContent(cand *library.CandidateAuthor) bool {
	return cand.Bio != "" || cand.ShortDescription != "" || cand.PhotoURL != "" || cand.WikipediaURL != "" || cand.WebsiteURL != ""
}

func (r *Resolver) lookupWikipediaSummary(ctx context.Context, title string) (*library.CandidateAuthor, error) {
	wpBase := strings.TrimRight(r.cfg.WikipediaBase, "/")
	slug := strings.ReplaceAll(strings.TrimSpace(title), " ", "_")
	if slug == "" || slug == "." || slug == ".." {
		return nil, nil
	}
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
		return nil, fmt.Errorf("hardcover graphql errors: %s", r.scrub(strings.Join(msgs, "; ")))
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

func mergeAuthorCandidate(dst, src *library.CandidateAuthor, mode authorMergeMode) {
	override := mode == mergeVerifiedOverride
	mergeStringField(&dst.OpenLibraryAuthorKey, src.OpenLibraryAuthorKey, false)
	mergeStringField(&dst.Bio, src.Bio, override)
	mergeStringField(&dst.ShortDescription, src.ShortDescription, override)
	mergeStringField(&dst.BirthDate, src.BirthDate, false)
	mergeStringField(&dst.DeathDate, src.DeathDate, false)
	mergeStringField(&dst.PhotoURL, src.PhotoURL, override)
	mergeStringField(&dst.WikidataID, src.WikidataID, false)
	mergeStringField(&dst.WikipediaURL, src.WikipediaURL, override)
	mergeStringField(&dst.WebsiteURL, src.WebsiteURL, override)
	if mode == mergeFillMissing {
		mergeStringField(&dst.Source, src.Source, false)
	}
}

func mergeStringField(dst *string, src string, override bool) {
	if src == "" {
		return
	}
	if override || *dst == "" {
		*dst = src
	}
}

var (
	olAuthorKeyRe = regexp.MustCompile(`^OL[0-9]+A$`)
	olWorkKeyRe   = regexp.MustCompile(`^/works/OL[0-9]+W$`)
	wikidataIDRe  = regexp.MustCompile(`^Q[0-9]+$`)
)

// maxAuthorKeys caps Open Library author fetches per ISBN lookup.
const maxAuthorKeys = 5

// normalizeOLAuthorKey returns the bare OL<digits>A key from "OL123A" or "/authors/OL123A", else "".
func normalizeOLAuthorKey(raw string) string {
	k := strings.Trim(strings.TrimPrefix(strings.TrimSpace(raw), "/authors/"), "/")
	if !olAuthorKeyRe.MatchString(k) {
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
