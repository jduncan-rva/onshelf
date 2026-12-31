package importer

import (
	"context"
	"io"
	"regexp"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/library"
)

var storyGraph = csvSource{
	name: "storygraph", label: "StoryGraph", required: []string{"Title"},
	header: canonicalHeader, interpret: interpretStoryGraphRow,
}

func ImportStoryGraphCSV(ctx context.Context, store *library.Store, userID string, r io.Reader) (*Summary, error) {
	return importCSV(ctx, store, userID, r, storyGraph)
}

var escapedFormula = regexp.MustCompile(`^'+[=+\-@\t\r]`)

// unescapeFormula reverses the exporter's formula neutralization by removing
// exactly one leading apostrophe; other cells (e.g. "'Salem's Lot") are kept.
func unescapeFormula(s string) string {
	if escapedFormula.MatchString(s) {
		return s[1:]
	}
	return s
}

func interpretStoryGraphRow(rawGet func(string) string) importRow {
	get := func(name string) string { return unescapeFormula(rawGet(name)) }
	i10, i13, validISBN := library.NormalizeISBN(get("ISBN/UID"))
	isbn := ""
	if validISBN {
		isbn = i13
		if isbn == "" {
			isbn = i10
		}
	}
	authors := mergeAuthors(get("Authors"), get("Contributors"))
	status := mapStoryGraphStatus(get("Read Status"))
	rating := parseQuarterStar(get("Star Rating"))
	tags := splitList(get("Tags"))
	impression, overflow := library.LegacyImpression(splitList(get("Moods")), get("Pace"))
	in := importRow{
		work: library.CreateWorkInput{
			Title: get("Title"), Authors: authors, ISBN: isbn,
			Format: library.NormalizeFormat(get("Format")), Status: status,
			Rating: rating, Tags: tags, EnrichmentStatus: "pending",
		},
		state: library.UserStateInput{
			Rating: rating, Tags: tags,
			Impression: impression, ImpressionOverflow: overflow,
		},
		runs:            parseDatesRead(get("Dates Read"), normalizeDate(get("Last Date Read")), status),
		contentWarnings: parseContentWarnings(get("Content Warnings"), get("Content Warning Description")),
	}
	if status != "none" {
		in.state.Status = &status // a blank or unknown status keeps the current status
	}
	if parseBool(get("Owned?")) {
		in.ownedMin = 1
	}
	in.runs, in.runsErr = addUndatedRuns(in.runs, get("Read Count"), status)
	if review := get("Review"); review != "" {
		in.state.Reflection = &review
	}
	if dateAdded := normalizeDate(get("Date Added")); dateAdded != "" {
		in.state.DateAdded = &dateAdded
	}
	return in
}

func parseContentWarnings(rawWarnings, rawDescription string) []library.ContentWarningInput {
	note := strings.TrimSpace(rawDescription)
	var out []library.ContentWarningInput
	for group := range strings.SplitSeq(rawWarnings, ";") {
		group = strings.TrimSpace(group)
		if group == "" {
			continue
		}
		severity, rest := parseSeverityGroup(group)
		for rawLabel := range strings.SplitSeq(rest, ",") {
			if label := strings.TrimSpace(rawLabel); label != "" {
				out = append(out, library.ContentWarningInput{
					Label:    label,
					Severity: severity,
					Note:     note,
				})
			}
		}
	}
	if len(out) == 0 && note != "" {
		return []library.ContentWarningInput{{Label: "Content warning", Note: note}}
	}
	return out
}

func parseSeverityGroup(group string) (severity, rest string) {
	prefix, after, ok := strings.Cut(group, ":")
	if !ok {
		return "", group
	}
	switch p := strings.ToLower(strings.TrimSpace(prefix)); p {
	case "graphic", "moderate", "minor":
		return p, after
	default:
		return "", group
	}
}

func mergeAuthors(primary, contributors string) []string {
	authors := splitList(primary)
	authors = append(authors, splitList(contributors)...)
	seen := make(map[string]bool)
	unique := authors[:0]
	for _, author := range authors {
		key := strings.ToLower(author)
		if !seen[key] {
			unique = append(unique, author)
			seen[key] = true
		}
	}
	return unique
}

func addUndatedRuns(runs []parsedRun, raw, status string) ([]parsedRun, error) {
	if status != "read" {
		return runs, nil
	}
	count, err := parseReadCount(raw)
	if err != nil {
		return runs, err
	}
	if count == 0 {
		return runs, nil
	}
	finished := 0
	for _, run := range runs {
		if run.status == "finished" && run.finished != "" {
			finished++
		}
	}
	for i := 0; i < count-finished; i++ {
		runs = append(runs, parsedRun{status: "finished", ordinal: i + 1})
	}
	return runs, nil
}

// canonicalHeader lowercases a header and maps the legacy "Author" column
// onto "Authors", the name real StoryGraph exports use.
func canonicalHeader(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	if h == "author" {
		return "authors"
	}
	return h
}

func parseDatesRead(datesRead, lastDateRead, readStatus string) []parsedRun {
	var out []parsedRun
	for token := range strings.SplitSeq(datesRead, ",") {
		if run, ok := parseDateToken(strings.TrimSpace(token), readStatus); ok {
			out = append(out, run)
		}
	}
	if len(out) == 0 && lastDateRead != "" {
		switch readStatus {
		case "read":
			out = append(out, parsedRun{finished: lastDateRead, status: "finished"})
		case "dnf":
			out = append(out, parsedRun{finished: lastDateRead, status: "dnf"})
		}
	}
	return out
}

func parseDateToken(token, readStatus string) (parsedRun, bool) {
	if idx := strings.Index(token, "-"); idx > 0 && idx+1 < len(token) && strings.Count(token, "/") >= 2 {
		started := normalizeDate(token[:idx])
		finished := normalizeDate(token[idx+1:])
		if finished != "" {
			return parsedRun{started: started, finished: finished, status: "finished"}, true
		}
		return parsedRun{started: started, status: "reading"}, started != ""
	}
	date := normalizeDate(token)
	if date == "" {
		return parsedRun{}, false
	}
	switch readStatus {
	case "reading":
		return parsedRun{started: date, status: "reading"}, true
	case "dnf":
		return parsedRun{finished: date, status: "dnf"}, true
	default:
		return parsedRun{finished: date, status: "finished"}, true
	}
}

func mapStoryGraphStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "to-read", "want to read", "tbr":
		return "tbr"
	case "currently-reading", "currently reading", "reading":
		return "reading"
	case "read":
		return "read"
	case "did-not-finish", "dnf":
		return "dnf"
	default:
		return "none"
	}
}

func parseBool(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "yes", "true", "1", "y", "owned":
		return true
	}
	return false
}
