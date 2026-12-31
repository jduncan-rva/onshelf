package importer

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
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
	ErrorsOmitted int      `json:"errors_omitted,omitempty"`
	// EnrichmentPending reports that some imported work is queued for enrichment
	// (new works, or existing works that gained an ISBN edition).
	EnrichmentPending bool `json:"-"`
	WorkLimitDenied   bool `json:"-"`
}

func (s *Summary) addError(msg string) {
	s.Errors = appendCapped(s.Errors, &s.ErrorsOmitted, MaxSummaryErrors, msg)
}

func appendCapped(list []string, omitted *int, max int, msg string) []string {
	if len(list) >= max {
		*omitted++
		return list
	}
	return append(list, msg)
}

const (
	MaxCSVBytes   = 25 << 20
	MaxCSVRows    = 25000
	MaxRunsPerRow = 250
	// maxReadCount bounds undated run expansion from a single row's Read Count.
	maxReadCount           = 100
	MaxSummaryErrors       = 100
	maxInMemoryImportBytes = 1 << 20 // 1 MiB before spilling to a temp file
)

var (
	ErrCSVTooLarge = errors.New("CSV exceeds 25 MiB limit")
	ErrTooManyRows = errors.New("CSV exceeds row limit")
	ErrTempFile    = errors.New("import temp file")
)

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

type runPersister func(ctx context.Context, store *library.Store, userID, workID, source string, in importRow, sum *Summary, report func(string, error)) error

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

func (s csvSource) saveRuns(ctx context.Context, store *library.Store, userID, workID string, in importRow, sum *Summary, report func(string, error)) error {
	if s.persistRuns != nil {
		return s.persistRuns(ctx, store, userID, workID, s.name, in, sum, report)
	}
	return addImportedRuns(ctx, store, userID, workID, s.name, in, sum, report)
}

// importRow is one normalized CSV row.
type importRow struct {
	work            library.CreateWorkInput
	state           library.UserStateInput
	ownedMin        int    // quantity the reader reports owning
	acquiredAt      string // for a newly added copy
	runs            []parsedRun
	runsErr         error // reported instead of expanding runs
	contentWarnings []library.ContentWarningInput
}

type parsedRun struct {
	started  string
	finished string
	status   string
	ordinal  int // >0 for undated runs, >1 for repeated dated runs
}

func importCSV(ctx context.Context, store *library.Store, userID string, r io.Reader, src csvSource) (*Summary, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cr, col, cleanup, err := readCSV(r, src)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	sum := &Summary{}
	for rowNum := 2; ; rowNum++ {
		if err := ctx.Err(); err != nil {
			return sum, err
		}
		row, err := cr.Read()
		if err == io.EOF {
			break
		}
		if errors.Is(err, ErrTempFile) {
			return sum, err
		}
		if rowNum-1 > MaxCSVRows {
			return sum, fmt.Errorf("%w (%d)", ErrTooManyRows, MaxCSVRows)
		}
		if err != nil {
			sum.addError(fmt.Sprintf("row %d: %v", rowNum, err))
			sum.Skipped++
			continue
		}
		if err := processCSVRow(ctx, store, userID, rowNum, src, col, row, sum); err != nil {
			return sum, err
		}
	}
	return sum, nil
}

func checkStoryGraphDatesRead(raw string) error {
	tokens := 0
	for {
		tok, rest, found := strings.Cut(raw, ",")
		if strings.TrimSpace(tok) != "" {
			tokens++
			if tokens > MaxRunsPerRow {
				return fmt.Errorf("row has more than %d read dates (limit %d)", MaxRunsPerRow, MaxRunsPerRow)
			}
		}
		if !found {
			return nil
		}
		raw = rest
	}
}

func interpretRowWithCaps(src csvSource, get func(string) string) importRow {
	var datesErr error
	if src.name == "storygraph" {
		if datesErr = checkStoryGraphDatesRead(get("Dates Read")); datesErr != nil {
			orig := get
			get = func(name string) string {
				if strings.EqualFold(name, "Dates Read") || strings.EqualFold(name, "Last Date Read") {
					return ""
				}
				return orig(name)
			}
		}
	}
	in := src.interpret(get)
	if datesErr != nil {
		in.runs = nil
		in.runsErr = datesErr
	}
	return in
}

