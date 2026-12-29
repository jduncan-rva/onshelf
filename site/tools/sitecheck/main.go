// Command sitecheck validates a static site directory for broken internal links
// and asset references, external font/stylesheet/script requests, forbidden
// pure black/white CSS colors, and forbidden private terms in any text file.
package main

import (
	"bytes"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

type finding struct {
	file string
	msg  string
}

type summary struct {
	htmlFiles int
	cssFiles  int
	findings  []finding
}

type htmlDoc struct {
	relPath string
	absPath string
	tags    []htmlTag
	styles  []string
	ids     map[string]bool
}

type htmlTag struct {
	name  string
	attrs map[string]string
}

var (
	reHTMLComment  = regexp.MustCompile(`(?s)<!--.*?-->`)
	reCSSComment   = regexp.MustCompile(`(?s)/\*.*?\*/`)
	reCSSURL       = regexp.MustCompile(`(?i)url\(\s*([^)]*?)\s*\)`)
	reCSSImportStr = regexp.MustCompile(`(?i)@import\s+["']([^"']+)["']`)
	reHexBW        = regexp.MustCompile(`(?i)#(?:000|000f|000000|000000ff|fff|ffff|ffffff|ffffffff)(?:[^0-9a-zA-Z_-]|$)`)
	reKeywordBW    = regexp.MustCompile(`(?i)(?:^|[^0-9a-zA-Z_-])(?:black|white)(?:$|[^0-9a-zA-Z_-])`)
	reRGBBlack     = regexp.MustCompile(`(?i)\brgba?\(\s*0+%?\s*[,\s]\s*0+%?\s*[,\s]\s*0+%?\s*(?:[,/][^)]*)?\)`)
	reRGBWhite     = regexp.MustCompile(`(?i)\brgba?\(\s*(?:255|100%)\s*[,\s]\s*(?:255|100%)\s*[,\s]\s*(?:255|100%)\s*(?:[,/][^)]*)?\)`)
	reQuotedStr    = regexp.MustCompile(`"[^"]*"|'[^']*'`)
	reAttr         = regexp.MustCompile(`(?s)([a-zA-Z_:][a-zA-Z0-9_.:-]*)\s*(?:=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>` + "`" + `]+)))?`)
	reStyleBlock   = regexp.MustCompile(`(?is)<style\b[^>]*>(.*?)</style\s*>`)
	reScriptBlock  = regexp.MustCompile(`(?is)(<script\b[^>]*>).*?(</script\s*>)`)
)

// forbiddenTerms must never appear (case-insensitive) in any text file of the
// public site: they would leak private names, hosts, or paths.
var forbiddenTerms = []string{"sadie", "duncanfamily", "/home/", "wedgwood"}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintf(os.Stderr, "usage: sitecheck <dir>\n")
		os.Exit(2)
	}
	res, err := checkSite(os.Args[1])
	if err != nil {
		fmt.Fprintf(os.Stderr, "sitecheck: %v\n", err)
		os.Exit(2)
	}
	if len(res.findings) > 0 {
		for _, f := range res.findings {
			fmt.Fprintf(os.Stderr, "%s: %s\n", f.file, f.msg)
		}
		fmt.Fprintf(os.Stderr, "sitecheck: %d issue(s) found\n", len(res.findings))
		os.Exit(1)
	}
	fmt.Printf("sitecheck: ok (%d html, %d css)\n", res.htmlFiles, res.cssFiles)
}

