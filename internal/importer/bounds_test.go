package importer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/library"
)

type nonSeekReader struct{ r io.Reader }

func (n nonSeekReader) Read(p []byte) (int, error) { return n.r.Read(p) }

func TestCSVImportRowLimit(t *testing.T) {
	t.Parallel()
	_, store, userID := importFixture(t)
	var b strings.Builder
	b.WriteString("Title,Authors\n")
	// Empty titles skip DB writes so testing the full MaxCSVRows+1 cap stays fast.
	for range MaxCSVRows + 1 {
		b.WriteString(",Writer\n")
	}
	sum, err := ImportStoryGraphCSV(context.Background(), store, userID, strings.NewReader(b.String()))
	if !errors.Is(err, ErrTooManyRows) {
		t.Fatalf("err = %v, want ErrTooManyRows", err)
	}
	if sum == nil || sum.Skipped != MaxCSVRows {
		t.Fatalf("summary = %+v, want Skipped=%d", sum, MaxCSVRows)
	}
}

type secondPassErrReader struct {
	data   []byte
	offset int64
	seeks  int
	err    error
}

func (r *secondPassErrReader) Seek(offset int64, whence int) (int64, error) {
	var next int64
	switch whence {
	case io.SeekStart:
		next = offset
	case io.SeekCurrent:
		next = r.offset + offset
	case io.SeekEnd:
		next = int64(len(r.data)) + offset
	default:
		return 0, errors.New("invalid whence")
	}
	if next < 0 {
		return 0, errors.New("negative position")
	}
	r.offset = next
	if whence == io.SeekStart && offset == 0 {
		r.seeks++
	}
	return r.offset, nil
}

func (r *secondPassErrReader) Read(p []byte) (int, error) {
	if r.offset >= int64(len(r.data)) {
		if r.seeks > 0 {
			return 0, r.err
		}
		return 0, io.EOF
	}
	n := copy(p, r.data[r.offset:])
	r.offset += int64(n)
	return n, nil
}

func TestCSVImportTempFileErrorAfterMaxRows(t *testing.T) {
	t.Parallel()
	_, store, userID := importFixture(t)
	var b strings.Builder
	b.WriteString("Title,Authors\n")
	// Empty titles skip DB writes so reaching the MaxCSVRows boundary stays fast.
	for range MaxCSVRows {
		b.WriteString(",Writer\n")
	}
	ioBoom := errors.New("i/o error after max rows")
	r := &secondPassErrReader{
		data: []byte(b.String()),
		err:  wrapTempFileErr("read", ioBoom),
	}
	sum, err := ImportStoryGraphCSV(context.Background(), store, userID, r)
	if !errors.Is(err, ErrTempFile) || !errors.Is(err, ioBoom) {
		t.Fatalf("err = %v, want errors.Is ErrTempFile wrapping ioBoom", err)
	}
	if errors.Is(err, ErrTooManyRows) {
		t.Fatalf("err = %v, must not be ErrTooManyRows", err)
	}
	if sum == nil || sum.Skipped != MaxCSVRows {
		t.Fatalf("summary = %+v, want Skipped=%d", sum, MaxCSVRows)
	}
}

