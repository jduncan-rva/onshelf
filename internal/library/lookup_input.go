package library

import (
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

const (
	LookupKindISBN        = "isbn"
	LookupKindASIN        = "asin"
	LookupKindKindleLink  = "kindle_link"
	LookupKindKindleShare = "kindle_share"
	LookupKindShortLink   = "short_link"
	LookupKindText        = "text"

	ShortLinkNotice = "Short links (like a.co) are not expanded, and Amazon or Kindle pages are never fetched. Enter the book title, a full product link with an ASIN, or the ASIN instead."
)

// LookupInput is the local-only classification of a Scan & Check or lookup query.
type LookupInput struct {
	Raw    string
	Kind   string
	ISBN10 string
	ISBN13 string
	ASIN   string
	Text   string
	Notice string
}

var (
	// Branch 1 matches scheme-prefixed URLs anywhere (including when browsers
	// strip newlines right before https:// or kindle://). Branch 2 matches
	// schemeless Amazon/Kindle/short-link URLs only at a start/delimiter boundary.
	embeddedURLRe = regexp.MustCompile(`(?im)((?:https?|kindle)://[^\s<>"']+)|(?:^|[\s(<"'])((?:(?:www|smile|m|read)\.)?(?:amazon\.(?:[a-z]{2,3}|(?:co|com)\.[a-z]{2})|a\.co|amzn\.(?:to|eu|asia|com|in)|z\.cn)/\S*)`)

	productPathPrefixes = [][]string{
		{"gp", "product", "glance"},
		{"exec", "obidos", "asin"},
		{"gp", "aw", "d"},
		{"gp", "product"},
		{"o", "asin"},
		{"dp"},
		{"product"},
	}

	sharePrefixes = []string{
		"i think you might like this book",
		"i think you'll enjoy this book",
		"i think you’ll enjoy this book",
		"check out this book on kindle",
		"check out this book on amazon",
		"check out this book",
		"start reading this book for free",
		"start reading it for free",
		"start reading for free",
		"start reading",
		"read a free sample",
		"read a sample of",
		"i'm reading",
		"i’m reading",
		"i am reading",
		"shared from kindle",
		"shared via kindle",
		"sent from my kindle",
		"from the kindle app",
		"get the kindle app",
		"get it on amazon",
		"get it on kindle",
		"open in kindle",
		"try kindle",
	}

	shareSuffixes = []string{
		"check it out on amazon",
		"check it out on kindle",
		"available on amazon",
		"available on kindle",
		"for free on kindle",
		"for free on amazon",
		"for free",
		"(kindle edition)",
		"kindle edition",
		"on amazon",
		"on kindle",
		"from amazon",
		"from kindle",
		"via amazon",
		"via kindle",
	}

	slugSuffixes = []string{
		" kindle edition",
		" ebook",
		" e book",
		" kindle",
	}

	genericSlugSegments = map[string]bool{
		"b": true, "d": true, "dp": true, "s": true, "gp": true,
		"aw": true, "product": true, "exec": true, "obidos": true,
		"stores": true, "kindle": true, "ref": true,
		"en": true, "de": true, "fr": true, "es": true,
		"it": true, "jp": true, "uk": true, "ca": true,
	}
)

type parsedLink struct {
	matched bool
	isbn10  string
	isbn13  string
	asin    string
	slug    string
	isShort bool
}

// ParseLookupInput classifies a raw Scan & Check or catalog lookup query locally,
// without performing any network calls.
func ParseLookupInput(raw string) LookupInput {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return LookupInput{Kind: LookupKindText}
	}
	if i10, i13, ok := NormalizeISBN(trimmed); ok {
		return LookupInput{Raw: trimmed, Kind: LookupKindISBN, ISBN10: i10, ISBN13: i13}
	}
	if asin, ok := NormalizeASIN(trimmed); ok {
		return LookupInput{Raw: trimmed, Kind: LookupKindASIN, ASIN: asin}
	}

	link, remainder, stripped := extractAmazonKindleLinks(trimmed)
	if !stripped {
		return LookupInput{Raw: trimmed, Kind: LookupKindText, Text: trimmed}
	}

	shareText := cleanShareText(remainder)
	text := shareText
	if text == "" {
		text = link.slug
	}

	if link.isbn13 != "" {
		return LookupInput{
			Raw:    trimmed,
			Kind:   LookupKindISBN,
			ISBN10: link.isbn10,
			ISBN13: link.isbn13,
			Text:   text,
		}
	}
	if link.asin != "" {
		return LookupInput{
			Raw:  trimmed,
			Kind: LookupKindKindleLink,
			ASIN: link.asin,
			Text: text,
		}
	}
	if text != "" {
		return LookupInput{
			Raw:  trimmed,
			Kind: LookupKindKindleShare,
			Text: text,
		}
	}
	return LookupInput{
		Raw:    trimmed,
		Kind:   LookupKindShortLink,
		Notice: ShortLinkNotice,
	}
}

