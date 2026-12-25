package importer

import (
	"context"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/library"
)

var goodreads = csvSource{
	name: "goodreads", label: "Goodreads", required: []string{"Title", "Author", "Exclusive Shelf"},
	header: func(h string) string { return strings.ToLower(strings.TrimSpace(h)) }, interpret: interpretGoodreadsRow,
	persistRuns: reconcileGoodreadsRuns,
}

var (
	htmlBreakRe             = regexp.MustCompile(`(?i)<br\s*/?>`)
	labelRe                 = regexp.MustCompile(`[^a-z]+`)
	goodreadsSeriesSuffixRe = regexp.MustCompile(`^(.+?)\s+\(([^()#]+?)(?:,\s*|\s+)#(\d+(?:\.\d+)?)\)$`)
)

// ImportGoodreadsCSV imports a standard Goodreads library export for userID.
func ImportGoodreadsCSV(ctx context.Context, store *library.Store, userID string, r io.Reader) (*Summary, error) {
	return importCSV(ctx, store, userID, r, goodreads)
}

func interpretGoodreadsRow(get func(string) string) importRow {
	shelves := splitList(get("Bookshelves"))
	status := goodreadsStatus(get("Exclusive Shelf"), shelves)
	rating := parseQuarterStar(get("My Rating"))
	tags := make([]string, 0, len(shelves))
	for _, shelf := range shelves {
		if s := strings.ToLower(shelf); s != "read" && s != "currently-reading" && s != "to-read" {
			tags = append(tags, shelf)
		}
	}
	editionYear := positiveInt(get("Year Published"))
	workYear := positiveInt(get("Original Publication Year"))
	if workYear == nil {
		workYear = editionYear
	}
	title, seriesName, seriesPos := parseGoodreadsTitleSeries(get("Title"))
	in := importRow{
		work: library.CreateWorkInput{
			Title: title, SeriesName: seriesName, SeriesPosition: seriesPos,
			Authors: goodreadsAuthors(get("Author"), get("Additional Authors")),
			ISBN:    goodreadsISBN(get("ISBN13"), get("ISBN")), Format: library.NormalizeFormat(get("Binding")),
			Publisher: get("Publisher"), PageCount: positiveInt(get("Number of Pages")),
			FirstPublishedYear: workYear, EditionPublishedYear: editionYear, FillMissing: true,
			Status: status, Rating: rating, Tags: tags, EnrichmentStatus: "pending",
		},
		state:      library.UserStateInput{Rating: rating, Tags: tags},
		acquiredAt: normalizeDate(get("Original Purchase Date")),
	}
	if status != "none" {
		in.state.Status = &status // an unrecognized custom shelf keeps the current status
	}
	if owned := positiveInt(get("Owned Copies")); owned != nil {
		in.ownedMin = *owned
	}
	if reflection := library.MergeReflection(plainText(get("My Review")), plainText(get("Private Notes"))); reflection != "" {
		in.state.Reflection = &reflection
	}
	if dateAdded := normalizeDate(get("Date Added")); dateAdded != "" {
		in.state.DateAdded = &dateAdded
	}
	in.runs, in.runsErr = goodreadsRuns(normalizeDate(get("Date Read")), get("Read Count"))
	return in
}

// goodreadsRuns returns a dated finished run for Date Read plus deterministic
// undated finished runs so the total reaches Read Count. Dates are never invented.
func goodreadsRuns(dateRead, rawCount string) ([]parsedRun, error) {
	var runs []parsedRun
	if dateRead != "" {
		runs = append(runs, parsedRun{finished: dateRead, status: "finished"})
	}
	count, err := parseReadCount(rawCount)
	if err != nil {
		return runs, err
	}
	for ordinal := 1; len(runs) < count; ordinal++ {
		runs = append(runs, parsedRun{status: "finished", ordinal: ordinal})
	}
	return runs, nil
}

func reconcileGoodreadsRuns(ctx context.Context, store *library.Store, userID string, detail *library.WorkDetail, source string, in importRow, sum *Summary, report func(string, error)) error {
	// An invalid Read Count is reported by persistRow; a truncated in.runs must
	// never be sent as a count snapshot that would prune existing runs.
	if in.runsErr != nil || len(in.runs) == 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	requested := make([]library.ReadRunInput, 0, len(in.runs))
	for _, rr := range in.runs {
		requested = append(requested, library.ReadRunInput{
			Format:     in.work.Format,
			Status:     rr.status,
			FinishedAt: rr.finished,
			Source:     source,
			SourceKey:  runSourceKey(detail.ID, rr),
		})
	}
	added, err := store.ReconcileGoodreadsRuns(ctx, userID, detail.ID, requested)
	if err != nil {
		return reportOrCancel(ctx, "read run", err, report)
	}
	sum.ReadRunsAdded += added
	return nil
}

func goodreadsStatus(exclusive string, shelves []string) string {
	if isDNFLabel(exclusive) {
		return "dnf"
	}
	for _, shelf := range shelves {
		if isDNFLabel(shelf) {
			return "dnf"
		}
	}
	switch strings.ToLower(strings.TrimSpace(exclusive)) {
	case "read":
		return "read"
	case "currently-reading":
		return "reading"
	case "to-read":
		return "tbr"
	}
	return "none"
}

func isDNFLabel(raw string) bool {
	switch labelRe.ReplaceAllString(strings.ToLower(raw), "") {
	case "dnf", "didnotfinish", "didntfinish", "abandoned":
		return true
	}
	return false
}

// goodreadsISBN strips Excel ="..." wrappers and returns the first valid ISBN, normalized to ISBN13.
func goodreadsISBN(candidates ...string) string {
	for _, raw := range candidates {
		raw = strings.Trim(strings.TrimPrefix(strings.TrimSpace(raw), "="), `"`)
		if _, i13, ok := library.NormalizeISBN(raw); ok {
			return i13
		}
	}
	return ""
}

func goodreadsAuthors(primary, additional string) []string {
	authors := []string{}
	if primary != "" {
		authors = append(authors, primary)
	}
	for _, name := range splitList(additional) {
		if !strings.EqualFold(name, primary) {
			authors = append(authors, name)
		}
	}
	return authors
}

func plainText(raw string) string {
	return strings.TrimSpace(htmlBreakRe.ReplaceAllString(raw, "\n"))
}

// parseGoodreadsTitleSeries extracts an unambiguous trailing Goodreads series
// suffix such as "(Series Name, #1)", "(Series Name, #2.5)", or
// "(Series Name #1)". Non-series parentheticals, malformed or range suffixes,
// and suffixes leaving an empty title or normalized series name stay verbatim.
func parseGoodreadsTitleSeries(raw string) (title, series string, position *float64) {
	m := goodreadsSeriesSuffixRe.FindStringSubmatch(strings.TrimSpace(raw))
	if m == nil {
		return raw, "", nil
	}
	cleaned := strings.TrimSpace(m[1])
	name := strings.TrimSpace(m[2])
	if cleaned == "" || library.NormalizeText(name) == "" {
		return raw, "", nil
	}
	pos, err := strconv.ParseFloat(m[3], 64)
	if err != nil || math.IsNaN(pos) || math.IsInf(pos, 0) {
		return raw, "", nil
	}
	return cleaned, name, &pos
}

func positiveInt(raw string) *int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n <= 0 {
		return nil
	}
	return &n
}