func TestStoryGraphDatesReadCap(t *testing.T) {
	t.Parallel()
	_, store, userID := importFixture(t)
	ctx := context.Background()
	dates := func(n int) string {
		parts := make([]string, n)
		for i := range n {
			parts[i] = fmt.Sprintf("2024/%02d/%02d", (i/28)%12+1, i%28+1)
		}
		return strings.Join(parts, ",")
	}
	csvData := "Title,Authors,Read Status,Dates Read\n" +
		fmt.Sprintf("AtLimit,Writer,read,\"%s\"\n", dates(MaxRunsPerRow)) +
		fmt.Sprintf("OverLimit,Writer,read,\"%s\"\n", dates(MaxRunsPerRow+1))
	sum, err := ImportStoryGraphCSV(ctx, store, userID, strings.NewReader(csvData))
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if sum.WorksCreated != 2 || sum.ReadRunsAdded != MaxRunsPerRow || len(sum.Errors) != 1 ||
		!strings.Contains(sum.Errors[0], "OverLimit") || !strings.Contains(sum.Errors[0], "read run") {
		t.Fatalf("summary = %+v", sum)
	}
	if got := findWork(t, store, userID, "AtLimit"); len(got.ReadRuns) != MaxRunsPerRow {
		t.Fatalf("AtLimit runs = %d, want %d", len(got.ReadRuns), MaxRunsPerRow)
	}
	if got := findWork(t, store, userID, "OverLimit"); len(got.ReadRuns) != 0 {
		t.Fatalf("OverLimit runs = %d, want 0", len(got.ReadRuns))
	}
}

func TestImportSummaryErrorsCapped(t *testing.T) {
	t.Parallel()
	_, store, userID := importFixture(t)
	const extra = 25
	var b strings.Builder
	b.WriteString("Title,Authors,Read Status,Read Count\n")
	for i := range MaxSummaryErrors + extra {
		fmt.Fprintf(&b, "Book %d,Writer,read,101\n", i)
	}
	sum, err := ImportStoryGraphCSV(context.Background(), store, userID, strings.NewReader(b.String()))
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(sum.Errors) != MaxSummaryErrors || sum.ErrorsOmitted != extra {
		t.Fatalf("errors=%d omitted=%d, want %d and %d", len(sum.Errors), sum.ErrorsOmitted, MaxSummaryErrors, extra)
	}
	raw, err := json.Marshal(sum)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), fmt.Sprintf(`"errors_omitted":%d`, extra)) {
		t.Fatalf("json missing errors_omitted: %s", raw)
	}
	cleanRaw, err := json.Marshal(&Summary{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cleanRaw), "errors_omitted") {
		t.Fatalf("zero errors_omitted should be omitted: %s", cleanRaw)
	}
}

func TestISBNListTokenLimitAndInvalidCap(t *testing.T) {
	t.Parallel()
	conn, store, userID := importFixture(t)
	ctx := context.Background()

	// Exceeding MaxISBNTokens fails before writing any works.
	over := strings.Repeat("9780441172719\n", MaxISBNTokens+1)
	if _, err := ImportISBNs(ctx, store, userID, "paperback", strings.NewReader(over)); !errors.Is(err, ErrTooManyISBNs) {
		t.Fatalf("over token limit err = %v, want ErrTooManyISBNs", err)
	}
	if c := counts(t, conn); c != [4]int{} {
		t.Fatalf("over token limit wrote rows: %v", c)
	}

	// Distinct invalid tokens are capped; duplicates are not counted as omitted.
	const extra = 15
	var b strings.Builder
	for i := range MaxSummaryInvalid + extra {
		fmt.Fprintf(&b, "bad-%d\n", i)
	}
	b.WriteString("bad-0\nbad-1\n")
	b.WriteString(strings.Repeat("x", maxISBNTokenBytes+50))
	b.WriteByte('\n')
	sum, err := ImportISBNs(ctx, store, userID, "paperback", strings.NewReader(b.String()))
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(sum.Invalid) != MaxSummaryInvalid || sum.InvalidOmitted != extra+1 {
		t.Fatalf("invalid=%d omitted=%d, want %d and %d", len(sum.Invalid), sum.InvalidOmitted, MaxSummaryInvalid, extra+1)
	}
	raw, err := json.Marshal(sum)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), fmt.Sprintf(`"invalid_omitted":%d`, extra+1)) {
		t.Fatalf("json missing invalid_omitted: %s", raw)
	}
	emptyRaw, err := json.Marshal(&ISBNSummary{Invalid: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(emptyRaw), "omitted") {
		t.Fatalf("zero omitted fields should be omitted: %s", emptyRaw)
	}
}

