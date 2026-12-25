package export

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/importer"
	"github.com/jduncan-rva/onshelf/internal/library"
)

type env struct {
	store *library.Store
	conn  *sql.DB
	a, b  *auth.User
}

func newStore(t *testing.T) (*library.Store, *auth.Store, *sql.DB) {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return library.NewStore(conn, filepath.Join(dir, "covers")), auth.NewStore(conn), conn
}

var errSink = errors.New("sink failed")

// sinkWriter accepts the first accept writes and fails every write after that.
type sinkWriter struct {
	accept int
	writes int
	got    bytes.Buffer
}

func (s *sinkWriter) Write(p []byte) (int, error) {
	if s.writes >= s.accept {
		return 0, errSink
	}
	s.writes++
	return s.got.Write(p)
}

// must panics on error, which fails the calling test.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func sp(s string) *string   { return &s }
func fp(f float64) *float64 { return &f }

func seed(t *testing.T) env {
	t.Helper()
	ctx := context.Background()
	store, as, conn := newStore(t)
	a := must(as.CreateUser(ctx, "a@example.test", "Alice", "password123", "admin"))
	b := must(as.CreateUser(ctx, "b@example.test", "Bob", "password123", "member"))

	pos := 2.0
	pages := 321
	tricky := must(store.CreateWork(ctx, a.ID, library.CreateWorkInput{
		Title: "Café, \"Quoted\"\nLine", Authors: []string{"Ann Author", "日本語 Writer"},
		ISBN: "9780441172719", Format: "hardcover", PageCount: &pages, ASIN: "B000TEST01",
		SeriesName: "Saga", SeriesPosition: &pos, Status: "read", Rating: fp(4.75), Tags: []string{"sci-fi", "fav"},
	}))
	must(store.AddCopy(ctx, a.ID, tricky.ID, library.CopyInput{Format: "hardcover", Quantity: 1, LentTo: "Carol", Notes: "signed", AcquiredAt: "2024-05-01"}))
	must(store.UpsertUserState(ctx, a.ID, tricky.ID, library.UserStateInput{
		Status: sp("read"), Rating: fp(4.75), Reflection: sp("Great, \"really\"\nsecond line 日本語\n\nA-SECRET-NOTE"),
		Tags: []string{"sci-fi", "fav"}, Impression: &library.Impression{Moods: []string{"adventurous", "reflective", "sad"}}, ImpressionOverflow: &library.ImpressionOverflow{Moods: []string{"Hopeful", "Custom"}, Pace: sp("Custom Pace")}, DateAdded: sp("2024-01-02"),
	}))
	must(store.AddReadRun(ctx, a.ID, tricky.ID, library.ReadRunInput{Format: "hardcover", Status: "finished", StartedAt: "2024-01-05", FinishedAt: "2024-01-28"}))
	must(store.AddReadRun(ctx, a.ID, tricky.ID, library.ReadRunInput{Format: "hardcover", Status: "finished", StartedAt: "2025-01-15", FinishedAt: "2025-02-10"}))
	for _, cw := range []library.ContentWarningInput{
		{Label: "Gore", Severity: "graphic", Note: "Battle scenes."},
		{Label: "Violence", Severity: "graphic", Note: "Battle scenes."},
		{Label: "Grief", Severity: "moderate", Note: "Loss of a parent."},
		{Label: "Alcohol", Severity: "minor"},
		{Label: "Spiders", Note: "Brief scene."},
	} {
		must(store.AddContentWarning(ctx, a.ID, tricky.ID, cw))
	}

	// B's personal state on A's household book.
	must(store.UpsertUserState(ctx, b.ID, tricky.ID, library.UserStateInput{
		Status: sp("dnf"), Rating: fp(1), Reflection: sp("B-REVIEW\n\nB-SECRET-NOTE"),
		Tags: []string{"b-tag"}, Impression: &library.Impression{}, ImpressionOverflow: &library.ImpressionOverflow{Moods: []string{"b-mood"}, Pace: sp("b-pace")},
	}))
	must(store.AddReadRun(ctx, b.ID, tricky.ID, library.ReadRunInput{Format: "ebook", Status: "finished", FinishedAt: "2023-03-03"}))
	// B's unowned tracked book.
	must(store.CreateWork(ctx, b.ID, library.CreateWorkInput{Title: "B Only Book", Authors: []string{"Bee"}, Status: "tbr"}))

	// A second A book: unowned, tbr.
	must(store.CreateWork(ctx, a.ID, library.CreateWorkInput{Title: "Wishlist", Authors: []string{"Wish Maker"}, Status: "tbr"}))
	return env{store, conn, a, b}
}