func processCSVRow(ctx context.Context, store *library.Store, userID string, rowNum int, src csvSource, col map[string]int, row []string, sum *Summary) error {
	get := func(name string) string {
		idx, ok := col[src.header(name)]
		if !ok || idx >= len(row) {
			return ""
		}
		return strings.TrimSpace(row[idx])
	}
	in := interpretRowWithCaps(src, get)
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

func wrapTempFileErr(op string, err error) error {
	if err == nil || errors.Is(err, ErrTempFile) {
		return err
	}
	return fmt.Errorf("%w: %s: %w", ErrTempFile, op, err)
}

type tempFileReader struct{ r io.Reader }

func (t tempFileReader) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	if err != nil && err != io.EOF {
		return n, wrapTempFileErr("read", err)
	}
	return n, err
}

// BoundedReader marks a reader whose caller has already enforced MaxCSVBytes
// on the whole payload (e.g. an http.MaxBytesReader over a multipart request),
// so the importer reads it once instead of pre-scanning it again.
type BoundedReader struct{ io.Reader }

// openBoundedReader verifies r does not exceed MaxCSVBytes without buffering
// the whole payload in memory, returning a reader positioned at the start.
func openBoundedReader(r io.Reader) (io.Reader, func(), error) {
	if b, ok := r.(BoundedReader); ok {
		return b.Reader, func() {}, nil
	}
	if rs, ok := r.(io.ReadSeeker); ok {
		_, isFile := r.(*os.File)
		wrap := func(op string, err error) error {
			if isFile {
				return wrapTempFileErr(op, err)
			}
			return err
		}
		start, err := rs.Seek(0, io.SeekCurrent)
		if err != nil {
			return nil, nil, wrap("seek", err)
		}
		n, err := io.Copy(io.Discard, io.LimitReader(rs, MaxCSVBytes+1))
		if err != nil {
			return nil, nil, wrap("read", err)
		}
		if n > MaxCSVBytes {
			return nil, nil, ErrCSVTooLarge
		}
		if _, err := rs.Seek(start, io.SeekStart); err != nil {
			return nil, nil, wrap("seek", err)
		}
		if isFile {
			return tempFileReader{r: rs}, func() {}, nil
		}
		return rs, func() {}, nil
	}
	return spoolBoundedReader(r)
}

type spoolWriter struct{ w io.Writer }

func (s spoolWriter) Write(p []byte) (int, error) {
	n, err := s.w.Write(p)
	if err != nil {
		return n, wrapTempFileErr("write", err)
	}
	return n, nil
}

func spoolBoundedReader(r io.Reader) (io.Reader, func(), error) {
	limited := io.LimitReader(r, MaxCSVBytes+1)
	var mem bytes.Buffer
	n, err := io.Copy(&mem, io.LimitReader(limited, maxInMemoryImportBytes+1))
	if err != nil {
		return nil, nil, err
	}
	if n <= maxInMemoryImportBytes {
		return bytes.NewReader(mem.Bytes()), func() {}, nil
	}
	tmp, err := os.CreateTemp("", "onshelf-import-*")
	if err != nil {
		return nil, nil, wrapTempFileErr("create", err)
	}
	cleanup := func() {
		name := tmp.Name()
		_ = tmp.Close()
		_ = os.Remove(name)
	}
	sw := spoolWriter{w: tmp}
	if _, err := io.Copy(sw, &mem); err != nil {
		cleanup()
		return nil, nil, err
	}
	rest, err := io.Copy(sw, io.LimitReader(limited, MaxCSVBytes+1-n))
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	if n+rest > MaxCSVBytes {
		cleanup()
		return nil, nil, ErrCSVTooLarge
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		cleanup()
		return nil, nil, wrapTempFileErr("seek", err)
	}
	return tempFileReader{r: tmp}, cleanup, nil
}

func skipUTF8BOM(r io.Reader) *bufio.Reader {
	br := bufio.NewReader(r)
	if b, err := br.Peek(3); err == nil && bytes.Equal(b, []byte{0xEF, 0xBB, 0xBF}) {
		_, _ = br.Discard(3)
	}
	return br
}

func readCSV(r io.Reader, src csvSource) (*csv.Reader, map[string]int, func(), error) {
	stream, cleanup, err := openBoundedReader(r)
	if err != nil {
		if errors.Is(err, ErrTempFile) {
			return nil, nil, nil, err
		}
		return nil, nil, nil, fmt.Errorf("read csv: %w", err)
	}
	cr := csv.NewReader(skipUTF8BOM(stream))
	cr.FieldsPerRecord = -1
	cr.LazyQuotes = true
	headers, err := cr.Read()
	if err != nil {
		cleanup()
		if errors.Is(err, ErrTempFile) {
			return nil, nil, nil, err
		}
		return nil, nil, nil, fmt.Errorf("read csv header: %w", err)
	}
	col := make(map[string]int, len(headers))
	for i, h := range headers {
		col[src.header(h)] = i
	}
	for _, name := range src.required {
		if _, ok := col[src.header(name)]; !ok {
			cleanup()
			return nil, nil, nil, fmt.Errorf("missing required '%s' column in %s CSV", name, src.label)
		}
	}
	return cr, col, cleanup, nil
}

