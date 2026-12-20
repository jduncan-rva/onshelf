package metadata

import (
	"encoding/json"
	"strings"
	"unicode"

	"github.com/jduncan-rva/onshelf/internal/library"
)

const (
	maxSubjectWords    = 4
	maxHardcoverGenres = 5
)

var noiseSubjects = map[string]bool{
	"accessible book":           true,
	"accessible books":          true,
	"books":                     true,
	"general":                   true,
	"in library":                true,
	"internet archive wishlist": true,
	"large print":               true,
	"large print books":         true,
	"large type books":          true,
	"lending library":           true,
	"non-classifiable":          true,
	"open library staff picks":  true,
	"overdrive":                 true,
	"protected daisy":           true,
}

func cleanSubjects(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	filtered := make([]string, 0, len(raw))
	for _, s := range raw {
		label := strings.Join(strings.Fields(s), " ")
		if label == "" || isNoiseSubject(label) {
			continue
		}
		if label == strings.ToLower(label) {
			label = titleCaseLabel(label)
		}
		filtered = append(filtered, label)
	}
	return library.NormalizeGenres(filtered)
}

func isNoiseSubject(label string) bool {
	if strings.ContainsAny(label, ":=") || strings.Contains(label, "--") {
		return true
	}
	if noiseSubjects[strings.ToLower(label)] {
		return true
	}
	if len(strings.Fields(label)) > maxSubjectWords {
		return true
	}
	return isDigitHeavy(label)
}

func isDigitHeavy(label string) bool {
	digits, nonSpace := 0, 0
	for _, r := range label {
		if unicode.IsSpace(r) {
			continue
		}
		nonSpace++
		if unicode.IsDigit(r) {
			digits++
		}
	}
	return digits > 0 && digits*3 >= nonSpace
}

func titleCaseLabel(label string) string {
	var b strings.Builder
	b.Grow(len(label))
	capNext := true
	for _, r := range label {
		if unicode.IsSpace(r) || r == '-' || r == '/' {
			capNext = true
			b.WriteRune(r)
			continue
		}
		if capNext && unicode.IsLetter(r) {
			b.WriteRune(unicode.ToTitle(r))
			capNext = false
			continue
		}
		b.WriteRune(r)
		capNext = false
	}
	return b.String()
}

func cleanGoogleCategories(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	parts := make([]string, 0, len(raw))
	for _, cat := range raw {
		for _, seg := range strings.Split(cat, " / ") {
			seg = strings.TrimSpace(seg)
			if seg == "" || strings.EqualFold(seg, "general") {
				continue
			}
			parts = append(parts, seg)
		}
	}
	return cleanSubjects(parts)
}

func extractHardcoverGenres(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var grouped map[string][]struct {
		Tag string `json:"tag"`
	}
	if err := json.Unmarshal(raw, &grouped); err != nil {
		return nil
	}
	items := grouped["Genre"]
	if len(items) == 0 {
		return nil
	}
	tags := make([]string, 0, min(len(items), maxHardcoverGenres))
	for _, item := range items {
		t := strings.TrimSpace(item.Tag)
		if t == "" {
			continue
		}
		tags = append(tags, t)
		if len(tags) >= maxHardcoverGenres {
			break
		}
	}
	return cleanSubjects(tags)
}

func mergeHardcover(cand, hc *library.CandidateBook) *library.CandidateBook {
	if cand == nil {
		return hc
	}
	if cand.SeriesName == "" && hc.SeriesName != "" {
		cand.SeriesName = hc.SeriesName
		cand.SeriesPosition = hc.SeriesPosition
	}
	if cand.HardcoverBookID == nil && hc.HardcoverBookID != nil {
		cand.HardcoverBookID = hc.HardcoverBookID
	}
	if cand.CoverURL == "" && hc.CoverURL != "" {
		cand.CoverURL = hc.CoverURL
	}
	if cand.Description == "" && hc.Description != "" {
		cand.Description = hc.Description
	}
	if len(hc.Genres) > 0 {
		cand.Genres = hc.Genres
	}
	return cand
}