func TestISBNImportErrorsCapped(t *testing.T) {
	t.Parallel()
	conn, store, userID := importFixture(t)
	if _, err := conn.Exec(`CREATE TRIGGER fail_all_isbn_copies BEFORE INSERT ON copies WHEN NEW.source = 'isbn_import'
		BEGIN SELECT RAISE(ABORT, 'copy blocked'); END`); err != nil {
		t.Fatal(err)
	}
	const extra = 10
	var b strings.Builder
	for i := range MaxSummaryErrors + extra {
		b.WriteString(validISBN13(i))
		b.WriteByte('\n')
	}
	sum, err := ImportISBNs(context.Background(), store, userID, "paperback", strings.NewReader(b.String()))
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(sum.Errors) != MaxSummaryErrors || sum.ErrorsOmitted != extra {
		t.Fatalf("errors=%d omitted=%d, want %d and %d", len(sum.Errors), sum.ErrorsOmitted, MaxSummaryErrors, extra)
	}
}

func TestImportNaNAndInfRatings(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"NaN", "nan", "Inf", "+Inf", "-Inf", "infinity", "-Infinity", "0", "-3"} {
		if got := parseQuarterStar(raw); got != nil {
			t.Errorf("parseQuarterStar(%q) = %v, want nil", raw, *got)
		}
	}
	if got := parseQuarterStar("4.3"); got == nil || *got != 4.25 {
		t.Fatalf("parseQuarterStar(4.3) = %v, want 4.25", got)
	}

	_, store, userID := importFixture(t)
	ctx := context.Background()
	sgCSV := "Title,Authors,Read Status,Star Rating\n" +
		"SG NaN,Writer,read,NaN\n" +
		"SG PlusInf,Writer,read,+Inf\n" +
		"SG MinusInf,Writer,read,-Inf\n" +
		"SG Inf,Writer,read,Inf\n" +
		"SG Valid,Writer,read,3.75\n"
	if sum, err := ImportStoryGraphCSV(ctx, store, userID, strings.NewReader(sgCSV)); err != nil || len(sum.Errors) != 0 {
		t.Fatalf("storygraph import = %+v err=%v", sum, err)
	}
	grCSV := goodreadsCSV(t,
		map[string]string{"Title": "GR NaN", "Author": "Writer", "Exclusive Shelf": "read", "My Rating": "NaN"},
		map[string]string{"Title": "GR PlusInf", "Author": "Writer", "Exclusive Shelf": "read", "My Rating": "+Inf"},
		map[string]string{"Title": "GR MinusInf", "Author": "Writer", "Exclusive Shelf": "read", "My Rating": "-Inf"},
		map[string]string{"Title": "GR Inf", "Author": "Writer", "Exclusive Shelf": "read", "My Rating": "Inf"},
		map[string]string{"Title": "GR Valid", "Author": "Writer", "Exclusive Shelf": "read", "My Rating": "4"},
	)
	if sum, err := ImportGoodreadsCSV(ctx, store, userID, strings.NewReader(grCSV)); err != nil || len(sum.Errors) != 0 {
		t.Fatalf("goodreads import = %+v err=%v", sum, err)
	}
	for _, title := range []string{"SG NaN", "SG PlusInf", "SG MinusInf", "SG Inf", "GR NaN", "GR PlusInf", "GR MinusInf", "GR Inf"} {
		if got := findWork(t, store, userID, title).UserBook.Rating; got != nil {
			t.Errorf("%s rating = %v, want nil", title, *got)
		}
	}
	for title, want := range map[string]float64{"SG Valid": 3.75, "GR Valid": 4} {
		if got := findWork(t, store, userID, title).UserBook.Rating; got == nil || *got != want {
			t.Errorf("%s rating = %v, want %v", title, got, want)
		}
	}
}

