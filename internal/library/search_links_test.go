package library

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/db"
)

func TestHouseholdSearchLinks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "search-links.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	s := NewStore(conn, filepath.Join(dir, "covers"))
	ctx := context.Background()

	// Empty default (non-nil empty slice).
	initial, err := s.ListHouseholdSearchLinks(ctx)
	if err != nil {
		t.Fatalf("list initial: %v", err)
	}
	if initial == nil || len(initial) != 0 {
		t.Fatalf("expected non-nil empty slice, got %#v", initial)
	}

	// Round-trip persistence, trimming, and ordering.
	input := []HouseholdSearchLink{
		{
			Label:       "  Wake County (Southeast Regional)  ",
			URLTemplate: "  https://catalog.wake.gov/Search/Results?join=AND&bool0%5B%5D=AND&lookfor0%5B%5D={query}&type0%5B%5D=Keyword&filter%5B%5D=availability_toggle_catalog%3A%22Entire%20Collection%22&filter%5B%5D=available_at_catalog%3A%22Southeast%20Regional%22  ",
			CopyISBN:    true,
		},
		{
			Label:       "Libby",
			URLTemplate: "https://libbyapp.com/search/wake/search/query-{title}%20{author}/page-1",
			OwnedOnly:   true,
		},
		{
			Label:       "Local Catalog",
			URLTemplate: "http://catalog.local:8080/isbn/{isbn}",
		},
	}
	saved, err := s.SetHouseholdSearchLinks(ctx, input)
	if err != nil {
		t.Fatalf("save links: %v", err)
	}
	want := []HouseholdSearchLink{
		{
			Label:       "Wake County (Southeast Regional)",
			URLTemplate: "https://catalog.wake.gov/Search/Results?join=AND&bool0%5B%5D=AND&lookfor0%5B%5D={query}&type0%5B%5D=Keyword&filter%5B%5D=availability_toggle_catalog%3A%22Entire%20Collection%22&filter%5B%5D=available_at_catalog%3A%22Southeast%20Regional%22",
			CopyISBN:    true,
		},
		{
			Label:       "Libby",
			URLTemplate: "https://libbyapp.com/search/wake/search/query-{title}%20{author}/page-1",
			OwnedOnly:   true,
		},
		{
			Label:       "Local Catalog",
			URLTemplate: "http://catalog.local:8080/isbn/{isbn}",
		},
	}
	if !reflect.DeepEqual(saved, want) {
		t.Fatalf("saved mismatch:\ngot:  %#v\nwant: %#v", saved, want)
	}

	got, err := s.ListHouseholdSearchLinks(ctx)
	if err != nil {
		t.Fatalf("list saved: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("list mismatch:\ngot:  %#v\nwant: %#v", got, want)
	}

	// Reorder and replace up to the 5-link cap.
	five := []HouseholdSearchLink{
		{Label: "Five", URLTemplate: "https://example.com/5?q={query}"},
		{Label: "Four", URLTemplate: "https://example.com/4?q={title}"},
		{Label: "Three", URLTemplate: "https://example.com/3?q={author}"},
		{Label: "Two", URLTemplate: "https://example.com/2?q={isbn}"},
		{Label: "One", URLTemplate: "https://example.com/1?q={query}"},
	}
	if _, err := s.SetHouseholdSearchLinks(ctx, five); err != nil {
		t.Fatalf("save five: %v", err)
	}
	got, err = s.ListHouseholdSearchLinks(ctx)
	if err != nil || !reflect.DeepEqual(got, five) {
		t.Fatalf("expected 5 links in order, got %#v (err=%v)", got, err)
	}

	// Over the 5-link cap is rejected without modifying stored links.
	six := append(append([]HouseholdSearchLink{}, five...), HouseholdSearchLink{
		Label:       "Six",
		URLTemplate: "https://example.com/6?q={query}",
	})
	if _, err := s.SetHouseholdSearchLinks(ctx, six); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for 6 links, got %v", err)
	}
	got, err = s.ListHouseholdSearchLinks(ctx)
	if err != nil || !reflect.DeepEqual(got, five) {
		t.Fatalf("failed replace should preserve existing links, got %#v (err=%v)", got, err)
	}

	// Validation rejections leave stored links untouched.
	invalidCases := []struct {
		name  string
		links []HouseholdSearchLink
	}{
		{name: "empty label", links: []HouseholdSearchLink{{Label: "", URLTemplate: "https://example.com?q={query}"}}},
		{name: "whitespace label", links: []HouseholdSearchLink{{Label: "   \t ", URLTemplate: "https://example.com?q={query}"}}},
		{name: "empty template", links: []HouseholdSearchLink{{Label: "Library", URLTemplate: "  "}}},
		{name: "javascript scheme", links: []HouseholdSearchLink{{Label: "Bad", URLTemplate: "javascript:alert(1)"}}},
		{name: "javascript uppercase", links: []HouseholdSearchLink{{Label: "Bad", URLTemplate: "JavaScript:alert('{query}')"}}},
		{name: "data scheme", links: []HouseholdSearchLink{{Label: "Bad", URLTemplate: "data:text/html,<script>alert(1)</script>"}}},
		{name: "ftp scheme", links: []HouseholdSearchLink{{Label: "Bad", URLTemplate: "ftp://example.com/{isbn}"}}},
		{name: "relative path", links: []HouseholdSearchLink{{Label: "Bad", URLTemplate: "/search?q={query}"}}},
		{name: "scheme-relative", links: []HouseholdSearchLink{{Label: "Bad", URLTemplate: "//example.com/search?q={query}"}}},
		{name: "missing host", links: []HouseholdSearchLink{{Label: "Bad", URLTemplate: "https:///search?q={query}"}}},
		{name: "empty host with port", links: []HouseholdSearchLink{{Label: "Bad", URLTemplate: "https://:8080/search?q={query}"}}},
		{name: "bad percent escape", links: []HouseholdSearchLink{{Label: "Bad", URLTemplate: "https://example.com/search?q=%ZZ"}}},
		{name: "bad port", links: []HouseholdSearchLink{{Label: "Bad", URLTemplate: "https://example.com:abc/search?q={query}"}}},
		{name: "invalid in second position", links: []HouseholdSearchLink{
			{Label: "Good", URLTemplate: "https://example.com/search?q={query}"},
			{Label: "Bad", URLTemplate: "javascript:void(0)"},
		}},
	}
	for _, tc := range invalidCases {
		if _, err := s.SetHouseholdSearchLinks(ctx, tc.links); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("%s: expected ErrInvalidInput, got %v", tc.name, err)
		}
	}
	got, err = s.ListHouseholdSearchLinks(ctx)
	if err != nil || !reflect.DeepEqual(got, five) {
		t.Fatalf("invalid updates should preserve existing links, got %#v (err=%v)", got, err)
	}

	// Empty list clears all links.
	cleared, err := s.SetHouseholdSearchLinks(ctx, []HouseholdSearchLink{})
	if err != nil {
		t.Fatalf("clear links: %v", err)
	}
	if cleared == nil || len(cleared) != 0 {
		t.Fatalf("expected empty slice on clear, got %#v", cleared)
	}
	got, err = s.ListHouseholdSearchLinks(ctx)
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("expected empty stored list after clear, got %#v (err=%v)", got, err)
	}

	// Rows written without the option columns (pre-migration-020 shape) read back both options false.
	if _, err := conn.ExecContext(ctx, `INSERT INTO household_search_links (position, label, url_template, updated_at) VALUES (1, 'Legacy', 'https://example.com/?q={query}', 0)`); err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}
	got, err = s.ListHouseholdSearchLinks(ctx)
	if err != nil || !reflect.DeepEqual(got, []HouseholdSearchLink{{Label: "Legacy", URLTemplate: "https://example.com/?q={query}"}}) {
		t.Fatalf("legacy row should default options to false, got %#v (err=%v)", got, err)
	}
}