func TestStoryGraphCSVEscapingIsolationAndRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := seed(t)

	var buf bytes.Buffer
	if err := StoryGraphCSV(ctx, e.store, e.a.ID, &buf); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.HasPrefix(out, "\xEF\xBB\xBF") {
		t.Fatal("missing BOM")
	}
	for _, leak := range []string{"B-REVIEW", "B-SECRET-NOTE", "b-tag", "b-mood", "b-pace", "B Only Book"} {
		if strings.Contains(out, leak) {
			t.Fatalf("CSV leaked %q", leak)
		}
	}

	rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(out, "\xEF\xBB\xBF"))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("want header + 2 rows, got %d", len(rows))
	}
	col := map[string]int{}
	for i, h := range rows[0] {
		col[h] = i
	}
	var row []string
	for _, r := range rows[1:] {
		if r[col["Title"]] == "Café, \"Quoted\"\nLine" {
			row = r
		}
	}
	if row == nil {
		t.Fatal("tricky title not found")
	}
	if row[col["Moods"]] != "adventurous, reflective, sad, Hopeful, Custom" || row[col["Pace"]] != "Custom Pace" {
		t.Fatalf("legacy impression columns: %v", row)
	}
	if got := row[col["Review"]]; got != "Great, \"really\"\nsecond line 日本語\n\nA-SECRET-NOTE" {
		t.Fatalf("review = %q", got)
	}
	if row[col["Content Warnings"]] != "Graphic: Gore, Violence; Moderate: Grief; Minor: Alcohol; Spiders" {
		t.Fatalf("content warnings = %q", row[col["Content Warnings"]])
	}
	if row[col["Content Warning Description"]] != "Battle scenes. Loss of a parent. Brief scene." {
		t.Fatalf("content warning description = %q", row[col["Content Warning Description"]])
	}
	if row[col["Authors"]] != "Ann Author, 日本語 Writer" || row[col["Star Rating"]] != "4.75" ||
		row[col["Read Status"]] != "read" || row[col["Owned?"]] != "Yes" || row[col["Read Count"]] != "2" ||
		row[col["Last Date Read"]] != "2025/02/10" || row[col["Dates Read"]] != "2024/01/05-2024/01/28, 2025/01/15-2025/02/10" {
		t.Fatalf("unexpected row: %q", row)
	}

	// Round trip into a fresh DB.
	store2, as2, _ := newStore(t)
	u2 := must(as2.CreateUser(ctx, "c@example.test", "Carol", "password123", "admin"))
	if _, err := importer.ImportStoryGraphCSV(ctx, store2, u2.ID, strings.NewReader(out)); err != nil {
		t.Fatal(err)
	}
	if summary, err := importer.ImportStoryGraphCSV(ctx, store2, u2.ID, strings.NewReader(out)); err != nil || summary.WorksCreated != 0 || summary.ReadRunsAdded != 0 || len(summary.Errors) != 0 {
		t.Fatalf("repeat import: %+v %v", summary, err)
	}
	orig := must(e.store.ExportWorks(ctx, e.a.ID))
	got := must(store2.ExportWorks(ctx, u2.ID))
	if len(got) != len(orig) {
		t.Fatalf("round trip works: got %d want %d", len(got), len(orig))
	}
	for i, o := range orig {
		g := got[i]
		if g.Title != o.Title || g.PrimaryISBN != o.PrimaryISBN || g.Owned != o.Owned ||
			g.UserBook.Status != o.UserBook.Status || g.UserBook.Reflection != o.UserBook.Reflection ||
			!reflect.DeepEqual(g.UserBook.Impression, o.UserBook.Impression) || !reflect.DeepEqual(g.UserBook.ImpressionOverflow, o.UserBook.ImpressionOverflow) || g.UserBook.ImpressionLocked != o.UserBook.ImpressionLocked || len(g.Authors) != len(o.Authors) {
			t.Fatalf("round trip mismatch:\n got %+v\nwant %+v", g, o)
		}
		if (g.UserBook.Rating == nil) != (o.UserBook.Rating == nil) || (o.UserBook.Rating != nil && *g.UserBook.Rating != *o.UserBook.Rating) {
			t.Fatalf("rating mismatch for %q", o.Title)
		}
		if strings.Join(g.UserBook.Tags, ",") != strings.Join(o.UserBook.Tags, ",") {
			t.Fatalf("tags/moods mismatch for %q", o.Title)
		}
		if len(g.ReadRuns) != len(o.ReadRuns) {
			t.Fatalf("runs mismatch for %q", o.Title)
		}
		for j := range o.ReadRuns {
			if g.ReadRuns[j].StartedAt != o.ReadRuns[j].StartedAt || g.ReadRuns[j].FinishedAt != o.ReadRuns[j].FinishedAt {
				t.Fatalf("run dates mismatch: %+v vs %+v", g.ReadRuns[j], o.ReadRuns[j])
			}
		}
		if len(g.ContentWarnings) != len(o.ContentWarnings) {
			t.Fatalf("content warnings mismatch for %q: got %+v want %+v", o.Title, g.ContentWarnings, o.ContentWarnings)
		}
		for j := range o.ContentWarnings {
			if g.ContentWarnings[j].Label != o.ContentWarnings[j].Label ||
				g.ContentWarnings[j].Severity != o.ContentWarnings[j].Severity ||
				g.ContentWarnings[j].Source != "StoryGraph" ||
				g.ContentWarnings[j].Note != "Battle scenes. Loss of a parent. Brief scene." {
				t.Fatalf("warning[%d] mismatch for %q: got %+v want %+v", j, o.Title, g.ContentWarnings[j], o.ContentWarnings[j])
			}
		}
	}
}