func checkSite(root string) (summary, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return summary{}, fmt.Errorf("resolve %q: %w", root, err)
	}
	info, err := os.Stat(absRoot)
	if err != nil {
		return summary{}, fmt.Errorf("stat %q: %w", absRoot, err)
	}
	if !info.IsDir() {
		return summary{}, fmt.Errorf("%q is not a directory", absRoot)
	}

	htmlPaths, cssPaths, err := collectFiles(absRoot)
	if err != nil {
		return summary{}, err
	}

	res := summary{htmlFiles: len(htmlPaths), cssFiles: len(cssPaths)}
	docs := make(map[string]htmlDoc, len(htmlPaths))
	for _, p := range htmlPaths {
		doc, err := parseHTMLFile(absRoot, p)
		if err != nil {
			return summary{}, err
		}
		docs[p] = doc
	}

	forbidden, err := checkForbiddenTerms(absRoot)
	if err != nil {
		return summary{}, err
	}
	res.findings = append(res.findings, forbidden...)
	for _, p := range htmlPaths {
		res.findings = append(res.findings, checkHTMLDoc(absRoot, docs[p], docs)...)
	}
	for _, p := range cssPaths {
		data, err := os.ReadFile(p)
		if err != nil {
			return summary{}, fmt.Errorf("read %q: %w", p, err)
		}
		rel := relDisplay(absRoot, p)
		res.findings = append(res.findings, checkCSS(absRoot, p, rel, string(data), false, docs)...)
	}
	return res, nil
}

// checkForbiddenTerms scans every non-binary file under absRoot for forbiddenTerms.
func checkForbiddenTerms(absRoot string) ([]finding, error) {
	var out []finding
	err := filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.IndexByte(data, 0) >= 0 {
			return nil
		}
		lower := strings.ToLower(string(data))
		for _, term := range forbiddenTerms {
			if strings.Contains(lower, term) {
				out = append(out, finding{relDisplay(absRoot, path), fmt.Sprintf("forbidden term %q", term)})
			}
		}
		return nil
	})
	return out, err
}

func collectFiles(absRoot string) (htmlPaths, cssPaths []string, err error) {
	err = filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		switch strings.ToLower(filepath.Ext(path)) {
		case ".html", ".htm":
			htmlPaths = append(htmlPaths, path)
		case ".css":
			cssPaths = append(cssPaths, path)
		}
		return nil
	})
	sort.Strings(htmlPaths)
	sort.Strings(cssPaths)
	return htmlPaths, cssPaths, err
}

func parseHTMLFile(absRoot, absPath string) (htmlDoc, error) {
	data, err := os.ReadFile(absPath)
	if err != nil {
		return htmlDoc{}, fmt.Errorf("read %q: %w", absPath, err)
	}
	cleaned := reHTMLComment.ReplaceAllString(string(data), "")
	doc := htmlDoc{
		relPath: relDisplay(absRoot, absPath),
		absPath: absPath,
		ids:     make(map[string]bool),
	}
	for _, m := range reStyleBlock.FindAllStringSubmatch(cleaned, -1) {
		doc.styles = append(doc.styles, m[1])
	}
	withoutStyles := reStyleBlock.ReplaceAllString(cleaned, "")
	withoutBodies := reScriptBlock.ReplaceAllString(withoutStyles, "$1$2")
	for _, tag := range scanTags(withoutBodies) {
		doc.tags = append(doc.tags, tag)
		if id, ok := tag.attrs["id"]; ok && id != "" {
			doc.ids[id] = true
		}
	}
	return doc, nil
}

func scanTags(src string) []htmlTag {
	var tags []htmlTag
	i := 0
	for i < len(src) {
		lt := strings.IndexByte(src[i:], '<')
		if lt < 0 {
			break
		}
		start := i + lt
		if start+1 >= len(src) {
			break
		}
		if !isTagStart(src, start) {
			i = start + 1
			continue
		}
		end := findTagEnd(src, start+1)
		if end < 0 {
			break
		}
		next := src[start+1]
		if next != '/' && next != '!' && next != '?' {
			if tag, ok := parseTagContent(src[start+1 : end]); ok {
				tags = append(tags, tag)
			}
		}
		i = end + 1
	}
	return tags
}

