package library

import (
	"strings"
	"unicode"
)

// NormalizeISBN cleans and computes both ISBN-10 and ISBN-13 when valid.
func NormalizeISBN(raw string) (isbn10, isbn13 string, ok bool) {
	cleaned := strings.ToUpper(strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(raw), "-", ""), " ", ""))
	if len(cleaned) == 10 && validISBN10(cleaned) {
		return cleaned, isbn10To13(cleaned), true
	}
	if len(cleaned) == 13 && validISBN13(cleaned) {
		i10 := ""
		if strings.HasPrefix(cleaned, "978") {
			i10 = isbn13To10(cleaned)
		}
		return i10, cleaned, true
	}
	return "", "", false
}

// ParseISBNInput returns true if raw looks like a valid ISBN-10 or ISBN-13.
func ParseISBNInput(raw string) (isbn10, isbn13 string, ok bool) {
	return NormalizeISBN(raw)
}

func validISBN10(s string) bool {
	if len(s) != 10 {
		return false
	}
	sum := 0
	for i := 0; i < 10; i++ {
		c := s[i]
		var val int
		switch {
		case c >= '0' && c <= '9':
			val = int(c - '0')
		case i == 9 && c == 'X':
			val = 10
		default:
			return false
		}
		sum += val * (10 - i)
	}
	return sum%11 == 0
}

func validISBN13(s string) bool {
	if len(s) != 13 {
		return false
	}
	sum := 0
	for i := 0; i < 13; i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return false
		}
		weight := 1
		if i%2 == 1 {
			weight = 3
		}
		sum += int(c-'0') * weight
	}
	return sum%10 == 0
}

func isbn10To13(i10 string) string {
	body := "978" + i10[:9]
	sum := 0
	for i := 0; i < 12; i++ {
		w := 1
		if i%2 == 1 {
			w = 3
		}
		sum += int(body[i]-'0') * w
	}
	check := (10 - (sum % 10)) % 10
	return body + string(rune('0'+check))
}

func isbn13To10(i13 string) string {
	body := i13[3:12]
	sum := 0
	for i := 0; i < 9; i++ {
		sum += int(body[i]-'0') * (10 - i)
	}
	rem := (11 - (sum % 11)) % 11
	if rem == 10 {
		return body + "X"
	}
	return body + string(rune('0'+rem))
}

// SortTitle strips leading English articles for natural shelf sorting.
func SortTitle(title string) string {
	t := strings.TrimSpace(strings.ToLower(title))
	for _, prefix := range []string{"the ", "an ", "a "} {
		if strings.HasPrefix(t, prefix) && len(t) > len(prefix) {
			return strings.TrimSpace(t[len(prefix):])
		}
	}
	return t
}

func isNormalizedRune(r rune) bool {
	if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
		return true
	}
	if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) {
		return false
	}
	return !unicode.In(r, unicode.Latin, unicode.Common, unicode.Inherited)
}

// NormalizeText lowercases and collapses separators to single spaces.
// Non-ASCII Latin letters are stripped so existing Latin keys remain unchanged.
func NormalizeText(s string) string {
	var b strings.Builder
	needSpace := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if isNormalizedRune(r) {
			if needSpace && b.Len() > 0 {
				b.WriteByte(' ')
			}
			b.WriteRune(r)
			needSpace = false
		} else {
			needSpace = true
		}
	}
	return b.String()
}

// WorkNormalizedKey produces a stable matching key across editions of the same book.
func WorkNormalizedKey(title, primaryAuthor string) string {
	nt := SortTitle(NormalizeText(title))
	na := NormalizeText(primaryAuthor)
	if na == "" {
		return nt
	}
	return nt + "::" + na
}

// NormalizeFormat maps common format strings into OnShelf's canonical set.
func NormalizeFormat(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case strings.Contains(s, "hard"):
		return "hardcover"
	case strings.Contains(s, "paper") || strings.Contains(s, "mass") || strings.Contains(s, "trade"):
		return "paperback"
	case strings.Contains(s, "audio"):
		return "audiobook"
	case strings.Contains(s, "digital") || strings.Contains(s, "ebook") || strings.Contains(s, "e-book") || strings.Contains(s, "kindle") || strings.Contains(s, "epub"):
		return "ebook"
	case s == "print" || s == "physical":
		return "paperback"
	case s == "":
		return "unknown"
	default:
		return s
	}
}
