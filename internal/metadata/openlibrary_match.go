package metadata

import (
	"strings"

	"github.com/jduncan-rva/onshelf/internal/library"
)

// MatchOpenLibrary selects the best Open Library work with a matching title and author.
func MatchOpenLibrary(wantTitle, wantAuthor string, results []library.CandidateBook) (library.CandidateBook, bool) {
	wantFull := normalizeMatchTitle(wantTitle)
	wantBase := normalizeMatchTitle(stripSubtitle(wantTitle))
	na := normalizeMatchAuthor(wantAuthor)
	if wantFull == "" || na == "" {
		return library.CandidateBook{}, false
	}
	var best library.CandidateBook
	found := false
	for _, cb := range results {
		if cb.Source != "openlibrary" || strings.TrimSpace(cb.OpenLibraryWorkKey) == "" {
			continue
		}
		if !titlesMatch(wantFull, wantBase, cb.Title) || !hasAuthor(cb.Authors, na) {
			continue
		}
		if !found || candidateScore(cb) > candidateScore(best) {
			best = cb
			found = true
		}
	}
	return best, found
}

func titlesMatch(wantFull, wantBase, gotTitle string) bool {
	gotFull := normalizeMatchTitle(gotTitle)
	if gotFull == "" {
		return false
	}
	if gotFull == wantFull || gotFull == wantBase {
		return true
	}
	return normalizeMatchTitle(stripSubtitle(gotTitle)) == wantFull
}

func stripSubtitle(raw string) string {
	if head, _, ok := strings.Cut(raw, ":"); ok && strings.TrimSpace(head) != "" {
		return head
	}
	return raw
}

func normalizeMatchTitle(raw string) string {
	return library.SortTitle(library.NormalizeText(raw))
}

func normalizeMatchAuthor(raw string) string {
	tokens := strings.Fields(library.NormalizeText(raw))
	out := make([]string, 0, len(tokens))
	for i := 0; i < len(tokens); i++ {
		if !isASCIIInitial(tokens[i]) {
			out = append(out, tokens[i])
			continue
		}
		j := i + 1
		for j < len(tokens) && isASCIIInitial(tokens[j]) {
			j++
		}
		out = append(out, strings.Join(tokens[i:j], ""))
		i = j - 1
	}
	return strings.Join(out, " ")
}

func isASCIIInitial(tok string) bool {
	return len(tok) == 1 && tok[0] >= 'a' && tok[0] <= 'z'
}

func hasAuthor(authors []string, normWant string) bool {
	for _, a := range authors {
		if normalizeMatchAuthor(a) == normWant {
			return true
		}
	}
	return false
}

func candidateScore(cb library.CandidateBook) int {
	score := 0
	if cb.CoverURL != "" {
		score += 2
	}
	if cb.ISBN13 != "" || cb.ISBN10 != "" {
		score++
	}
	return score
}
