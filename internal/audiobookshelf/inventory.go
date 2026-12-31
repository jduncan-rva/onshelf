package audiobookshelf

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/library"
)

const (
	inventoryPageSize     = 100
	maxInventoryLibraries = 100
	maxInventoryItems     = 50000
	maxInventoryPages     = maxInventoryItems / inventoryPageSize
)

type inventoryLibrary struct {
	ID        string `json:"id"`
	MediaType string `json:"mediaType"`
}

type inventoryItem struct {
	ID        string `json:"id"`
	LibraryID string `json:"libraryId"`
	*ItemResponse
}

type inventoryPage struct {
	Results        []inventoryItem `json:"results"`
	Total          *int            `json:"total"`
	Limit          *int            `json:"limit"`
	Page           *int            `json:"page"`
	MediaType      string          `json:"mediaType"`
	CollapseSeries bool            `json:"collapseseries"`
}

func invalidInventory() error {
	return &UpstreamError{Message: "audiobookshelf returned invalid or incomplete inventory"}
}

// FetchInventory returns only complete, validated observations from the linked account.
func (c *Client) FetchInventory(ctx context.Context, serverURL, token string) ([]library.AudiobookInventoryItem, error) {
	base, err := c.ValidateBaseURL(serverURL)
	if err != nil {
		return nil, err
	}
	var response struct {
		Libraries []inventoryLibrary `json:"libraries"`
	}
	if err := c.getJSON(ctx, base, "/api/libraries", token, &response); err != nil {
		return nil, err
	}
	if response.Libraries == nil || len(response.Libraries) > maxInventoryLibraries {
		return nil, invalidInventory()
	}

	seenLibraries := make(map[string]bool)
	seenItems := make(map[string]bool)
	var items []library.AudiobookInventoryItem
	for _, lib := range response.Libraries {
		if !safeABSIdentifier(lib.ID) || seenLibraries[lib.ID] {
			return nil, invalidInventory()
		}
		seenLibraries[lib.ID] = true
		switch lib.MediaType {
		case "podcast":
			continue
		case "book":
			observed, err := c.fetchLibraryInventory(ctx, base, token, lib.ID, seenItems)
			if err != nil {
				return nil, err
			}
			items = append(items, observed...)
		default:
			return nil, invalidInventory()
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

// fetchLibraryInventory walks the library twice and requires identical ID
// sequences. Offset pages are not a snapshot: an upstream add/remove between
// page requests can shift a still-visible item across a page boundary with
// totals and page lengths unchanged, so a single walk can silently omit it.
func (c *Client) fetchLibraryInventory(ctx context.Context, base, token, id string, seen map[string]bool) ([]library.AudiobookInventoryItem, error) {
	budget := maxInventoryItems - len(seen)
	first, err := c.walkLibraryInventory(ctx, base, token, id, budget)
	if err != nil {
		return nil, err
	}
	confirm, err := c.walkLibraryInventory(ctx, base, token, id, budget)
	if err != nil {
		return nil, err
	}
	if len(first) != len(confirm) {
		return nil, invalidInventory()
	}
	for i := range first {
		if first[i].ID != confirm[i].ID {
			return nil, invalidInventory()
		}
	}
	return inventoryPageItems(base, id, first, seen)
}

func (c *Client) walkLibraryInventory(ctx context.Context, base, token, id string, budget int) ([]inventoryItem, error) {
	var items []inventoryItem
	total := -1
	for page := 0; page < maxInventoryPages; page++ {
		endpoint := fmt.Sprintf("/api/libraries/%s/items?limit=%d&page=%d&minified=1&sort=id", id, inventoryPageSize, page)
		var response inventoryPage
		if err := c.getJSON(ctx, base, endpoint, token, &response); err != nil {
			return nil, err
		}
		if !response.valid(page, total) || len(items)+len(response.Results) > budget {
			return nil, invalidInventory()
		}
		total = *response.Total
		items = append(items, response.Results...)
		if (page+1)*inventoryPageSize >= total {
			return items, nil
		}
	}
	return nil, invalidInventory()
}

func (p inventoryPage) valid(page, total int) bool {
	if p.Results == nil || p.Total == nil || p.Limit == nil || p.Page == nil {
		return false
	}
	if *p.Total < 0 || *p.Total > maxInventoryItems || *p.Limit != inventoryPageSize || *p.Page != page {
		return false
	}
	if p.CollapseSeries || (p.MediaType != "" && p.MediaType != "book") {
		return false
	}
	if total >= 0 && total != *p.Total {
		return false
	}
	return len(p.Results) == min(inventoryPageSize, *p.Total-page*inventoryPageSize)
}

func inventoryPageItems(base, libraryID string, results []inventoryItem, seen map[string]bool) ([]library.AudiobookInventoryItem, error) {
	var items []library.AudiobookInventoryItem
	for _, item := range results {
		if !item.validIdentity(libraryID) || seen[item.ID] {
			return nil, invalidInventory()
		}
		seen[item.ID] = true
		if item.MediaType == "podcast" {
			continue
		}
		if item.MediaType != "book" {
			return nil, invalidInventory()
		}
		include, err := classifyInventoryBook(item.ItemResponse)
		if err != nil {
			return nil, err
		}
		if !include {
			continue
		}
		items = append(items, library.AudiobookInventoryItem{
			Title:   strings.TrimSpace(item.Media.Metadata.Title),
			Author:  item.PrimaryAuthor(),
			ISBN:    item.Media.Metadata.ISBN,
			ASIN:    item.Media.Metadata.ASIN,
			ItemURL: base + "/item/" + item.ID,
			Series:  item.Series(),
		})
	}
	return items, nil
}

// classifyInventoryBook distinguishes positive audiobook items from explicitly
// non-audio books and rejects books missing enough media data to classify.
func classifyInventoryBook(item *ItemResponse) (bool, error) {
	if strings.TrimSpace(item.Media.Metadata.Title) == "" || !validAudioFields(item.Media) {
		return false, invalidInventory()
	}
	if item.hasAudio(ProgressEntry{}) {
		return true, nil
	}
	if item.IsEbookOnly(ProgressEntry{}) {
		return false, nil
	}
	return false, invalidInventory()
}

// Counts and durations are nonnegative; audio lists must contain objects, not
// null values or unrelated scalar data masquerading as audio.
func validAudioFields(media ItemMedia) bool {
	if media.Duration < 0 || (media.NumAudioFiles != nil && *media.NumAudioFiles < 0) || (media.NumTracks != nil && *media.NumTracks < 0) {
		return false
	}
	for _, list := range [][]json.RawMessage{media.AudioFiles, media.Tracks} {
		for _, raw := range list {
			if value := bytes.TrimSpace(raw); len(value) == 0 || value[0] != '{' {
				return false
			}
		}
	}
	return true
}

func (item inventoryItem) validIdentity(libraryID string) bool {
	return safeABSIdentifier(item.ID) && item.ItemResponse != nil &&
		(item.LibraryID == "" || item.LibraryID == libraryID)
}