func TestSpoolBoundedReaderNonSeekable(t *testing.T) {
	t.Parallel()
	_, store, userID := importFixture(t)
	ctx := context.Background()
	prefix := "Title,Authors\nSpilledBook,Writer\n"
	data := prefix + strings.Repeat("\n", maxInMemoryImportBytes+64)
	sum, err := ImportStoryGraphCSV(ctx, store, userID, nonSeekReader{strings.NewReader(data)})
	if err != nil || sum.WorksCreated != 1 {
		t.Fatalf("spilled import = %+v err=%v", sum, err)
	}
	if _, err := ImportStoryGraphCSV(ctx, store, userID, nonSeekReader{strings.NewReader(strings.Repeat("\n", MaxCSVBytes+1))}); !errors.Is(err, ErrCSVTooLarge) {
		t.Fatalf("oversized non-seekable err = %v, want ErrCSVTooLarge", err)
	}
	if _, total, err := store.ListWorks(ctx, userID, library.ListFilter{}); err != nil || total != 1 {
		t.Fatalf("total works = %d err=%v, want 1", total, err)
	}
}

type failingReader struct {
	prefix io.Reader
	err    error
}

func (f *failingReader) Read(p []byte) (int, error) {
	n, err := f.prefix.Read(p)
	if errors.Is(err, io.EOF) {
		return n, f.err
	}
	return n, err
}

type failingWriter struct{ err error }

func (f failingWriter) Write([]byte) (int, error) { return 0, f.err }

func TestSpoolBoundedReaderTempFileError(t *testing.T) {
	// Serial: mutates process-wide TMPDIR.
	_, store, userID := importFixture(t)
	missingTmp := filepath.Join(t.TempDir(), "missing-spool-dir")
	t.Setenv("TMPDIR", missingTmp)
	data := "Title,Authors\nSpilledBook,Writer\n" + strings.Repeat("\n", maxInMemoryImportBytes+64)
	_, err := ImportStoryGraphCSV(context.Background(), store, userID, nonSeekReader{strings.NewReader(data)})
	if !errors.Is(err, ErrTempFile) {
		t.Fatalf("err = %v, want errors.Is ErrTempFile", err)
	}
	if strings.HasPrefix(err.Error(), "read csv") {
		t.Fatalf("temp file error must not be wrapped with 'read csv' prefix: %v", err)
	}
}

func TestSpoolBoundedReaderWriteVsReadError(t *testing.T) {
	t.Parallel()
	_, store, userID := importFixture(t)
	writeBoom := errors.New("disk full")
	if _, err := (spoolWriter{w: failingWriter{err: writeBoom}}).Write([]byte("x")); !errors.Is(err, ErrTempFile) || !errors.Is(err, writeBoom) {
		t.Fatalf("spoolWriter err = %v, want ErrTempFile wrapping writeBoom", err)
	}
	clientBoom := errors.New("client reset")
	data := "Title,Authors\nPartial,Writer\n" + strings.Repeat("\n", maxInMemoryImportBytes+64)
	_, err := ImportStoryGraphCSV(context.Background(), store, userID, &failingReader{prefix: strings.NewReader(data), err: clientBoom})
	if !errors.Is(err, clientBoom) || errors.Is(err, ErrTempFile) {
		t.Fatalf("client read err = %v, want unwrapped clientBoom (not ErrTempFile)", err)
	}
}