// extractAmazonKindleLinks finds recognized Amazon/Kindle/short-link URLs,
// replaces only recognized URLs with spaces, and returns merged metadata.
func extractAmazonKindleLinks(input string) (parsedLink, string, bool) {
	matches := embeddedURLRe.FindAllStringSubmatchIndex(input, -1)
	if len(matches) == 0 {
		return parsedLink{}, input, false
	}

	var best parsedLink
	var b strings.Builder
	cursor := 0
	stripped := false

	for _, m := range matches {
		start, end := matchTokenSpan(input, m)
		token := strings.TrimRight(input[start:end], ".,;:)<>\"']")
		if token == "" {
			continue
		}
		info := classifyLink(token)
		if !info.matched {
			continue
		}
		stripped = true
		best = mergeParsedLink(best, info)
		b.WriteString(input[cursor:start])
		b.WriteByte(' ')
		cursor = start + len(token)
	}
	if !stripped {
		return parsedLink{}, input, false
	}
	b.WriteString(input[cursor:])
	return best, b.String(), true
}

func matchTokenSpan(input string, m []int) (int, int) {
	// Group 1 (indices 2..3) is scheme-prefixed; group 2 (indices 4..5) is schemeless.
	if m[2] >= 0 {
		return m[2], m[3]
	}
	return m[4], m[5]
}

func mergeParsedLink(dst, src parsedLink) parsedLink {
	dst.matched = dst.matched || src.matched
	dst.isShort = dst.isShort || src.isShort
	if dst.isbn13 == "" && src.isbn13 != "" {
		dst.isbn10 = src.isbn10
		dst.isbn13 = src.isbn13
	}
	if dst.asin == "" && src.asin != "" {
		dst.asin = src.asin
	}
	if dst.slug == "" && src.slug != "" {
		dst.slug = src.slug
	}
	return dst
}

func classifyLink(rawURL string) parsedLink {
	parseTarget := rawURL
	if !strings.Contains(rawURL, "://") {
		parseTarget = "https://" + rawURL
	}
	u, err := url.Parse(parseTarget)
	if err != nil {
		return parsedLink{}
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "kindle" {
		asin, _ := NormalizeASIN(queryParamFold(u.Query(), "asin"))
		return parsedLink{matched: true, asin: asin}
	}
	if scheme != "http" && scheme != "https" {
		return parsedLink{}
	}

	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if isShortLinkHost(host) {
		return parsedLink{matched: true, isShort: true}
	}
	if isKindleReaderHost(host) || isAmazonHost(host) {
		return classifyAmazonURL(u)
	}
	return parsedLink{}
}

func classifyAmazonURL(u *url.URL) parsedLink {
	out := parsedLink{matched: true}
	var id, slug string
	id, out.isbn10, out.isbn13, out.asin, slug = extractAmazonPathID(u.Path)
	if out.isbn13 == "" && out.asin == "" {
		out.isbn10, out.isbn13, out.asin, _ = classifyCode(queryParamFold(u.Query(), "asin"))
	}
	if cleaned := cleanURLSlug(slug, id); cleaned != "" {
		out.slug = cleaned
	}
	return out
}

func classifyCode(id string) (isbn10, isbn13, asin string, ok bool) {
	if i10, i13, valid := NormalizeISBN(id); valid {
		return i10, i13, "", true
	}
	if a, valid := NormalizeASIN(id); valid {
		return "", "", a, true
	}
	return "", "", "", false
}

func extractAmazonPathID(path string) (id, isbn10, isbn13, asin, slug string) {
	var segs []string
	for _, s := range strings.Split(path, "/") {
		if s != "" {
			segs = append(segs, s)
		}
	}
	for i := 0; i < len(segs); i++ {
		cand, ok := matchProductPathID(segs, i)
		if !ok {
			continue
		}
		if i10, i13, a, valid := classifyCode(cand); valid {
			return cand, i10, i13, a, prevSegment(segs, i)
		}
	}
	return "", "", "", "", ""
}

func matchProductPathID(segs []string, i int) (string, bool) {
	for _, prefix := range productPathPrefixes {
		if matchSegPrefix(segs, i, prefix) {
			return segs[i+len(prefix)], true
		}
	}
	return "", false
}

func matchSegPrefix(segs []string, i int, prefix []string) bool {
	if i+len(prefix) >= len(segs) {
		return false
	}
	for j, want := range prefix {
		if !strings.EqualFold(segs[i+j], want) {
			return false
		}
	}
	return true
}

func prevSegment(segs []string, idx int) string {
	if idx <= 0 {
		return ""
	}
	return segs[idx-1]
}

func queryParamFold(q url.Values, key string) string {
	for k, vals := range q {
		if strings.EqualFold(k, key) && len(vals) > 0 {
			return vals[0]
		}
	}
	return ""
}

func isShortLinkHost(host string) bool {
	h := strings.TrimPrefix(host, "www.")
	switch h {
	case "a.co", "amzn.to", "amzn.eu", "amzn.asia", "amzn.com", "amzn.in", "z.cn":
		return true
	default:
		return false
	}
}

func isKindleReaderHost(host string) bool {
	rest, ok := strings.CutPrefix(host, "read.amazon.")
	return ok && isAmazonTLD(rest)
}

func isAmazonHost(host string) bool {
	for _, prefix := range []string{"www.", "smile.", "m."} {
		host = strings.TrimPrefix(host, prefix)
	}
	rest, ok := strings.CutPrefix(host, "amazon.")
	return ok && isAmazonTLD(rest)
}

func isAmazonTLD(tld string) bool {
	parts := strings.Split(tld, ".")
	if len(parts) == 1 {
		return len(parts[0]) >= 2 && len(parts[0]) <= 3 && isLowerAlpha(parts[0])
	}
	if len(parts) == 2 {
		return (parts[0] == "co" || parts[0] == "com") && len(parts[1]) == 2 && isLowerAlpha(parts[1])
	}
	return false
}

func isLowerAlpha(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 'a' || s[i] > 'z' {
			return false
		}
	}
	return true
}