func isTagStart(src string, start int) bool {
	if start+1 >= len(src) {
		return false
	}
	next := src[start+1]
	if isASCIIAlpha(next) {
		return true
	}
	if next == '/' || next == '?' {
		return start+2 < len(src) && isASCIIAlpha(src[start+2])
	}
	if next == '!' {
		return start+2 < len(src) && (isASCIIAlpha(src[start+2]) || src[start+2] == '[')
	}
	return false
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func findTagEnd(src string, start int) int {
	var quote byte
	expectQuote := false
	for i := start; i < len(src); i++ {
		c := src[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '>':
			return i
		case '=':
			expectQuote = true
		case '"', '\'':
			if expectQuote {
				quote = c
			}
			expectQuote = false
		case ' ', '\t', '\r', '\n':
		default:
			expectQuote = false
		}
	}
	return -1
}

func parseTagContent(raw string) (htmlTag, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return htmlTag{}, false
	}
	nameEnd := strings.IndexAny(raw, " \t\r\n/")
	if nameEnd < 0 {
		return htmlTag{name: strings.ToLower(raw), attrs: map[string]string{}}, true
	}
	name := strings.ToLower(raw[:nameEnd])
	if name == "" {
		return htmlTag{}, false
	}
	attrs := make(map[string]string)
	for _, m := range reAttr.FindAllStringSubmatch(raw[nameEnd:], -1) {
		key := strings.ToLower(m[1])
		val := m[2]
		if m[3] != "" {
			val = m[3]
		} else if m[4] != "" {
			val = m[4]
		}
		attrs[key] = val
	}
	return htmlTag{name: name, attrs: attrs}, true
}

func checkHTMLDoc(absRoot string, doc htmlDoc, docs map[string]htmlDoc) []finding {
	var out []finding
	for _, tag := range doc.tags {
		out = append(out, checkTag(absRoot, doc, tag, docs)...)
		if style, ok := tag.attrs["style"]; ok {
			out = append(out, checkCSS(absRoot, doc.absPath, doc.relPath, style, true, docs)...)
		}
	}
	for _, block := range doc.styles {
		out = append(out, checkCSS(absRoot, doc.absPath, doc.relPath, block, false, docs)...)
	}
	return out
}

func checkTag(absRoot string, doc htmlDoc, tag htmlTag, docs map[string]htmlDoc) []finding {
	var out []finding
	switch tag.name {
	case "link":
		href := strings.TrimSpace(tag.attrs["href"])
		if href == "" {
			return nil
		}
		if isExternalResourceLink(tag.attrs) && isExternalURL(href) {
			out = append(out, finding{doc.relPath, fmt.Sprintf("external resource request in <link>: %s", href)})
			return out
		}
		if !isExternalURL(href) && !isIgnoredScheme(href) {
			out = append(out, checkInternalRef(absRoot, doc.absPath, doc.relPath, href, docs)...)
		}
	case "script":
		src := strings.TrimSpace(tag.attrs["src"])
		if src == "" {
			return nil
		}
		if isExternalURL(src) {
			out = append(out, finding{doc.relPath, fmt.Sprintf("external script request in <script>: %s", src)})
			return out
		}
		if !isIgnoredScheme(src) {
			out = append(out, checkInternalRef(absRoot, doc.absPath, doc.relPath, src, docs)...)
		}
	case "a", "area":
		out = append(out, checkInternalAttr(absRoot, doc, tag.attrs["href"], docs)...)
	case "img", "source", "audio", "iframe", "embed":
		out = append(out, checkMediaAttr(absRoot, doc, tag.name, tag.attrs["src"], docs)...)
		out = append(out, checkSrcset(absRoot, doc, tag.name, tag.attrs["srcset"], docs)...)
	case "video":
		out = append(out, checkMediaAttr(absRoot, doc, tag.name, tag.attrs["src"], docs)...)
		out = append(out, checkMediaAttr(absRoot, doc, tag.name, tag.attrs["poster"], docs)...)
	}
	return out
}

func checkInternalAttr(absRoot string, doc htmlDoc, raw string, docs map[string]htmlDoc) []finding {
	ref := strings.TrimSpace(raw)
	if ref == "" || isExternalURL(ref) || isIgnoredScheme(ref) {
		return nil
	}
	return checkInternalRef(absRoot, doc.absPath, doc.relPath, ref, docs)
}

// checkMediaAttr allows internal media references and the trusted media origin
// only; any other external media URL is a finding.
func checkMediaAttr(absRoot string, doc htmlDoc, tagName, raw string, docs map[string]htmlDoc) []finding {
	ref := strings.TrimSpace(raw)
	if ref == "" || isIgnoredScheme(ref) {
		return nil
	}
	if isExternalURL(ref) {
		if isTrustedMediaURL(ref) {
			return nil
		}
		return []finding{{doc.relPath, fmt.Sprintf("external media request in <%s>: %s", tagName, ref)}}
	}
	return checkInternalRef(absRoot, doc.absPath, doc.relPath, ref, docs)
}

