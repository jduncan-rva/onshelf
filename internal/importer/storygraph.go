package importer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/library"
)

type Summary struct {
	RowsProcessed int      `json:"rows_processed"`
	WorksCreated  int      `json:"works_created"`
	WorksUpdated  int      `json:"works_updated"`
	CopiesAdded   int      `json:"copies_added"`
	ReadRunsAdded int      `json:"read_runs_added"`
	Skipped       int      `json:"skipped"`
	Errors        []string `json:"errors,omitempty"`
}

const MaxCSVBytes = 25 << 20

var ErrCSVTooLarge = errors.New("StoryGraph CSV exceeds 25 MiB limit")

func readCSV(r io.Reader) (*csv.Reader, map[string]int, error) {
	raw, err := io.ReadAll(io.LimitReader(r, MaxCSVBytes+1))
	if err != nil {
		return nil, nil, fmt.Errorf("read csv: %w", err)
	}
	if len(raw) > MaxCSVBytes {
		return nil, nil, ErrCSVTooLarge
	}
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	cr := csv.NewReader(bytes.NewReader(raw))
	cr.FieldsPerRecord = -1
	cr.LazyQuotes = true
	headers, err := cr.Read()
	if err != nil {
		return nil, nil, fmt.Errorf("read csv header: %w", err)
	}
	col := make(map[string]int, len(headers))
	for i, h := range headers {
		col[canonicalHeader(h)] = i
	}
	if _, ok := col["title"]; !ok {
		return nil, nil, fmt.Errorf("missing required 'Title' column in StoryGraph CSV")
	}
	return cr, col, nil
}

func ImportStoryGraphCSV(ctx context.Context, store *library.Store, userID string, r io.Reader) (*Summary, error) {
	cr, col, err := readCSV(r)
	if err != nil {
		return nil, err
	}
	sum := &Summary{}
	for rowNum := 2; ; rowNum++ {
		row, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			sum.Errors = append(sum.Errors, fmt.Sprintf("row %d: %v", rowNum, err))
			sum.Skipped++
			continue
		}
		in := interpretRow(row, col)
		if in.work.Title == "" {
			sum.Skipped++
			continue
		}
		sum.RowsProcessed++
		persistRow(ctx, store, userID, rowNum, in, sum)
	}
	return sum, nil
}

type storyGraphRow struct {
	work  library.CreateWorkInput
	state library.UserStateInput
	owned bool
	runs  []parsedRun
}