func cleanURLSlug(raw, rawID string) string {
	if raw == "" {
		return ""
	}
	lowRaw := strings.ToLower(raw)
	if genericSlugSegments[lowRaw] || strings.HasPrefix(lowRaw, "ref=") || strings.EqualFold(raw, rawID) {
		return ""
	}
	decoded, err := url.PathUnescape(raw)
	if err != nil {
		decoded = raw
	}
	decoded = strings.NewReplacer("-", " ", "_", " ").Replace(decoded)
	cleaned := collapseSpaces(decoded)
	cleaned = stripSlugSuffix(cleaned)
	if !hasAlnum(cleaned) {
		return ""
	}
	return cleaned
}

func stripSlugSuffix(s string) string {
	low := strings.ToLower(s)
	for _, suffix := range slugSuffixes {
		if strings.HasSuffix(low, suffix) && len(s) > len(suffix) {
			return strings.TrimSpace(s[:len(s)-len(suffix)])
		}
	}
	return s
}

func cleanShareText(raw string) string {
	var parts []string
	for _, line := range strings.Split(raw, "\n") {
		if cleaned := cleanShareLine(line); cleaned != "" {
			parts = append(parts, cleaned)
		}
	}
	joined := collapseSpaces(strings.Join(parts, " "))
	if !hasAlnum(joined) {
		return ""
	}
	return joined
}

func cleanShareLine(line string) string {
	s := strings.NewReplacer("\"", "", "“", "", "”", "").Replace(line)
	s = trimSharePunct(s)
	for {
		next := stripOnePrefix(s)
		next = stripOneSuffix(next)
		next = trimSharePunct(next)
		if next == s {
			break
		}
		s = next
	}
	s = collapseSpaces(s)
	if !hasAlnum(s) {
		return ""
	}
	return s
}

func stripOnePrefix(s string) string {
	low := strings.ToLower(s)
	for _, p := range sharePrefixes {
		if !strings.HasPrefix(low, p) {
			continue
		}
		if len(s) <= len(p) {
			return ""
		}
		// Require a delimiter right after the phrase so titles starting with the
		// same prefix letters are never chopped mid-word.
		if !isPrefixDelimiter(s[len(p)]) {
			continue
		}
		return s[len(p):]
	}
	return s
}

func stripOneSuffix(s string) string {
	low := strings.ToLower(s)
	for _, suf := range shareSuffixes {
		if !strings.HasSuffix(low, suf) {
			continue
		}
		if len(s) <= len(suf) {
			return ""
		}
		if !isSuffixDelimiter(s[len(s)-len(suf)-1]) {
			continue
		}
		return s[:len(s)-len(suf)]
	}
	return s
}

func isPrefixDelimiter(b byte) bool {
	return b == ' ' || b == '\t' || b == ':' || b == '-' || b == ',' || b == '.' || b == '!' || b >= 0x80
}

func isSuffixDelimiter(b byte) bool {
	return b == ' ' || b == '\t' || b == '-' || b == ',' || b == '.' || b == ';' || b == '(' || b >= 0x80
}

func trimSharePunct(s string) string {
	return strings.TrimFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune(":;,.!?-–—|/", r)
	})
}

func collapseSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func hasAlnum(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return true
		}
	}
	return false
}
