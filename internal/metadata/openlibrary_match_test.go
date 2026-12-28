package metadata

import (
	"testing"

	"github.com/jduncan-rva/onshelf/internal/library"
)

func TestMatchOpenLibraryPrefersExactTitle(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		wantTitle  string
		wantAuthor string
		results    []library.CandidateBook
		wantKey    string
	}{
		{
			name:       "exact coverless beats subtitle-stripped covered (want has subtitle)",
			wantTitle:  "Star Wars: A New Hope",
			wantAuthor: "George Lucas",
			results: []library.CandidateBook{
				{Title: "Star Wars", Authors: []string{"George Lucas"}, OpenLibraryWorkKey: "/works/OL_BASE", CoverURL: "https://covers/base.jpg", Source: "openlibrary"},
				{Title: "Star Wars: A New Hope", Authors: []string{"George Lucas"}, OpenLibraryWorkKey: "/works/OL_EXACT", Source: "openlibrary"},
			},
			wantKey: "/works/OL_EXACT",
		},
		{
			name:       "exact beats subtitle-stripped when candidate carries the subtitle (got has subtitle)",
			wantTitle:  "Dune",
			wantAuthor: "Frank Herbert",
			results: []library.CandidateBook{
				{Title: "Dune: Special Edition", Authors: []string{"Frank Herbert"}, OpenLibraryWorkKey: "/works/OL_SUB", CoverURL: "https://covers/sub.jpg", ISBN13: "9780441013593", Source: "openlibrary"},
				{Title: "Dune", Authors: []string{"Frank Herbert"}, OpenLibraryWorkKey: "/works/OL_EXACT", Source: "openlibrary"},
			},
			wantKey: "/works/OL_EXACT",
		},
		{
			name:       "subtitle-stripped still chosen when no exact candidate exists",
			wantTitle:  "Dune",
			wantAuthor: "Frank Herbert",
			results: []library.CandidateBook{
				{Title: "Dune: Special Edition", Authors: []string{"Frank Herbert"}, OpenLibraryWorkKey: "/works/OL_SUB", Source: "openlibrary"},
			},
			wantKey: "/works/OL_SUB",
		},
		{
			name:       "cover breaks tie among subtitle-stripped matches",
			wantTitle:  "Dune",
			wantAuthor: "Frank Herbert",
			results: []library.CandidateBook{
				{Title: "Dune: Special Edition", Authors: []string{"Frank Herbert"}, OpenLibraryWorkKey: "/works/OL_ISBN", ISBN13: "9780441013593", Source: "openlibrary"},
				{Title: "Dune: Deluxe", Authors: []string{"Frank Herbert"}, OpenLibraryWorkKey: "/works/OL_COVER", CoverURL: "https://covers/deluxe.jpg", Source: "openlibrary"},
			},
			wantKey: "/works/OL_COVER",
		},
		{
			name:       "cover breaks tie among exact matches",
			wantTitle:  "Dune",
			wantAuthor: "Frank Herbert",
			results: []library.CandidateBook{
				{Title: "Dune", Authors: []string{"Frank Herbert"}, OpenLibraryWorkKey: "/works/OL_PLAIN", Source: "openlibrary"},
				{Title: "Dune", Authors: []string{"Frank Herbert"}, OpenLibraryWorkKey: "/works/OL_COVER", CoverURL: "https://covers/dune.jpg", Source: "openlibrary"},
			},
			wantKey: "/works/OL_COVER",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := MatchOpenLibrary(tc.wantTitle, tc.wantAuthor, tc.results)
			if !ok {
				t.Fatalf("MatchOpenLibrary(%q) returned no match", tc.wantTitle)
			}
			if got.OpenLibraryWorkKey != tc.wantKey {
				t.Fatalf("MatchOpenLibrary(%q) picked %q, want %q", tc.wantTitle, got.OpenLibraryWorkKey, tc.wantKey)
			}
		})
	}
}