func TestJSONBackupContentAndIsolation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := seed(t)

	var buf bytes.Buffer
	if err := JSONBackup(ctx, e.store, *e.a, &buf); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, leak := range []string{"B-REVIEW", "B-SECRET-NOTE", "b-tag", "b-mood", "B Only Book", "password", "api_key", "token", "session"} {
		if strings.Contains(strings.ToLower(out), strings.ToLower(leak)) {
			t.Fatalf("JSON leaked %q", leak)
		}
	}
	if !strings.Contains(out, "A-SECRET-NOTE") {
		t.Fatal("caller private notes missing from JSON")
	}
	var doc BackupDocument
	if err := json.Unmarshal(buf.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Format != "onshelf-backup" || doc.Version != 1 || doc.User.Email != "a@example.test" || len(doc.Works) != 2 {
		t.Fatalf("unexpected doc header: %+v", doc)
	}
	var w library.WorkDetail
	for _, d := range doc.Works {
		if strings.HasPrefix(d.Title, "Café") {
			w = d
		}
	}
	if len(w.Series) != 1 || w.Series[0].Position == nil || *w.Series[0].Position != 2 {
		t.Fatalf("series: %+v", w.Series)
	}
	if len(w.Editions) == 0 || w.Editions[0].ASIN != "B000TEST01" || w.Editions[0].PageCount == nil || *w.Editions[0].PageCount != 321 || w.PrimaryISBN == "" {
		t.Fatalf("editions: %+v", w.Editions)
	}
	if len(w.Copies) != 1 || w.Copies[0].LentTo != "Carol" || w.Copies[0].Notes != "signed" || w.Copies[0].AcquiredAt != "2024-05-01" {
		t.Fatalf("copies: %+v", w.Copies)
	}
	if len(w.ReadRuns) != 2 {
		t.Fatalf("runs: %+v", w.ReadRuns)
	}
	if len(w.ContentWarnings) != 5 || w.ContentWarnings[0].Label != "Gore" || w.ContentWarnings[0].Severity != "graphic" || w.ContentWarnings[0].Note != "Battle scenes." || w.ContentWarnings[4].Label != "Spiders" {
		t.Fatalf("content_warnings: %+v", w.ContentWarnings)
	}
	if !strings.Contains(out, `"content_warnings": []`) {
		t.Fatalf("JSON missing empty content_warnings array for work without warnings")
	}
}