func checkSrcset(absRoot string, doc htmlDoc, tagName, raw string, docs map[string]htmlDoc) []finding {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []finding
	for _, entry := range strings.Split(raw, ",") {
		fields := strings.Fields(entry)
		if len(fields) == 0 {
			continue
		}
		out = append(out, checkMediaAttr(absRoot, doc, tagName, fields[0], docs)...)
	}
	return out
}

func isExternalResourceLink(attrs map[string]string) bool {
	as := strings.ToLower(strings.TrimSpace(attrs["as"]))
	for _, rel := range strings.Fields(strings.ToLower(attrs["rel"])) {
		switch rel {
		case "stylesheet", "preconnect", "dns-prefetch", "modulepreload":
			return true
		case "preload":
			if as == "font" || as == "style" || as == "script" {
				return true
			}
		}
	}
	return false
}

func checkCSS(absRoot, absFile, relFile, src string, isInline bool, docs map[string]htmlDoc) []finding {
	cleaned := reCSSComment.ReplaceAllString(src, "")
	var out []finding
	out = append(out, checkCSSRefs(absRoot, absFile, relFile, cleaned, docs)...)
	out = append(out, checkCSSColors(relFile, cleaned, isInline)...)
	return out
}

func checkCSSRefs(absRoot, absFile, relFile, css string, docs map[string]htmlDoc) []finding {
	var out []finding
	for _, m := range reCSSImportStr.FindAllStringSubmatch(css, -1) {
		ref := strings.TrimSpace(m[1])
		if isExternalURL(ref) {
			out = append(out, finding{relFile, fmt.Sprintf("external CSS @import: %s", ref)})
		} else if !isIgnoredScheme(ref) {
			out = append(out, checkInternalRef(absRoot, absFile, relFile, ref, docs)...)
		}
	}
	for _, m := range reCSSURL.FindAllStringSubmatch(css, -1) {
		ref := strings.Trim(strings.TrimSpace(m[1]), `"'`)
		if ref == "" || strings.HasPrefix(ref, "#") || isIgnoredScheme(ref) {
			continue
		}
		if isExternalURL(ref) {
			out = append(out, finding{relFile, fmt.Sprintf("external CSS url(): %s", ref)})
			continue
		}
		out = append(out, checkInternalRef(absRoot, absFile, relFile, ref, docs)...)
	}
	return out
}

func checkCSSColors(relFile, css string, isInline bool) []finding {
	var out []finding
	decls := cssDeclarations(css, isInline)
	for _, d := range decls {
		colon := strings.IndexByte(d, ':')
		if colon < 0 {
			continue
		}
		val := reQuotedStr.ReplaceAllString(d[colon+1:], "")
		if m := reHexBW.FindString(val); m != "" {
			token := strings.TrimRight(m, " \t\r\n,;/()")
			out = append(out, finding{relFile, fmt.Sprintf("forbidden pure black/white color in CSS: %s", token)})
		} else if m := reRGBBlack.FindString(val); m != "" {
			out = append(out, finding{relFile, fmt.Sprintf("forbidden pure black color in CSS: %s", m)})
		} else if m := reRGBWhite.FindString(val); m != "" {
			out = append(out, finding{relFile, fmt.Sprintf("forbidden pure white color in CSS: %s", m)})
		} else if m := reKeywordBW.FindString(val); m != "" {
			token := strings.Trim(m, " \t\r\n,;/()")
			out = append(out, finding{relFile, fmt.Sprintf("forbidden pure black/white color in CSS: %s", token)})
		}
	}
	return out
}

