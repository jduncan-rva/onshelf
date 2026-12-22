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
	// EnrichmentPending reports that some imported work is queued for enrichment
	// (new works, or existing works that gained an ISBN edition).
	EnrichmentPending bool `json:"-"`
}

// maxReadCount bounds undated run expansion from a single row.
const maxReadCount = 100

func parseReadCount(raw string) (int, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		if errors.Is(err, strconv.ErrRange) && !strings.HasPrefix(s, "-") {
			return 0, fmt.Errorf("read count %s exceeds limit of %d", s, maxReadCount)
		}
		return 0, nil
	}
	if n <= 0 {
		return 0, nil
	}
	if n > maxReadCount {
		return 0, fmt.Errorf("read count %d exceeds limit of %d", n, maxReadCount)
	}
	return n, nil
}

const MaxCSVBytes = 25 << 20

var ErrCSVTooLarge = errors.New("CSV exceeds 25 MiB limit")

type runPersister func(ctx context.Context, store *library.Store, userID string, detail *library.WorkDetail, source string, in importRow, sum *Summary, report func(string, error)) error

// csvSource holds the format-specific parts of an import; everything after
// interpret is shared, normalized persistence.
type csvSource struct {
	name        string   // read run and copy source
	label       string   // human name for errors
	required    []string // canonical header names
	header      func(string) string
	interpret   func(get func(string) string) importRow
	persistRuns runPersister // optional override; defaults to addImportedRuns
}

func (s csvSource) saveRuns(ctx context.Context, store *library.Store, userID string, detail *library.WorkDetail, in importRow, sum *Summary, report func(string, error)) error {
	if s.persistRuns != nil {
		return s.persistRuns(ctx, store, userID, detail, s.name, in, sum, report)
	}
	return addImportedRuns(ctx, store, userID, detail, s.name, in, sum, report)
}

// importRow is one normalized CSV row.
type importRow struct {
	work       library.CreateWorkInput
	state      library.UserStateInput
	ownedMin   int    // household quantity the row reports owning
	acquiredAt string // for a newly added copy
	runs       []parsedRun
	runsErr    error // reported instead of expanding runs
}

type parsedRun struct {
	started  string
	finished string
	status   string
	ordinal  int // >0 for deterministic undated runs
}

func importCSV(ctx context.Context, store *library.Store, userID string, r io.Reader, src csvSource) (*Summary, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cr, col, err := readCSV(r, src)
	if err != nil {
		return nil, err
	}
	sum := &Summary{}
	for rowNum := 2; ; rowNum++ {
		if err := ctx.Err(); err != nil {
			return sum, err
		}
		row, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			sum.Errors = append(sum.Errors, fmt.Sprintf("row %d: %v", rowNum, err))
			sum.Skipped++
			continue
		}
		if err := processCSVRow(ctx, store, userID, rowNum, src, col, row, sum); err != nil {
			return sum, err
		}
	}
	return sum, nil
}

func processCSVRow(ctx context.Context, store *library.Store, userID string, rowNum int, src csvSource, col map[string]int, row []string, sum *Summary) error {
	in := src.interpret(func(name string) string {
		idx, ok := col[src.header(name)]
		if !ok || idx >= len(row) {
			return ""
		}
		return strings.TrimSpace(row[idx])
	})
	if in.work.Title == "" {
		sum.Skipped++
		return nil
	}
	return persistRow(ctx, store, userID, rowNum, src, in, sum)
}

// reportOrCancel returns ctx.Err() if ctx is canceled; otherwise it records err
// via report and returns nil so callers continue with remaining input.
func reportOrCancel(ctx context.Context, effect string, err error, report func(string, error)) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	report(effect, err)
	return nil
}

func readCSV(r io.Reader, src csvSource) (*csv.Reader, map[string]int, error) {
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
		col[src.header(h)] = i
	}
	for _, name := range src.required {
		if _, ok := col[src.header(name)]; !ok {
			return nil, nil, fmt.Errorf("missing required '%s' column in %s CSV", name, src.label)
		}
	}
	return cr, col, nil
}