type renderer struct {
	name string
	run  func(ctx context.Context, e env, w io.Writer) error
}

var renderers = []renderer{
	{"storygraph", func(ctx context.Context, e env, w io.Writer) error { return StoryGraphCSV(ctx, e.store, e.a.ID, w) }},
	{"json", func(ctx context.Context, e env, w io.Writer) error { return JSONBackup(ctx, e.store, *e.a, w) }},
}

func TestRenderersFailOnDatabaseReadErrorWithoutOutput(t *testing.T) {
	t.Parallel()
	e := seed(t)
	if err := e.conn.Close(); err != nil {
		t.Fatal(err)
	}
	for _, r := range renderers {
		t.Run(r.name, func(t *testing.T) {
			var buf bytes.Buffer
			err := r.run(context.Background(), e, &buf)
			if err == nil || !strings.Contains(err.Error(), "export works") {
				t.Fatalf("want contextual export works error, got %v", err)
			}
			if buf.Len() != 0 {
				t.Fatalf("wrote %d bytes before the library load succeeded", buf.Len())
			}
		})
	}
}

func TestRenderersReturnDestinationWriteFailure(t *testing.T) {
	t.Parallel()
	e := seed(t)
	for _, r := range renderers {
		t.Run(r.name, func(t *testing.T) {
			err := r.run(context.Background(), e, &sinkWriter{})
			if !errors.Is(err, errSink) {
				t.Fatalf("want sentinel write error, got %v", err)
			}
		})
	}
}

func TestStoryGraphCSVReturnsBufferedFlushFailure(t *testing.T) {
	t.Parallel()
	e := seed(t)
	// The BOM is written directly; the small CSV body stays in csv's buffer
	// until Flush, so the second write is the one that fails.
	w := &sinkWriter{accept: 1}
	err := StoryGraphCSV(context.Background(), e.store, e.a.ID, w)
	if !errors.Is(err, errSink) {
		t.Fatalf("want sentinel flush error, got %v", err)
	}
	if got := w.got.String(); got != "\xEF\xBB\xBF" {
		t.Fatalf("accepted bytes = %q, want only BOM", got)
	}
	if w.writes != 1 {
		t.Fatalf("accepted writes = %d, want 1", w.writes)
	}
}

func TestStoryGraphCSVFormulaSafeRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, as, _ := newStore(t)
	a := must(as.CreateUser(ctx, "a@example.test", "Alice", "password123", "admin"))
	titles := []string{"=cmd|' /C calc'!A0", "'=quoted", "''@SUM(1+1)", "+plus", "-minus", "\tTab", "'Salem's Lot"}
	cwLabels := []string{"=cw", "'=cw", "''@cw", "+cw", "-cw", "plain", "'Salem"}
	cwNotes := []string{"=note", "'+note", "''-note", "@note", "-note", "plain note", "'ok"}
	for i, title := range titles {
		w := must(store.CreateWork(ctx, a.ID, library.CreateWorkInput{
			Title: title, Authors: []string{"=Evil Author"}, Status: "read", Rating: fp(4.5),
			Format: "hardcover", Tags: []string{"@tag"},
		}))
		must(store.AddCopy(ctx, a.ID, w.ID, library.CopyInput{Format: "hardcover", Quantity: 1}))
		must(store.UpsertUserState(ctx, a.ID, w.ID, library.UserStateInput{Reflection: sp([]string{"=1+1", "'+x", "''-y", "plain", "@z", "\rcr", "-q"}[i])}))
		must(store.AddReadRun(ctx, a.ID, w.ID, library.ReadRunInput{Format: "hardcover", Status: "finished", FinishedAt: "2024-01-28"}))
		must(store.AddContentWarning(ctx, a.ID, w.ID, library.ContentWarningInput{Label: cwLabels[i], Note: cwNotes[i]}))
	}
	var buf bytes.Buffer
	if err := StoryGraphCSV(ctx, store, a.ID, &buf); err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(buf.String(), "\xEF\xBB\xBF"))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows[1:] {
		for _, c := range r {
			if len(c) > 0 && strings.ContainsRune("=+-@\t\r", rune(c[0])) {
				t.Fatalf("unneutralized cell %q", c)
			}
		}
	}
	for _, want := range []string{"'=cmd|", "''=quoted", "'''@SUM", "'=Evil Author"} {
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("missing %q", want)
		}
	}

	store2, as2, _ := newStore(t)
	u2 := must(as2.CreateUser(ctx, "c@example.test", "Carol", "password123", "admin"))
	if _, err := importer.ImportStoryGraphCSV(ctx, store2, u2.ID, strings.NewReader(buf.String())); err != nil {
		t.Fatal(err)
	}
	orig := must(store.ExportWorks(ctx, a.ID))
	got := must(store2.ExportWorks(ctx, u2.ID))
	if len(got) != len(orig) {
		t.Fatalf("works: got %d want %d", len(got), len(orig))
	}
	byTitle := map[string]library.WorkDetail{}
	for _, g := range got {
		byTitle[g.Title] = g
	}
	for _, o := range orig {
		g, ok := byTitle[o.Title]
		if !ok {
			t.Fatalf("title %q lost", o.Title)
		}
		if g.Authors[0].Name != o.Authors[0].Name || g.UserBook.Reflection != o.UserBook.Reflection ||
			*g.UserBook.Rating != *o.UserBook.Rating || !reflect.DeepEqual(g.UserBook.Tags, o.UserBook.Tags) ||
			len(g.ReadRuns) != len(o.ReadRuns) || g.Owned != o.Owned || len(g.Copies) != len(o.Copies) {
			t.Fatalf("mismatch:\n got %+v\nwant %+v", g, o)
		}
		if len(g.ContentWarnings) != len(o.ContentWarnings) ||
			g.ContentWarnings[0].Label != o.ContentWarnings[0].Label ||
			g.ContentWarnings[0].Note != o.ContentWarnings[0].Note {
			t.Fatalf("content warning mismatch for %q:\n got %+v\nwant %+v", o.Title, g.ContentWarnings, o.ContentWarnings)
		}
	}
}

func TestStoryGraphCSVCapsContentWarningDescriptionRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, as, _ := newStore(t)
	a := must(as.CreateUser(ctx, "a@example.test", "Alice", "password123", "admin"))
	w := must(store.CreateWork(ctx, a.ID, library.CreateWorkInput{
		Title: "Long Warnings", Authors: []string{"Author"}, Status: "read", Format: "hardcover",
	}))
	// Formula-leading multi-byte note, then a multi-byte note that pushes the joined description past 500 runes.
	noteA := "=" + strings.Repeat("é", 299)
	noteB := strings.Repeat("漢", 400)
	must(store.AddContentWarning(ctx, a.ID, w.ID, library.ContentWarningInput{Label: "Gore", Severity: "graphic", Note: noteA}))
	must(store.AddContentWarning(ctx, a.ID, w.ID, library.ContentWarningInput{Label: "Murder", Severity: "moderate", Note: noteB}))

	var buf bytes.Buffer
	if err := StoryGraphCSV(ctx, store, a.ID, &buf); err != nil {
		t.Fatal(err)
	}
	store2, as2, _ := newStore(t)
	u2 := must(as2.CreateUser(ctx, "c@example.test", "Carol", "password123", "admin"))
	sum, err := importer.ImportStoryGraphCSV(ctx, store2, u2.ID, strings.NewReader(buf.String()))
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.Errors) != 0 {
		t.Fatalf("row errors: %v", sum.Errors)
	}
	got := must(store2.ExportWorks(ctx, u2.ID))
	if len(got) != 1 || len(got[0].ContentWarnings) != 2 {
		t.Fatalf("want 1 work with 2 warnings, got %+v", got)
	}
	wantNote := []rune(noteA + " " + noteB)[:library.MaxContentWarningNoteRunes]
	for _, cw := range got[0].ContentWarnings {
		if cw.Note != string(wantNote) {
			t.Fatalf("warning %q note: got %d runes, want %d capped runes", cw.Label, utf8.RuneCountInString(cw.Note), len(wantNote))
		}
	}
}