func TestSpilledFileReadAndSeekTempFileError(t *testing.T) {
	t.Parallel()
	_, store, userID := importFixture(t)
	ctx := context.Background()

	// Closed *os.File fails Seek inside openBoundedReader.
	closed, err := os.CreateTemp(t.TempDir(), "closed-*")
	if err != nil {
		t.Fatal(err)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := ImportStoryGraphCSV(ctx, store, userID, closed); !errors.Is(err, ErrTempFile) || strings.HasPrefix(err.Error(), "read csv") {
		t.Fatalf("closed file csv err = %v, want ErrTempFile without 'read csv' prefix", err)
	}
	if _, err := ImportISBNs(ctx, store, userID, "paperback", closed); !errors.Is(err, ErrTempFile) {
		t.Fatalf("closed file isbn err = %v, want ErrTempFile", err)
	}

	// Write-only *os.File succeeds Seek but fails Read inside openBoundedReader.
	woPath := filepath.Join(t.TempDir(), "writeonly.csv")
	wo, err := os.OpenFile(woPath, os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = wo.Close() })
	if _, err := ImportStoryGraphCSV(ctx, store, userID, wo); !errors.Is(err, ErrTempFile) || strings.HasPrefix(err.Error(), "read csv") {
		t.Fatalf("write-only file csv err = %v, want ErrTempFile without 'read csv' prefix", err)
	}
	if _, err := ImportISBNs(ctx, store, userID, "paperback", wo); !errors.Is(err, ErrTempFile) {
		t.Fatalf("write-only file isbn err = %v, want ErrTempFile", err)
	}

	// Mid-stream temp-file read failure during header read and body row read
	// must surface ErrTempFile instead of 'read csv header:' or a skipped row.
	ioBoom := errors.New("i/o error")
	hdrReader := tempFileReader{r: &failingReader{prefix: strings.NewReader("Title,"), err: ioBoom}}
	if _, err := ImportStoryGraphCSV(ctx, store, userID, nonSeekReader{hdrReader}); !errors.Is(err, ErrTempFile) || strings.HasPrefix(err.Error(), "read csv") {
		t.Fatalf("header read err = %v, want ErrTempFile without 'read csv' prefix", err)
	}
	rowReader := tempFileReader{r: &failingReader{prefix: strings.NewReader("Title,Authors\nBook,Writer\n"), err: ioBoom}}
	if _, err := ImportStoryGraphCSV(ctx, store, userID, nonSeekReader{rowReader}); !errors.Is(err, ErrTempFile) || !errors.Is(err, ioBoom) {
		t.Fatalf("row read err = %v, want ErrTempFile wrapping ioBoom", err)
	}

	// Valid *os.File imports cleanly through tempFileReader (EOF is not an error).
	okPath := filepath.Join(t.TempDir(), "ok.csv")
	if err := os.WriteFile(okPath, []byte("Title,Authors\nFileBook,Writer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	okFile, err := os.Open(okPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = okFile.Close() })
	if sum, err := ImportStoryGraphCSV(ctx, store, userID, okFile); err != nil || sum.WorksCreated != 1 {
		t.Fatalf("valid file import = %+v err=%v, want WorksCreated=1", sum, err)
	}
}

type countingSeeker struct {
	r     *strings.Reader
	read  int64
	seeks int
}

func (c *countingSeeker) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.read += int64(n)
	return n, err
}

func (c *countingSeeker) Seek(o int64, w int) (int64, error) {
	c.seeks++
	return c.r.Seek(o, w)
}

func TestBoundedReaderReadOnce(t *testing.T) {
	t.Parallel()
	// Larger than the in-memory threshold, so a spool would copy to a temp file.
	data := "Title,Authors\n" + strings.Repeat(",Writer\n", 100) + strings.Repeat("\n", maxInMemoryImportBytes)
	cs := &countingSeeker{r: strings.NewReader(data)}
	got, cleanup, err := openBoundedReader(BoundedReader{Reader: cs})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if got != io.Reader(cs) {
		t.Fatalf("reader = %T, want the marked reader passed through uncopied", got)
	}
	if cs.read != 0 || cs.seeks != 0 {
		t.Fatalf("read=%d seeks=%d before parsing, want 0", cs.read, cs.seeks)
	}

	_, store, userID := importFixture(t)
	if _, err := ImportStoryGraphCSV(context.Background(), store, userID, BoundedReader{Reader: cs}); err != nil {
		t.Fatal(err)
	}
	if cs.seeks != 0 || cs.read > int64(len(data))+1 {
		t.Fatalf("seeks=%d read=%d, want 0 seeks and one pass over %d bytes", cs.seeks, cs.read, len(data))
	}
	// Unmarked seekers are still pre-scanned and size-checked.
	big := &countingSeeker{r: strings.NewReader("Title\n" + strings.Repeat("x", MaxCSVBytes))}
	if _, err := ImportStoryGraphCSV(context.Background(), store, userID, big); !errors.Is(err, ErrCSVTooLarge) {
		t.Fatalf("err = %v, want ErrCSVTooLarge", err)
	}
}

func TestStoryGraphDelimiterHeavyLists(t *testing.T) {
	// Serial: testing.Benchmark reads process-wide runtime.MemStats.
	const delimiters = 50000
	paddedDates := strings.Repeat(",", delimiters) + "2024/01/02, invalid, 2024/01/03" + strings.Repeat(" ,", delimiters)
	paddedList := strings.Repeat(",", delimiters) + "alpha, , beta" + strings.Repeat(" ,", delimiters)
	paddedWarnings := strings.Repeat(";", delimiters) + "minor: " + strings.Repeat(",", delimiters) + "Fire, , Smoke" + strings.Repeat(";", delimiters)

	gotDates := parseDatesRead(paddedDates, "", "read")
	if len(gotDates) != 2 || gotDates[0].finished != "2024-01-02" || gotDates[1].finished != "2024-01-03" {
		t.Fatalf("parseDatesRead = %+v, want 2024-01-02 and 2024-01-03", gotDates)
	}
	gotList := splitList(paddedList)
	if len(gotList) != 2 || gotList[0] != "alpha" || gotList[1] != "beta" {
		t.Fatalf("splitList = %+v, want [alpha beta]", gotList)
	}
	gotWarnings := parseContentWarnings(paddedWarnings, "note")
	if len(gotWarnings) != 2 || gotWarnings[0].Label != "Fire" || gotWarnings[0].Severity != "minor" || gotWarnings[1].Label != "Smoke" {
		t.Fatalf("parseContentWarnings = %+v, want Fire and Smoke", gotWarnings)
	}

	// strings.Split over 50k delimiters allocates >800 KiB of string headers per call.
	const maxBytesPerOp = 4096
	for _, tc := range []struct {
		name string
		fn   func(b *testing.B)
	}{
		{"parseDatesRead", func(b *testing.B) {
			for b.Loop() {
				_ = parseDatesRead(paddedDates, "", "read")
			}
		}},
		{"splitList", func(b *testing.B) {
			for b.Loop() {
				_ = splitList(paddedList)
			}
		}},
		{"parseContentWarnings", func(b *testing.B) {
			for b.Loop() {
				_ = parseContentWarnings(paddedWarnings, "note")
			}
		}},
	} {
		res := testing.Benchmark(tc.fn)
		if bytes := res.AllocedBytesPerOp(); bytes > maxBytesPerOp {
			t.Errorf("%s allocated %d B/op on delimiter-heavy input, want <= %d B/op", tc.name, bytes, maxBytesPerOp)
		}
	}

	// Date cap is still enforced on delimiter-heavy CSV rows.
	_, store, userID := importFixture(t)
	dates := make([]string, MaxRunsPerRow+1)
	for i := range dates {
		dates[i] = fmt.Sprintf("2024/%02d/%02d", (i/28)%12+1, i%28+1)
	}
	pad := strings.Repeat(",", 5000)
	csvData := "Title,Authors,Read Status,Dates Read\n" +
		fmt.Sprintf("Ok,Writer,read,\"%s2024/01/02,2024/01/03\"\n", pad) +
		fmt.Sprintf("Over,Writer,read,\"%s%s\"\n", pad, strings.Join(dates, ","))
	sum, err := ImportStoryGraphCSV(context.Background(), store, userID, strings.NewReader(csvData))
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if sum.WorksCreated != 2 || sum.ReadRunsAdded != 2 || len(sum.Errors) != 1 || !strings.Contains(sum.Errors[0], "Over") {
		t.Fatalf("summary = %+v", sum)
	}
}