func persistRow(ctx context.Context, store *library.Store, userID string, rowNum int, src csvSource, in importRow, sum *Summary) error {
	report := func(effect string, err error) {
		sum.Errors = append(sum.Errors, fmt.Sprintf("row %d (%s) %s: %v", rowNum, in.work.Title, effect, err))
	}
	res, err := store.CommitWork(ctx, userID, in.work)
	if err != nil {
		if ctxErr := reportOrCancel(ctx, "create work", err, report); ctxErr != nil {
			return ctxErr
		}
		sum.RowsProcessed++
		sum.Skipped++
		return nil
	}
	sum.RowsProcessed++
	sum.EnrichmentPending = sum.EnrichmentPending || res.EnrichmentPending
	if res.Created {
		sum.WorksCreated++
	} else {
		sum.WorksUpdated++
	}
	if _, err := store.UpsertUserState(ctx, userID, res.WorkID, in.state); err != nil {
		if ctxErr := reportOrCancel(ctx, "user state", err, report); ctxErr != nil {
			return ctxErr
		}
	}
	if in.ownedMin == 0 && len(in.runs) == 0 && in.runsErr == nil {
		return nil
	}
	return persistRowDetails(ctx, store, userID, res, src, in, sum, report)
}

func persistRowDetails(ctx context.Context, store *library.Store, userID string, res library.CommitResult, src csvSource, in importRow, sum *Summary, report func(string, error)) error {
	detail, err := store.GetWork(ctx, userID, res.WorkID)
	if err != nil {
		return reportOrCancel(ctx, "load work details", err, report)
	}
	if in.ownedMin > 0 {
		added, err := addImportedCopy(ctx, store, userID, detail, res.EditionID, src.name, in)
		if err != nil {
			if ctxErr := reportOrCancel(ctx, "copy", err, report); ctxErr != nil {
				return ctxErr
			}
		} else if added {
			sum.CopiesAdded++
		}
	}
	if in.runsErr != nil {
		report("read run", in.runsErr)
	}
	return src.saveRuns(ctx, store, userID, detail, in, sum, report)
}

// addImportedCopy tops household ownership up to the reported minimum with a
// single quantity-bearing copy; existing copies are never changed.
func addImportedCopy(ctx context.Context, store *library.Store, userID string, detail *library.WorkDetail, editionID, source string, in importRow) (bool, error) {
	format := in.work.Format
	if format == "unknown" || format == "" {
		format = "paperback"
	}
	if editionID == "" && len(detail.Editions) > 0 {
		editionID = detail.Editions[0].ID
	}
	_, added, err := store.EnsureHouseholdCopies(ctx, userID, detail.ID, in.ownedMin, library.CopyInput{
		EditionID: editionID, Format: format, AcquiredAt: in.acquiredAt, Source: source,
	})
	return added, err
}

func addImportedRuns(ctx context.Context, store *library.Store, userID string, detail *library.WorkDetail, source string, in importRow, sum *Summary, report func(string, error)) error {
	existingKeys := make(map[string]bool)
	for _, er := range detail.ReadRuns {
		if er.Source == source && er.SourceKey != "" {
			existingKeys[er.SourceKey] = true
		}
	}
	for _, rr := range in.runs {
		if err := ctx.Err(); err != nil {
			return err
		}
		sk := runSourceKey(detail.ID, rr)
		if existingKeys[sk] {
			continue
		}
		_, err := store.AddReadRun(ctx, userID, detail.ID, library.ReadRunInput{
			Format: in.work.Format, Status: rr.status, StartedAt: rr.started,
			FinishedAt: rr.finished, Source: source, SourceKey: sk,
		})
		if err != nil {
			if ctxErr := reportOrCancel(ctx, "read run", err, report); ctxErr != nil {
				return ctxErr
			}
			continue
		}
		existingKeys[sk] = true
		sum.ReadRunsAdded++
	}
	return nil
}

func runSourceKey(workID string, rr parsedRun) string {
	key := workID + "|" + rr.started + "|" + rr.finished + "|" + rr.status
	if rr.started == "" && rr.finished == "" {
		key += "|" + strconv.Itoa(rr.ordinal)
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:12])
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