type exportOWStub struct {
	result *library.OpenWarningsResult
}

func (s exportOWStub) LookupBook(context.Context, library.OpenWarningsQuery) (*library.OpenWarningsResult, error) {
	return s.result, nil
}

func (s exportOWStub) LookupBooksBatch(_ context.Context, qs []library.OpenWarningsQuery) ([]*library.OpenWarningsResult, error) {
	out := make([]*library.OpenWarningsResult, len(qs))
	for i := range qs {
		out[i] = s.result
	}
	return out, nil
}

func TestExportsExcludeUnmodifiedOpenWarningsDatasetRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, as, _ := newStore(t)
	a := must(as.CreateUser(ctx, "a@example.test", "Alice", "password123", "admin"))
	w := must(store.CreateWork(ctx, a.ID, library.CreateWorkInput{
		Title: "Boundary Book", Authors: []string{"Author"}, ISBN: "9780441172719", Owned: true, Status: "read",
	}))
	must(store.AddContentWarning(ctx, a.ID, w.ID, library.ContentWarningInput{
		Label:          "Local Override",
		Severity:       "minor",
		Note:           "My note",
		OpenWarningsID: "ow.gore",
	}))
	must(store.DismissContentWarning(ctx, a.ID, w.ID, "ow.dismissed", "Dismissed Warning"))

	store.SetOpenWarningsLookup(exportOWStub{
		result: &library.OpenWarningsResult{
			WorkID:        "ow-work",
			MatchedBy:     "isbn13",
			WarningStatus: "has_warnings",
			Warnings: []library.OpenWarningsRolledUpWarning{
				{WarningID: "ow.gore", Label: "Dataset Gore", Domain: "Violence", Severity: "graphic", Sources: []string{"btw"}},
				{WarningID: "ow.dismissed", Label: "Dismissed Warning", Domain: "Violence", Severity: "moderate", Sources: []string{"btw"}},
				{WarningID: "ow.unmodified", Label: "Unmodified Dataset Warning", Domain: "Death & Grief", Severity: "graphic", Sources: []string{"btw"}},
			},
		},
	})

	// GetWork sees both the local override and the unmodified dataset row.
	detail := must(store.GetWork(ctx, a.ID, w.ID))
	if len(detail.ContentWarnings) != 2 {
		t.Fatalf("GetWork warnings = %+v, want 2 (override + unmodified dataset row)", detail.ContentWarnings)
	}

	// JSON backup includes only household local rows (with override link) and dismissals.
	var jsonBuf bytes.Buffer
	if err := JSONBackup(ctx, store, *a, &jsonBuf); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(jsonBuf.String(), "Unmodified Dataset Warning") {
		t.Fatalf("JSON backup leaked unmodified dataset warning: %s", jsonBuf.String())
	}
	var doc BackupDocument
	if err := json.Unmarshal(jsonBuf.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Works) != 1 {
		t.Fatalf("doc.Works len = %d, want 1", len(doc.Works))
	}
	gotWork := doc.Works[0]
	if len(gotWork.ContentWarnings) != 1 || gotWork.ContentWarnings[0].WarningID != "ow.gore" || gotWork.ContentWarnings[0].Origin != library.ContentWarningOriginLocal {
		t.Fatalf("JSON content_warnings = %+v", gotWork.ContentWarnings)
	}
	if len(gotWork.DismissedContentWarnings) != 1 || gotWork.DismissedContentWarnings[0].WarningID != "ow.dismissed" {
		t.Fatalf("JSON dismissed_content_warnings = %+v", gotWork.DismissedContentWarnings)
	}

	// StoryGraph CSV excludes unmodified dataset rows too.
	var csvBuf bytes.Buffer
	if err := StoryGraphCSV(ctx, store, a.ID, &csvBuf); err != nil {
		t.Fatal(err)
	}
	csvOut := csvBuf.String()
	if !strings.Contains(csvOut, "Local Override") || strings.Contains(csvOut, "Unmodified Dataset Warning") {
		t.Fatalf("unexpected StoryGraph CSV content warnings: %s", csvOut)
	}
}

