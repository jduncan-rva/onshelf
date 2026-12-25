package library

import "strings"

// NormalizeASIN returns the canonical Kindle ASIN for raw: trimmed, uppercased,
// exactly 10 characters of [0-9A-Z], a leading 'B' and at least one digit.
func NormalizeASIN(raw string) (string, bool) {
	asin := strings.ToUpper(strings.TrimSpace(raw))
	if len(asin) != 10 || asin[0] != 'B' {
		return "", false
	}
	digit := false
	for _, r := range asin {
		switch {
		case r >= '0' && r <= '9':
			digit = true
		case r < 'A' || r > 'Z':
			return "", false
		}
	}
	if !digit {
		return "", false
	}
	return asin, true
}

// KindleURL is the Kindle Cloud Reader link for a canonical Kindle ASIN.
func KindleURL(asin string) string {
	return "https://read.amazon.com/?asin=" + asin
}

// kindleURLFor derives the work's Kindle link from the caller's Kindle copies:
// the lexicographically first valid ASIN of a linked ebook edition, or "".
func kindleURLFor(copies []Copy) string {
	first := ""
	for _, c := range copies {
		if c.Provider != ProviderKindle {
			continue
		}
		if asin, ok := NormalizeASIN(c.KindleASIN); ok && (first == "" || asin < first) {
			first = asin
		}
	}
	if first == "" {
		return ""
	}
	return KindleURL(first)
}