// cssDeclarations extracts individual "prop: value" segments from declaration blocks.
func cssDeclarations(css string, isInline bool) []string {
	if isInline {
		return splitNonEmpty(css, ';')
	}
	var decls []string
	var buf strings.Builder
	depth := 0
	flush := func() {
		if s := strings.TrimSpace(buf.String()); s != "" {
			decls = append(decls, s)
		}
		buf.Reset()
	}
	for i := 0; i < len(css); i++ {
		switch css[i] {
		case '{':
			buf.Reset()
			depth++
		case ';':
			if depth > 0 {
				flush()
			}
		case '}':
			if depth > 0 {
				flush()
				depth--
			}
		default:
			if depth > 0 {
				buf.WriteByte(css[i])
			}
		}
	}
	return decls
}

func splitNonEmpty(s string, sep byte) []string {
	var parts []string
	for _, p := range strings.Split(s, string(sep)) {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	return parts
}

func checkInternalRef(absRoot, srcAbs, srcRel, ref string, docs map[string]htmlDoc) []finding {
	pathPart, frag := splitRef(ref)
	if pathPart == "" {
		return checkFragment(srcAbs, srcRel, ref, frag, docs)
	}
	unescaped, err := url.PathUnescape(pathPart)
	if err != nil {
		return []finding{{srcRel, fmt.Sprintf("invalid internal target path %q: %v", ref, err)}}
	}
	target, trailingSlash := resolveTarget(absRoot, srcAbs, unescaped)
	if !isWithinRoot(absRoot, target) {
		return []finding{{srcRel, fmt.Sprintf("internal target escapes site root: %s", ref)}}
	}
	resolved, ok := resolveExistingFile(target, trailingSlash)
	if !ok {
		return []finding{{srcRel, fmt.Sprintf("broken internal target: %s", ref)}}
	}
	return checkFragment(resolved, srcRel, ref, frag, docs)
}

func splitRef(ref string) (pathPart, frag string) {
	if i := strings.IndexByte(ref, '#'); i >= 0 {
		frag = ref[i+1:]
		ref = ref[:i]
	}
	if i := strings.IndexByte(ref, '?'); i >= 0 {
		ref = ref[:i]
	}
	return ref, frag
}

func resolveTarget(absRoot, srcAbs, unescaped string) (target string, trailingSlash bool) {
	trailingSlash = strings.HasSuffix(unescaped, "/")
	if strings.HasPrefix(unescaped, "/") {
		return filepath.Clean(filepath.Join(absRoot, filepath.FromSlash(strings.TrimPrefix(unescaped, "/")))), trailingSlash
	}
	return filepath.Clean(filepath.Join(filepath.Dir(srcAbs), filepath.FromSlash(unescaped))), trailingSlash
}

func resolveExistingFile(target string, trailingSlash bool) (string, bool) {
	info, err := os.Stat(target)
	if err != nil {
		return "", false
	}
	if info.IsDir() {
		index := filepath.Join(target, "index.html")
		idxInfo, idxErr := os.Stat(index)
		if idxErr != nil || idxInfo.IsDir() {
			return "", false
		}
		return index, true
	}
	if trailingSlash {
		return "", false
	}
	return target, true
}

func checkFragment(targetAbs, srcRel, ref, frag string, docs map[string]htmlDoc) []finding {
	if frag == "" {
		return nil
	}
	doc, ok := docs[targetAbs]
	if !ok {
		return nil
	}
	decoded, err := url.PathUnescape(frag)
	if err != nil {
		decoded = frag
	}
	if !doc.ids[decoded] {
		return []finding{{srcRel, fmt.Sprintf("broken internal anchor: %s", ref)}}
	}
	return nil
}

func isWithinRoot(absRoot, target string) bool {
	rel, err := filepath.Rel(absRoot, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func isExternalURL(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "//")
}

// trustedMediaOrigin is the only external origin allowed for media references
// (img/source/audio/iframe/embed src and srcset, video src and poster). It is
// not trusted for stylesheets, fonts, scripts, or preconnect hints.
const trustedMediaOrigin = "https://static.onshelf.cc/"

func isTrustedMediaURL(raw string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(raw)), trustedMediaOrigin)
}

func isIgnoredScheme(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	for _, prefix := range []string{"mailto:", "tel:", "data:", "javascript:", "blob:"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

func relDisplay(absRoot, absPath string) string {
	rel, err := filepath.Rel(absRoot, absPath)
	if err != nil {
		return absPath
	}
	return filepath.ToSlash(rel)
}