func interpretRow(row []string, col map[string]int) storyGraphRow {
	get := func(name string) string {
		idx, ok := col[canonicalHeader(name)]
		if !ok || idx >= len(row) {
			return ""
		}
		return strings.TrimSpace(row[idx])
	}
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
	pace := get("Pace")
	in := storyGraphRow{
		work: library.CreateWorkInput{
			Title: get("Title"), Authors: authors, ISBN: isbn,
			Format: library.NormalizeFormat(get("Format")), Status: status,
			Rating: rating, Tags: tags, EnrichmentStatus: "pending",
		},
		state: library.UserStateInput{
			Status: &status, Rating: rating, Tags: tags,
			Moods: splitList(get("Moods")), Pace: &pace,
		},
		owned: parseBool(get("Owned?")),
		runs:  parseDatesRead(get("Dates Read"), normalizeDate(get("Last Date Read")), status),
	}
	in.runs = addUndatedRuns(in.runs, get("Read Count"), status)
	if review := get("Review"); review != "" {
		in.state.Review = &review
	}
	if dateAdded := normalizeDate(get("Date Added")); dateAdded != "" {
		in.state.DateAdded = &dateAdded
	}
	return in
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

func addUndatedRuns(runs []parsedRun, raw, status string) []parsedRun {
	if count, err := strconv.Atoi(raw); err == nil && count > 0 && status == "read" {
		finished := 0
		for _, run := range runs {
			if run.status == "finished" && run.finished != "" {
				finished++
			}
		}
		for i := 0; i < count-finished; i++ {
			runs = append(runs, parsedRun{status: "finished", ordinal: i + 1})
		}
	}
	return runs
}

func persistRow(ctx context.Context, store *library.Store, userID string, rowNum int, in storyGraphRow, sum *Summary) {
	report := func(effect string, err error) {
		sum.Errors = append(sum.Errors, fmt.Sprintf("row %d (%s) %s: %v", rowNum, in.work.Title, effect, err))
	}
	workID, created, err := store.CommitWork(ctx, userID, in.work)
	if err != nil {
		report("create work", err)
		sum.Skipped++
		return
	}
	if created {
		sum.WorksCreated++
	} else {
		sum.WorksUpdated++
	}
	if _, err := store.UpsertUserState(ctx, userID, workID, in.state); err != nil {
		report("user state", err)
	}
	if !in.owned && len(in.runs) == 0 {
		return
	}
	detail, err := store.GetWork(ctx, userID, workID)
	if err != nil {
		report("load work details", err)
		return
	}
	if in.owned && len(detail.Copies) == 0 {
		if err := addImportedCopy(ctx, store, userID, detail, in.work.Format); err != nil {
			report("copy", err)
		} else {
			sum.CopiesAdded++
		}
	}
	addImportedRuns(ctx, store, userID, detail, in, sum, report)
}

func addImportedCopy(ctx context.Context, store *library.Store, userID string, detail *library.WorkDetail, format string) error {
	if format == "unknown" || format == "ebook" || format == "audiobook" {
		format = "paperback"
	}
	editionID := ""
	if len(detail.Editions) > 0 {
		editionID = detail.Editions[0].ID
	}
	_, err := store.AddCopy(ctx, userID, detail.ID, library.CopyInput{
		EditionID: editionID, Format: format, Quantity: 1, Source: "storygraph",
	})
	return err
}

func addImportedRuns(ctx context.Context, store *library.Store, userID string, detail *library.WorkDetail, in storyGraphRow, sum *Summary, report func(string, error)) {
	existingKeys := make(map[string]bool)
	for _, er := range detail.ReadRuns {
		if er.Source == "storygraph" && er.SourceKey != "" {
			existingKeys[er.SourceKey] = true
		}
	}
	for _, rr := range in.runs {
		sk := makeSourceKey(detail.ID, rr.started, rr.finished, rr.status, rr.ordinal)
		if existingKeys[sk] {
			continue
		}
		_, err := store.AddReadRun(ctx, userID, detail.ID, library.ReadRunInput{
			Format: in.work.Format, Status: rr.status, StartedAt: rr.started,
			FinishedAt: rr.finished, Source: "storygraph", SourceKey: sk,
		})
		if err != nil {
			report("read run", err)
			continue
		}
		existingKeys[sk] = true
		sum.ReadRunsAdded++
	}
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

type parsedRun struct {
	started  string
	finished string
	status   string
	ordinal  int
}

func parseDatesRead(datesRead, lastDateRead, readStatus string) []parsedRun {
	var out []parsedRun
	for _, token := range strings.Split(datesRead, ",") {
		if run, ok := parseDateToken(strings.TrimSpace(token), readStatus); ok {
			out = append(out, run)
		}
	}
	if len(out) == 0 && lastDateRead != "" && (readStatus == "read" || readStatus == "dnf") {
		out = append(out, parsedRun{finished: lastDateRead, status: mapRunStatus(readStatus)})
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

func mapRunStatus(readStatus string) string {
	switch readStatus {
	case "read":
		return "finished"
	case "dnf":
		return "dnf"
	default:
		return "reading"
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

func normalizeDate(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "/", "-")
	parts := strings.Split(s, "-")
	if len(parts) == 3 && len(parts[0]) == 4 {
		m := parts[1]
		d := parts[2]
		if len(m) == 1 {
			m = "0" + m
		}
		if len(d) == 1 {
			d = "0" + d
		}
		return parts[0] + "-" + m + "-" + d
	}
	if len(s) >= 10 && s[4] == '-' && s[7] == '-' {
		return s[:10]
	}
	return ""
}

func parseQuarterStar(raw string) *float64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v <= 0 {
		return nil
	}
	// Snap cleanly to nearest 0.25 step within [0.25, 5.0].
	q := math.Round(v*4) / 4
	if q < 0.25 {
		q = 0.25
	}
	if q > 5.0 {
		q = 5.0
	}
	return &q
}

func parseBool(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "yes", "true", "1", "y", "owned":
		return true
	}
	return false
}

func splitList(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return []string{}
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func makeSourceKey(workID, started, finished, status string, ordinal int) string {
	key := workID + "|" + started + "|" + finished + "|" + status
	if started == "" && finished == "" {
		key += "|" + strconv.Itoa(ordinal)
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:12])
}