func persistRow(ctx context.Context, store *library.Store, userID string, rowNum int, src csvSource, in importRow, sum *Summary) error {
	report := func(effect string, err error) {
		if errors.Is(err, library.ErrWorkLimit) {
			sum.WorkLimitDenied = true
		}
		sum.addError(fmt.Sprintf("row %d (%s) %s: %v", rowNum, in.work.Title, effect, err))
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
	if err := persistContentWarnings(ctx, store, userID, res.WorkID, src.label, in.contentWarnings, report); err != nil {
		return err
	}
	if in.ownedMin == 0 && len(in.runs) == 0 && in.runsErr == nil {
		return nil
	}
	return persistRowDetails(ctx, store, userID, res, src, in, sum, report)
}

func persistContentWarnings(ctx context.Context, store *library.Store, userID, workID, source string, warnings []library.ContentWarningInput, report func(string, error)) error {
	if len(warnings) == 0 {
		return nil
	}
	if err := store.ImportContentWarnings(ctx, userID, workID, warnings, source); err != nil {
		return reportOrCancel(ctx, "content warnings", err, report)
	}
	return nil
}

func persistRowDetails(ctx context.Context, store *library.Store, userID string, res library.CommitResult, src csvSource, in importRow, sum *Summary, report func(string, error)) error {
	if in.ownedMin > 0 {
		added, err := addImportedCopy(ctx, store, userID, res.WorkID, res.EditionID, src.name, in)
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
	if len(in.runs) > MaxRunsPerRow {
		if in.runsErr == nil {
			report("read run", fmt.Errorf("row has %d read runs, exceeds limit of %d", len(in.runs), MaxRunsPerRow))
		}
		return nil
	}
	return src.saveRuns(ctx, store, userID, res.WorkID, in, sum, report)
}

// addImportedCopy tops caller ownership up to the reported minimum with a
// single quantity-bearing copy; existing copies are never changed.
func addImportedCopy(ctx context.Context, store *library.Store, userID, workID, editionID, source string, in importRow) (bool, error) {
	format := in.work.Format
	if format == "unknown" || format == "" {
		format = "paperback"
	}
	if editionID == "" {
		editions, err := store.ListEditions(ctx, workID)
		if err != nil {
			return false, err
		}
		editionID = fallbackCopyEditionID(editions, format)
	}
	_, added, err := store.EnsureOwnedCopies(ctx, userID, workID, in.ownedMin, library.CopyInput{
		EditionID: editionID, Format: format, AcquiredAt: in.acquiredAt, Source: source,
	})
	return added, err
}

func fallbackCopyEditionID(editions []library.Edition, format string) string {
	for _, ed := range editions {
		if format == "audiobook" || ed.Format != "audiobook" {
			return ed.ID
		}
	}
	return ""
}

func addImportedRuns(ctx context.Context, store *library.Store, userID, workID, source string, in importRow, sum *Summary, report func(string, error)) error {
	if len(in.runs) == 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	existingKeys, err := store.ListReadRunSourceKeys(ctx, userID, workID, source)
	if err != nil {
		return reportOrCancel(ctx, "read run", err, report)
	}
	occurrences := make(map[parsedRun]int, len(in.runs))
	for _, rr := range in.runs {
		if err := ctx.Err(); err != nil {
			return err
		}
		sk := nextRunSourceKey(workID, rr, occurrences)
		if existingKeys[sk] {
			continue
		}
		_, err := store.AddReadRun(ctx, userID, workID, library.ReadRunInput{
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

func nextRunSourceKey(workID string, rr parsedRun, occurrences map[parsedRun]int) string {
	if rr.started != "" || rr.finished != "" {
		occurrences[rr]++
		if occurrences[rr] > 1 {
			rr.ordinal = occurrences[rr]
		}
	}
	return runSourceKey(workID, rr)
}

func runSourceKey(workID string, rr parsedRun) string {
	key := workID + "|" + rr.started + "|" + rr.finished + "|" + rr.status
	if (rr.started == "" && rr.finished == "") || rr.ordinal > 1 {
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
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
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
	out := []string{}
	for p := range strings.SplitSeq(raw, ",") {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}
