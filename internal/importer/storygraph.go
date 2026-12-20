package importer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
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

func ImportStoryGraphCSV(ctx context.Context, store *library.Store, userID string, r io.Reader) (*Summary, error) {
	raw, err := io.ReadAll(io.LimitReader(r, 25<<20))
	if err != nil {
		return nil, fmt.Errorf("read csv: %w", err)
	}
	// Strip UTF-8 BOM if present.
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})

	cr := csv.NewReader(bytes.NewReader(raw))
	cr.FieldsPerRecord = -1
	cr.LazyQuotes = true

	headers, err := cr.Read()
	if err != nil {
		return nil, fmt.Errorf("read csv header: %w", err)
	}
	col := make(map[string]int, len(headers))
	for i, h := range headers {
		col[canonicalHeader(h)] = i
	}
	if _, ok := col["title"]; !ok {
		return nil, fmt.Errorf("missing required 'Title' column in StoryGraph CSV")
	}

	get := func(row []string, name string) string {
		idx, ok := col[canonicalHeader(name)]
		if !ok || idx >= len(row) {
			return ""
		}
		return strings.TrimSpace(row[idx])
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
		title := get(row, "Title")
		if title == "" {
			sum.Skipped++
			continue
		}
		sum.RowsProcessed++

		authors := splitList(get(row, "Authors"))
		isbnRaw := get(row, "ISBN/UID")
		i10, i13, validISBN := library.NormalizeISBN(isbnRaw)
		isbnToStore := ""
		if validISBN {
			if i13 != "" {
				isbnToStore = i13
			} else {
				isbnToStore = i10
			}
		}
		format := library.NormalizeFormat(get(row, "Format"))
		status := mapStoryGraphStatus(get(row, "Read Status"))
		dateAdded := normalizeDate(get(row, "Date Added"))
		lastDateRead := normalizeDate(get(row, "Last Date Read"))
		datesReadRaw := get(row, "Dates Read")
		rating := parseQuarterStar(get(row, "Star Rating"))
		review := get(row, "Review")
		tags := splitList(get(row, "Tags"))
		moods := splitList(get(row, "Moods"))
		pace := get(row, "Pace")
		owned := parseBool(get(row, "Owned?"))

		primaryAuthor := ""
		if len(authors) > 0 {
			primaryAuthor = authors[0]
		}
		existingID, _, err := store.FindWorkByMatch(ctx, i10, i13, "", title, primaryAuthor)
		if err != nil {
			sum.Errors = append(sum.Errors, fmt.Sprintf("row %d (%s): %v", rowNum, title, err))
			sum.Skipped++
			continue
		}

		detail, err := store.CreateWork(ctx, userID, library.CreateWorkInput{
			Title:            title,
			Authors:          authors,
			ISBN:             isbnToStore,
			Format:           format,
			Status:           status,
			Rating:           rating,
			Tags:             tags,
			EnrichmentStatus: "pending",
		})
		if err != nil {
			sum.Errors = append(sum.Errors, fmt.Sprintf("row %d (%s): %v", rowNum, title, err))
			sum.Skipped++
			continue
		}
		if existingID == "" {
			sum.WorksCreated++
		} else {
			sum.WorksUpdated++
		}

		// Ensure personal user_book state has full StoryGraph metadata.
		st := status
		inState := library.UserStateInput{
			Status: &st,
			Rating: rating,
			Tags:   tags,
			Moods:  moods,
			Pace:   &pace,
		}
		if review != "" {
			inState.Review = &review
		}
		if dateAdded != "" {
			inState.DateAdded = &dateAdded
		}
		if _, err := store.UpsertUserState(ctx, userID, detail.ID, inState); err != nil {
			sum.Errors = append(sum.Errors, fmt.Sprintf("row %d (%s) user state: %v", rowNum, title, err))
		}

		// Idempotently add an imported copy when Owned? is true.
		if owned {
			hasImported := false
			for _, c := range detail.Copies {
				if c.Source == "storygraph" {
					hasImported = true
					break
				}
			}
			if !hasImported && len(detail.Copies) == 0 {
				copyFormat := format
				if copyFormat == "unknown" || copyFormat == "ebook" || copyFormat == "audiobook" {
					// Still respect explicit print format if present.
					if format == "hardcover" || format == "paperback" {
						copyFormat = format
					} else {
						copyFormat = "paperback"
					}
				}
				edID := ""
				if len(detail.Editions) > 0 {
					edID = detail.Editions[0].ID
				}
				if _, err := store.AddCopy(ctx, userID, detail.ID, library.CopyInput{
					EditionID: edID,
					Format:    copyFormat,
					Quantity:  1,
					Source:    "storygraph",
				}); err == nil {
					sum.CopiesAdded++
				}
			}
		}

		// Parse multi-range Dates Read into deterministic idempotent read_runs.
		runs := parseDatesRead(datesReadRaw, lastDateRead, status)
		existingKeys := make(map[string]bool)
		for _, er := range detail.ReadRuns {
			if er.Source == "storygraph" && er.SourceKey != "" {
				existingKeys[er.SourceKey] = true
			}
		}
		for _, rr := range runs {
			sk := makeSourceKey(detail.ID, rr.started, rr.finished, rr.status)
			if existingKeys[sk] {
				continue
			}
			_, err := store.AddReadRun(ctx, userID, detail.ID, library.ReadRunInput{
				Format:     format,
				Status:     rr.status,
				StartedAt:  rr.started,
				FinishedAt: rr.finished,
				Source:     "storygraph",
				SourceKey:  sk,
			})
			if err == nil {
				existingKeys[sk] = true
				sum.ReadRunsAdded++
			}
		}
	}

	return sum, nil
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
}

func parseDatesRead(datesRead, lastDateRead, readStatus string) []parsedRun {
	var out []parsedRun
	if strings.TrimSpace(datesRead) != "" {
		parts := strings.Split(datesRead, ",")
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			if idx := strings.Index(p, "-"); idx > 0 && idx+1 < len(p) && strings.Count(p, "/") >= 2 {
				left := strings.TrimSpace(p[:idx])
				right := strings.TrimSpace(p[idx+1:])
				s := normalizeDate(left)
				f := normalizeDate(right)
				if f != "" {
					out = append(out, parsedRun{started: s, finished: f, status: "finished"})
				} else if s != "" {
					out = append(out, parsedRun{started: s, status: "reading"})
				}
				continue
			}
			d := normalizeDate(p)
			if d != "" {
				st := "finished"
				if readStatus == "reading" {
					st = "reading"
				} else if readStatus == "dnf" {
					st = "dnf"
				}
				if st == "reading" {
					out = append(out, parsedRun{started: d, status: st})
				} else {
					out = append(out, parsedRun{finished: d, status: st})
				}
			}
		}
	}
	if len(out) == 0 && lastDateRead != "" && (readStatus == "read" || readStatus == "dnf") {
		out = append(out, parsedRun{finished: lastDateRead, status: mapRunStatus(readStatus)})
	}
	return out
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

func makeSourceKey(workID, started, finished, status string) string {
	sum := sha256.Sum256([]byte(workID + "|" + started + "|" + finished + "|" + status))
	return hex.EncodeToString(sum[:12])
}