func TestExportFormatSkipsBlankRunsToEarlierRunOrEdition(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, as, conn := newStore(t)
	a := must(as.CreateUser(ctx, "a@example.test", "Alice", "password123", "admin"))

	// Older run is hardcover; newer run has a blank format. The edition is
	// paperback so falling back to the edition would be wrong here.
	earlier := must(store.CreateWork(ctx, a.ID, library.CreateWorkInput{Title: "Earlier Run", Authors: []string{"A"}}))
	addEdition(t, conn, earlier.ID, "paperback")
	must(store.AddReadRun(ctx, a.ID, earlier.ID, library.ReadRunInput{Format: "hardcover", Status: "finished", FinishedAt: "2023-01-01"}))
	must(store.AddReadRun(ctx, a.ID, earlier.ID, library.ReadRunInput{Format: "", Status: "finished", FinishedAt: "2024-01-01"}))

	// Only a blank-format run exists; the edition format is used.
	edition := must(store.CreateWork(ctx, a.ID, library.CreateWorkInput{Title: "Edition Fallback", Authors: []string{"A"}}))
	addEdition(t, conn, edition.ID, "ebook")
	must(store.UpsertUserState(ctx, a.ID, edition.ID, library.UserStateInput{Status: sp("read"), LogCompletion: true}))

	// Nothing known anywhere: blank.
	none := must(store.CreateWork(ctx, a.ID, library.CreateWorkInput{Title: "Nothing Known", Authors: []string{"A"}}))
	must(store.UpsertUserState(ctx, a.ID, none.ID, library.UserStateInput{Status: sp("read"), LogCompletion: true}))

	want := map[string]string{"Earlier Run": "hardcover", "Edition Fallback": "ebook", "Nothing Known": ""}
	works := must(store.ExportWorks(ctx, a.ID))
	if len(works) != len(want) {
		t.Fatalf("works: got %d want %d", len(works), len(want))
	}
	for _, d := range works {
		if d.Title == "Earlier Run" && (len(d.ReadRuns) < 2 || isKnownFormat(d.ReadRuns[0].Format)) {
			t.Fatalf("precondition: want blank newest run over an earlier run, got %+v", d.ReadRuns)
		}
		if got := exportFormat(d); got != want[d.Title] {
			t.Errorf("%q: exportFormat = %q, want %q", d.Title, got, want[d.Title])
		}
	}
}

func TestStoryGraphCSVLogCompletionFormatRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, as, conn := newStore(t)
	a := must(as.CreateUser(ctx, "a@example.test", "Alice", "password123", "admin"))
	formats := []string{"hardcover", "ebook", "audiobook"}
	for _, f := range formats {
		w := must(store.CreateWork(ctx, a.ID, library.CreateWorkInput{Title: "Book " + f, Authors: []string{"A"}}))
		addEdition(t, conn, w.ID, f)
		must(store.UpsertUserState(ctx, a.ID, w.ID, library.UserStateInput{Status: sp("read"), LogCompletion: true}))
	}

	var buf bytes.Buffer
	if err := StoryGraphCSV(ctx, store, a.ID, &buf); err != nil {
		t.Fatal(err)
	}
	store2, as2, _ := newStore(t)
	u2 := must(as2.CreateUser(ctx, "c@example.test", "Carol", "password123", "admin"))
	if _, err := importer.ImportStoryGraphCSV(ctx, store2, u2.ID, strings.NewReader(buf.String())); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, d := range must(store2.ExportWorks(ctx, u2.ID)) {
		got[d.Title] = exportFormat(d)
	}
	for _, f := range formats {
		if got["Book "+f] != f {
			t.Errorf("round-trip format for %s: got %q", f, got["Book "+f])
		}
	}
}

func addEdition(t *testing.T, conn *sql.DB, workID, format string) {
	t.Helper()
	if _, err := conn.Exec(`INSERT INTO editions (id, work_id, format, title, created_at) VALUES (?, ?, ?, 'Ed', 0)`, db.NewID(), workID, format); err != nil {
		t.Fatal(err)
	}
}
