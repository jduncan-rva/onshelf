package importer

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
)

func TestStoryGraphImportIdempotent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	authStore := auth.NewStore(conn)
	user, err := authStore.SetupAdmin(context.Background(), "reader@example.test", "Reader", "password123")
	if err != nil {
		t.Fatalf("setup admin: %v", err)
	}
	store := library.NewStore(conn, filepath.Join(dir, "covers"))

	// Includes UTF-8 BOM, multi-range Dates Read, quarter-star rating, blank ISBN, and Owned? = Yes.
	csvData := "\xEF\xBB\xBFTitle,Authors,Contributors,ISBN/UID,Format,Read Status,Date Added,Last Date Read,Dates Read,Read Count,Moods,Pace,Character- or Plot-Driven?,Strong Character Development?,Loveable Characters?,Diverse Characters?,Flawed Characters?,Star Rating,Review,Content Warnings,Content Warning Description,Tags,Owned?\n" +
		"Dune,\"Frank Herbert, Brian Herbert\",\"FRANK HERBERT, Illustrator\",9780441172719,hardcover,read,2024/01/02,2025/02/10,\"2024/01/05-2024/01/28, 2025/01/15-2025/02/10\",3,\"adventurous, reflective\",medium,,,,,,4.75,Masterpiece,,,sci-fi,Yes\n" +
		"Piranesi,Susanna Clarke,,,paperback,to-read,2026/03/01,,,,\"mysterious\",slow,,,,,,,,,,\"favorites, fantasy\",Yes\n" +
		"Undated,Writer,,,,read,,,,2,,,,,,,,,,,,,Yes\n"

	first, err := ImportStoryGraphCSV(context.Background(), store, user.ID, strings.NewReader(csvData))
	if err != nil {
		t.Fatalf("first import: %v", err)
	}
	if first.WorksCreated != 3 || first.CopiesAdded != 3 || first.ReadRunsAdded != 5 || len(first.Errors) != 0 {
		t.Fatalf("unexpected first import summary: %+v", first)
	}

	// Re-import exact same file — must not duplicate works, copies, or read runs.
	second, err := ImportStoryGraphCSV(context.Background(), store, user.ID, strings.NewReader(csvData))
	if err != nil {
		t.Fatalf("second import: %v", err)
	}
	if second.WorksCreated != 0 || second.WorksUpdated != 3 || second.CopiesAdded != 0 || second.ReadRunsAdded != 0 {
		t.Fatalf("re-import duplicated records: %+v", second)
	}

	works, total, err := store.ListWorks(context.Background(), user.ID, library.ListFilter{})
	if err != nil || total != 3 || len(works) != 3 {
		t.Fatalf("expected 3 works, got %d (err=%v)", total, err)
	}
	for _, w := range works {
		if w.Title == "Undated" && w.ReadCount != 2 {
			t.Fatalf("unexpected undated state: %+v", w)
		}
		if w.Title == "Dune" {
			if len(w.Authors) != 3 || w.Authors[0].Name != "Frank Herbert" || w.Authors[1].Name != "Brian Herbert" || w.Authors[2].Name != "Illustrator" {
				t.Fatalf("unexpected authors: %+v", w.Authors)
			}
			if w.UserRating == nil || *w.UserRating != 4.75 || w.ReadCount != 3 || !w.Owned {
				t.Fatalf("unexpected Dune state: %+v", w)
			}
		}
		if w.Title == "Piranesi" {
			if w.UserStatus != "tbr" || !w.Owned {
				t.Fatalf("unexpected Piranesi state: %+v", w)
			}
		}
	}
}

func TestStoryGraphImportReadsAuthorsHeader(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	user, err := auth.NewStore(conn).SetupAdmin(context.Background(), "r@example.test", "R", "password123")
	if err != nil {
		t.Fatal(err)
	}
	store := library.NewStore(conn, filepath.Join(dir, "covers"))

	csvData := "Title,Authors,Read Status\nDune,\"Frank Herbert, Brian Herbert\",to-read\nLegacy,Old Author,to-read\n"
	if _, err := ImportStoryGraphCSV(context.Background(), store, user.ID, strings.NewReader(csvData)); err != nil {
		t.Fatal(err)
	}
	works, _, err := store.ListWorks(context.Background(), user.ID, library.ListFilter{Sort: "title"})
	if err != nil || len(works) != 2 {
		t.Fatalf("works=%d err=%v", len(works), err)
	}
	if len(works[0].Authors) != 2 || works[0].Authors[0].Name != "Frank Herbert" {
		t.Fatalf("Dune authors: %+v", works[0].Authors)
	}
}

func importFixture(t *testing.T) (*sql.DB, *library.Store, string) {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	user, err := auth.NewStore(conn).SetupAdmin(context.Background(), "reader@example.test", "Reader", "password123")
	if err != nil {
		t.Fatal(err)
	}
	return conn, library.NewStore(conn, dir), user.ID
}

func TestStoryGraphImportEffects(t *testing.T) {
	t.Parallel()
	conn, store, userID := importFixture(t)
	ctx := context.Background()
	exec := func(query string) {
		t.Helper()
		if _, err := conn.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TRIGGER fail_state BEFORE UPDATE ON user_books WHEN NEW.reflection = 'blocked'
	BEGIN SELECT RAISE(ABORT, 'state blocked'); END`)
	exec(`CREATE TRIGGER fail_copy BEFORE INSERT ON copies WHEN NEW.format = 'hardcover'
	BEGIN SELECT RAISE(ABORT, 'copy blocked'); END`)
	exec(`CREATE TRIGGER fail_run BEFORE INSERT ON read_runs WHEN NEW.finished_at = '2024-01-01'
	BEGIN SELECT RAISE(ABORT, 'run blocked'); END`)
	exec(`CREATE TRIGGER fail_work BEFORE INSERT ON works WHEN NEW.title = 'Rejected'
	BEGIN SELECT RAISE(ABORT, 'work blocked'); END`)
	exec(`CREATE TRIGGER fail_detail AFTER INSERT ON works WHEN NEW.title = 'Unreadable'
	BEGIN UPDATE works SET first_published_year = 'invalid' WHERE id = NEW.id; END`)

	data := "Title,Author,Format,Read Status,Dates Read,Review,Owned?\n" +
		"Blocked,Writer,hardcover,read,\"2024/1/1,2024/2/2,2024/2/2\",blocked,Yes\n" +
		"Rejected,Writer,paperback,read,2024/3/3,,Yes\n" +
		"Unreadable,Writer,ebook,read,2024/4/4,,Yes\n" +
		"Later,Writer,audiobook,read,2024/5/5,,Yes\n"
	sum, err := ImportStoryGraphCSV(ctx, store, userID, strings.NewReader(data))
	if err != nil || sum.WorksCreated != 3 || sum.WorksUpdated != 0 || sum.CopiesAdded != 2 ||
		sum.ReadRunsAdded != 4 || sum.Skipped != 1 || sum.RowsProcessed != 4 || len(sum.Errors) != 4 {
		t.Fatalf("import = %+v, err=%v", sum, err)
	}
	for i, want := range []string{"row 2 (Blocked) user state: ", "row 2 (Blocked) copy: ", "row 2 (Blocked) read run: ", "row 3 (Rejected) create work: "} {
		if !strings.HasPrefix(sum.Errors[i], want) {
			t.Errorf("error %d = %q, want prefix %q", i, sum.Errors[i], want)
		}
	}
	// Verify Unreadable really breaks GetWork, proving persistence didn't hydrate full work details.
	var unreadableID string
	if err := conn.QueryRow(`SELECT id FROM works WHERE title = 'Unreadable'`).Scan(&unreadableID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetWork(ctx, userID, unreadableID); err == nil {
		t.Fatalf("expected GetWork(Unreadable) to fail on corrupted works.first_published_year")
	}
	for _, trigger := range []string{"fail_state", "fail_copy", "fail_run", "fail_work", "fail_detail"} {
		exec("DROP TRIGGER " + trigger)
	}
	exec("UPDATE works SET first_published_year = NULL WHERE title = 'Unreadable'")
	sum, err = ImportStoryGraphCSV(ctx, store, userID, strings.NewReader(data))
	if err != nil || sum.WorksCreated != 1 || sum.WorksUpdated != 3 || sum.CopiesAdded != 2 ||
		sum.ReadRunsAdded != 2 || sum.Skipped != 0 || len(sum.Errors) != 0 {
		t.Fatalf("retry = %+v, err=%v", sum, err)
	}
	works, _, err := store.ListWorks(ctx, userID, library.ListFilter{})
	if err != nil || len(works) != 4 {
		t.Fatalf("works = %v, err=%v", works, err)
	}
	for _, work := range works {
		detail, err := store.GetWork(ctx, userID, work.ID)
		if err != nil || len(detail.Copies) != 1 {
			t.Fatalf("detail = %+v, err=%v", detail, err)
		}
		want := map[string]string{
			"Blocked":    "hardcover",
			"Rejected":   "paperback",
			"Unreadable": "ebook",
			"Later":      "audiobook",
		}[work.Title]
		if work.Title == "Blocked" {
			if len(detail.ReadRuns) != 3 || detail.UserBook.Reflection != "blocked" {
				t.Fatalf("retry didn't restore effects: %+v", detail)
			}
		}
		if detail.Copies[0].Format != want {
			t.Errorf("%s copy format = %q, want %q", work.Title, detail.Copies[0].Format, want)
		}
	}
}

func TestStoryGraphImportMatchingAndManualCopy(t *testing.T) {
	t.Parallel()
	_, store, userID := importFixture(t)
	ctx := context.Background()
	manual, err := store.CreateWork(ctx, userID, library.CreateWorkInput{
		Title: "Manual", Authors: []string{"Writer"}, ISBN: "9780441172719", Owned: true, Format: "hardcover",
	})
	if err != nil {
		t.Fatal(err)
	}
	data := "Title,Authors,ISBN/UID,Owned?,Format\nDifferent title,Other,9780441172719,Yes,ebook\nManual,Writer,,Yes,paperback\nNew,Writer,,Yes,\n"
	sum, err := ImportStoryGraphCSV(ctx, store, userID, strings.NewReader(data))
	if err != nil || sum.WorksCreated != 1 || sum.WorksUpdated != 2 || sum.CopiesAdded != 1 || len(sum.Errors) != 0 {
		t.Fatalf("import = %+v, err=%v", sum, err)
	}
	detail, err := store.GetWork(ctx, userID, manual.ID)
	if err != nil || len(detail.Copies) != 1 || detail.Copies[0].Source != "manual" || detail.Copies[0].Format != "hardcover" {
		t.Fatalf("manual copy changed: %+v, err=%v", detail, err)
	}
}

func TestStoryGraphCSVLimit(t *testing.T) {
	t.Parallel()
	conn, store, userID := importFixture(t)
	leading := "Title,Author\nBook,Writer\n"
	data := leading + strings.Repeat("\n", MaxCSVBytes-len(leading))
	sum, err := ImportStoryGraphCSV(context.Background(), store, userID, strings.NewReader(data+"\n"))
	if !errors.Is(err, ErrCSVTooLarge) || sum != nil {
		t.Fatalf("oversized CSV = %+v, err=%v", sum, err)
	}
	var count int
	if err := conn.QueryRow("SELECT COUNT(*) FROM works").Scan(&count); err != nil || count != 0 {
		t.Fatalf("oversized CSV wrote %d works: %v", count, err)
	}
	sum, err = ImportStoryGraphCSV(context.Background(), store, userID, strings.NewReader(data))
	if err != nil || sum.WorksCreated != 1 {
		t.Fatalf("exact-limit CSV = %+v, err=%v", sum, err)
	}
}

func TestParseDatesRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		dates, last, status string
		want                []parsedRun
	}{
		{"2024/1/2-2024/1/3,2024/2/4-invalid,invalid-2024/3/5", "", "dnf", []parsedRun{
			{started: "2024-01-02", finished: "2024-01-03", status: "finished"},
			{started: "2024-02-04", status: "reading"},
			{finished: "2024-03-05", status: "finished"},
		}},
		{"2024-01-02", "", "reading", []parsedRun{{started: "2024-01-02", status: "reading"}}},
		{"2024/1/2", "", "dnf", []parsedRun{{finished: "2024-01-02", status: "dnf"}}},
		{"invalid", "2024-02-03", "read", []parsedRun{{finished: "2024-02-03", status: "finished"}}},
		{"invalid", "2024-02-03", "dnf", []parsedRun{{finished: "2024-02-03", status: "dnf"}}},
		{"", "2024-02-03", "reading", nil},
	} {
		if got := parseDatesRead(tc.dates, tc.last, tc.status); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("parse %q, %q, %q = %+v, want %+v", tc.dates, tc.last, tc.status, got, tc.want)
		}
	}
}

func TestInterpretReadCount(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status, count string
		want          int
		wantErr       string
	}{
		{"read", "", 0, ""},
		{"read", "invalid", 0, ""},
		{"read", "-1", 0, ""},
		{"read", "-99999999999999999999999999999", 0, ""},
		{"reading", "2", 0, ""},
		{"reading", "1000000", 0, ""},
		{"read", "2", 2, ""},
		{"read", "1000000", 0, "read count 1000000 exceeds limit of 100"},
		{"read", "99999999999999999999999999999", 0, "read count 99999999999999999999999999999 exceeds limit of 100"},
	} {
		got := interpretStoryGraphRow(func(key string) string {
			return map[string]string{"Title": "Book", "Read Status": tc.status, "Read Count": tc.count}[key]
		})
		if len(got.runs) != tc.want {
			t.Errorf("status %q count %q: got %+v, want %d runs", tc.status, tc.count, got.runs, tc.want)
		}
		if tc.wantErr == "" && got.runsErr != nil {
			t.Errorf("status %q count %q: unexpected err %v", tc.status, tc.count, got.runsErr)
		}
		if tc.wantErr != "" && (got.runsErr == nil || !strings.Contains(got.runsErr.Error(), tc.wantErr)) {
			t.Errorf("status %q count %q: err = %v, want %q", tc.status, tc.count, got.runsErr, tc.wantErr)
		}
		for _, run := range got.runs {
			if run.status != "finished" || run.started != "" || run.finished != "" {
				t.Errorf("unexpected undated run: %+v", run)
			}
		}
	}
}

func TestStoryGraphReadCountLimit(t *testing.T) {
	t.Parallel()
	_, store, userID := importFixture(t)
	ctx := context.Background()
	data := "Title,Authors,Read Status,Dates Read,Read Count\n" +
		"Huge,Writer,read,2024/01/05-2024/01/28,1000000\n" +
		"Overflow,Writer,read,,99999999999999999999999999999\n" +
		"Normal,Writer,read,,2\n"
	sum, err := ImportStoryGraphCSV(ctx, store, userID, strings.NewReader(data))
	if err != nil || sum.RowsProcessed != 3 || sum.WorksCreated != 3 || sum.ReadRunsAdded != 3 || len(sum.Errors) != 2 {
		t.Fatalf("import = %+v, err=%v", sum, err)
	}
	if !strings.Contains(sum.Errors[0], "row 2 (Huge) read run: read count 1000000 exceeds limit of 100") {
		t.Errorf("error 0 = %q", sum.Errors[0])
	}
	if !strings.Contains(sum.Errors[1], "row 3 (Overflow) read run: read count 99999999999999999999999999999 exceeds limit of 100") {
		t.Errorf("error 1 = %q", sum.Errors[1])
	}
	for title, wantRuns := range map[string]int{"Huge": 1, "Overflow": 0, "Normal": 2} {
		detail := findWork(t, store, userID, title)
		if detail.UserBook.Status != "read" || len(detail.ReadRuns) != wantRuns {
			t.Errorf("%s status=%q runs=%d, want read and %d", title, detail.UserBook.Status, len(detail.ReadRuns), wantRuns)
		}
	}
}

func TestStoryGraphUndatedSourceKeyCompatibility(t *testing.T) {
	t.Parallel()
	sum := sha256.Sum256([]byte("work-123|||finished|1"))
	if got, want := runSourceKey("work-123", parsedRun{status: "finished", ordinal: 1}), hex.EncodeToString(sum[:12]); got != want {
		t.Fatalf("undated source key = %q, want %q", got, want)
	}
}

func TestStoryGraphDuplicateDatesAndLegacyCompat(t *testing.T) {
	t.Parallel()
	_, store, userID := importFixture(t)
	ctx := context.Background()

	work, err := store.CreateWork(ctx, userID, library.CreateWorkInput{
		Title: "Repeat", Authors: []string{"Writer"}, ISBN: "9780441172719",
	})
	if err != nil {
		t.Fatal(err)
	}
	legacyDateKey := func(started, finished, status string) string {
		sum := sha256.Sum256([]byte(work.ID + "|" + started + "|" + finished + "|" + status))
		return hex.EncodeToString(sum[:12])
	}
	legacySingle, err := store.AddReadRun(ctx, userID, work.ID, library.ReadRunInput{
		Status: "finished", FinishedAt: "2024-02-02", Source: "storygraph",
		SourceKey: legacyDateKey("", "2024-02-02", "finished"),
	})
	if err != nil {
		t.Fatal(err)
	}
	legacyRange, err := store.AddReadRun(ctx, userID, work.ID, library.ReadRunInput{
		Status: "finished", StartedAt: "2024-01-01", FinishedAt: "2024-01-05", Source: "storygraph",
		SourceKey: legacyDateKey("2024-01-01", "2024-01-05", "finished"),
	})
	if err != nil {
		t.Fatal(err)
	}

	csvData := "Title,Authors,ISBN/UID,Read Status,Dates Read,Read Count\n" +
		"Repeat,Writer,9780441172719,read,\"2024/2/2, 2024/02/02, 2024/01/01-2024/01/05, 2024/1/1-2024/1/5\",4\n" +
		"Triple,Writer,,dnf,\"2024/3/3, 2024/03/03, 2024/3/03\",0\n"

	first, err := ImportStoryGraphCSV(ctx, store, userID, strings.NewReader(csvData))
	if err != nil || len(first.Errors) != 0 || first.ReadRunsAdded != 5 {
		t.Fatalf("first import = %+v, err=%v", first, err)
	}

	// Second identical import must add zero runs.
	second, err := ImportStoryGraphCSV(ctx, store, userID, strings.NewReader(csvData))
	if err != nil || len(second.Errors) != 0 || second.ReadRunsAdded != 0 {
		t.Fatalf("second import = %+v, err=%v", second, err)
	}

	detail, err := store.GetWork(ctx, userID, work.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.ReadRuns) != 4 {
		t.Fatalf("Repeat runs = %d, want 4: %+v", len(detail.ReadRuns), detail.ReadRuns)
	}
	byID := make(map[string]library.ReadRun, len(detail.ReadRuns))
	singleCount, rangeCount := 0, 0
	for _, r := range detail.ReadRuns {
		byID[r.ID] = r
		if r.StartedAt == "" && r.FinishedAt == "2024-02-02" && r.Status == "finished" {
			singleCount++
		}
		if r.StartedAt == "2024-01-01" && r.FinishedAt == "2024-01-05" && r.Status == "finished" {
			rangeCount++
		}
	}
	if singleCount != 2 || rangeCount != 2 {
		t.Fatalf("Repeat singleCount=%d rangeCount=%d, want 2 and 2: %+v", singleCount, rangeCount, detail.ReadRuns)
	}
	if _, ok := byID[legacySingle.ID]; !ok {
		t.Fatalf("legacy single run %s lost: %+v", legacySingle.ID, detail.ReadRuns)
	}
	if _, ok := byID[legacyRange.ID]; !ok {
		t.Fatalf("legacy range run %s lost: %+v", legacyRange.ID, detail.ReadRuns)
	}

	triple := findWork(t, store, userID, "Triple")
	if len(triple.ReadRuns) != 3 {
		t.Fatalf("Triple runs = %d, want 3: %+v", len(triple.ReadRuns), triple.ReadRuns)
	}
}

func TestStoryGraphImportNoFullWorkHydration(t *testing.T) {
	t.Parallel()
	conn, store, userID := importFixture(t)
	ctx := context.Background()

	// Seed an existing work with a paperback edition, then corrupt works.first_published_year
	// so any call to store.GetWork fails.
	w, err := store.CommitWork(ctx, userID, library.CreateWorkInput{
		Title: "Lean", Authors: []string{"Writer"}, ISBN: "9780441172719", Format: "paperback",
	})
	if err != nil || w.EditionID == "" {
		t.Fatalf("seed work = %+v, err=%v, want non-empty EditionID", w, err)
	}
	if _, err := conn.Exec(`UPDATE works SET first_published_year = 'invalid' WHERE id = ?`, w.WorkID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetWork(ctx, userID, w.WorkID); err == nil {
		t.Fatal("expected GetWork to fail on corrupted works.first_published_year")
	}

	// Ownership-only row with blank format exercises the narrow fallback ListEditions path without GetWork.
	ownOnly := "Title,Authors,Format,Owned?\nLean,Writer,,Yes\n"
	sum, err := ImportStoryGraphCSV(ctx, store, userID, strings.NewReader(ownOnly))
	if err != nil || len(sum.Errors) != 0 || sum.CopiesAdded != 1 || sum.ReadRunsAdded != 0 {
		t.Fatalf("ownership-only import = %+v, err=%v", sum, err)
	}
	// Calling addImportedCopy with empty editionID also attaches the fallback edition without GetWork.
	if added, err := addImportedCopy(ctx, store, userID, w.WorkID, "", "storygraph", importRow{
		work: library.CreateWorkInput{Format: "paperback"}, ownedMin: 2,
	}); err != nil || !added {
		t.Fatalf("fallback addImportedCopy = %v, err=%v", added, err)
	}
	var copyEditionID string
	var totalQty int
	if err := conn.QueryRow(`SELECT edition_id, SUM(quantity) FROM copies WHERE work_id = ?`, w.WorkID).Scan(&copyEditionID, &totalQty); err != nil {
		t.Fatal(err)
	}
	if copyEditionID != w.EditionID || totalQty != 2 {
		t.Fatalf("copy edition=%q qty=%d, want edition=%q qty=2", copyEditionID, totalQty, w.EditionID)
	}
}

func TestStoryGraphImportUpNext(t *testing.T) {
	t.Parallel()
	_, store, userID := importFixture(t)
	ctx := context.Background()
	for _, title := range []string{"Later", "Done", "Now", "Quit"} {
		w, err := store.CreateWork(ctx, userID, library.CreateWorkInput{Title: title, Authors: []string{"Writer"}})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.AddToUpNext(ctx, userID, w.ID, nil); err != nil {
			t.Fatal(err)
		}
	}
	data := "Title,Authors,Read Status,Dates Read,Read Count\n" +
		"Later,Writer,to-read,2024/01/05-2024/01/28,2\n" +
		"Done,Writer,read,2024/01/05-2024/01/28,1\n" +
		"Now,Writer,currently-reading,2023/01/05-2023/01/28,1\n" +
		"Quit,Writer,did-not-finish,2023/01/05-2023/01/28,1\n"
	if sum, err := ImportStoryGraphCSV(ctx, store, userID, strings.NewReader(data)); err != nil || len(sum.Errors) != 0 {
		t.Fatalf("import = %+v, err=%v", sum, err)
	}
	for title, want := range map[string]bool{"Later": true, "Done": false, "Now": false, "Quit": false} {
		d := findWork(t, store, userID, title)
		if (d.UpNextPosition != nil) != want {
			t.Errorf("%s queued=%v want %v", title, d.UpNextPosition != nil, want)
		}
		if len(d.ReadRuns) == 0 {
			t.Errorf("%s has no runs", title)
		}
	}
}

func TestStoryGraphImportCopyEditionAttachment(t *testing.T) {
	t.Parallel()
	conn, store, userID := importFixture(t)
	ctx := context.Background()

	// Create work with older edition first, then a second edition with distinct ISBN.
	olderRes, err := store.CommitWork(ctx, userID, library.CreateWorkInput{
		Title: "Dune", Authors: []string{"Frank Herbert"}, ISBN: "9780441172719", Format: "hardcover",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `UPDATE editions SET created_at = created_at - 10000 WHERE id = ?`, olderRes.EditionID); err != nil {
		t.Fatal(err)
	}
	laterRes, err := store.CommitWork(ctx, userID, library.CreateWorkInput{
		Title: "Dune", Authors: []string{"Frank Herbert"}, ISBN: "9780441013593", Format: "paperback",
	})
	if err != nil || laterRes.WorkID != olderRes.WorkID || laterRes.EditionID == olderRes.EditionID {
		t.Fatalf("add second edition = %+v (older=%+v), err=%v", laterRes, olderRes, err)
	}
	oldOnlyRes, err := store.CommitWork(ctx, userID, library.CreateWorkInput{
		Title: "Foundation", Authors: []string{"Isaac Asimov"}, ISBN: "9780306406157", Format: "hardcover",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `UPDATE editions SET created_at = created_at - 10000 WHERE id = ?`, oldOnlyRes.EditionID); err != nil {
		t.Fatal(err)
	}

	data := "Title,Authors,ISBN/UID,Format,Read Status,Owned?\n" +
		"Dune,Frank Herbert,9780441013593,paperback,read,Yes\n" +
		"Foundation,Isaac Asimov,9780140449136,paperback,read,Yes\n"
	sum, err := ImportStoryGraphCSV(ctx, store, userID, strings.NewReader(data))
	if err != nil || sum.WorksCreated != 0 || sum.WorksUpdated != 2 || sum.CopiesAdded != 2 || len(sum.Errors) != 0 {
		t.Fatalf("import = %+v, err=%v", sum, err)
	}

	dune, err := store.GetWork(ctx, userID, olderRes.WorkID)
	if err != nil || len(dune.Editions) != 2 || dune.Editions[0].ID != olderRes.EditionID || len(dune.Copies) != 1 {
		t.Fatalf("dune = %+v, err=%v", dune, err)
	}
	if dune.Copies[0].EditionID != laterRes.EditionID {
		t.Fatalf("dune copy EditionID=%q, want later edition %q (oldest=%q)", dune.Copies[0].EditionID, laterRes.EditionID, olderRes.EditionID)
	}

	foundation, err := store.GetWork(ctx, userID, oldOnlyRes.WorkID)
	if err != nil || len(foundation.Editions) != 2 || foundation.Editions[0].ID != oldOnlyRes.EditionID || len(foundation.Copies) != 1 {
		t.Fatalf("foundation = %+v, err=%v", foundation, err)
	}
	newEd := foundation.Editions[1]
	if newEd.ISBN13 != "9780140449136" || foundation.Copies[0].EditionID != newEd.ID {
		t.Fatalf("foundation copy EditionID=%q, want new edition %+v (oldest=%q)", foundation.Copies[0].EditionID, newEd, oldOnlyRes.EditionID)
	}
}

func TestStoryGraphImportPreservesDigitalFormatsIdempotently(t *testing.T) {
	t.Parallel()
	_, store, userID := importFixture(t)
	ctx := context.Background()
	data := "Title,Authors,Format,Read Status,Owned?\n" +
		"Audio Book,Writer,audiobook,to-read,Yes\n" +
		"Digital Book,Writer,ebook,read,Yes\n" +
		"Blank Format,Writer,,to-read,Yes\n"

	first, err := ImportStoryGraphCSV(ctx, store, userID, strings.NewReader(data))
	if err != nil || first.WorksCreated != 3 || first.CopiesAdded != 3 || len(first.Errors) != 0 {
		t.Fatalf("first import = %+v, err=%v", first, err)
	}
	second, err := ImportStoryGraphCSV(ctx, store, userID, strings.NewReader(data))
	if err != nil || second.WorksCreated != 0 || second.CopiesAdded != 0 || len(second.Errors) != 0 {
		t.Fatalf("second import = %+v, err=%v", second, err)
	}
	for title, want := range map[string]string{
		"Audio Book":   "audiobook",
		"Digital Book": "ebook",
		"Blank Format": "paperback",
	} {
		detail := findWork(t, store, userID, title)
		if len(detail.Copies) != 1 || detail.Copies[0].Format != want || !reflect.DeepEqual(detail.OwnedFormats, []string{want}) {
			t.Errorf("%s copies=%+v owned_formats=%v, want %q", title, detail.Copies, detail.OwnedFormats, want)
		}
	}
}

func cancelAfterCount(t *testing.T, conn *sql.DB, table string, want int) (context.Context, context.CancelFunc, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			var n int
			if err := conn.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM "+table).Scan(&n); err == nil && n >= want {
				cancel()
				return
			}
			time.Sleep(100 * time.Microsecond)
		}
	}()
	return ctx, cancel, func() {
		close(stop)
		<-done
	}
}

func validISBN13(n int) string {
	base := fmt.Sprintf("9780441%05d", n)
	sum := 0
	for i := range 12 {
		d := int(base[i] - '0')
		if i%2 == 1 {
			d *= 3
		}
		sum += d
	}
	return base + strconv.Itoa((10-sum%10)%10)
}

func TestStoryGraphImportCanceled(t *testing.T) {
	t.Parallel()
	const totalRows = 150
	conn, store, userID := importFixture(t)
	var b strings.Builder
	b.WriteString("Title,Authors,ISBN/UID,Format,Read Status,Dates Read,Owned?\n")
	for i := range totalRows {
		fmt.Fprintf(&b, "Book %d,Writer,%s,paperback,read,2024/01/01-2024/01/02,Yes\n", i, validISBN13(i))
	}
	data := b.String()

	// Pre-canceled context writes nothing and returns context.Canceled.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if sum, err := ImportStoryGraphCSV(canceled, store, userID, strings.NewReader(data)); !errors.Is(err, context.Canceled) || sum != nil {
		t.Fatalf("pre-canceled import = %+v, err=%v, want nil summary and context.Canceled", sum, err)
	}
	if c := counts(t, conn); c != [4]int{} {
		t.Fatalf("pre-canceled import wrote rows: %v", c)
	}

	// persistRow and addImportedRuns with canceled context fail loudly without recording Errors or skips.
	rowSum := &Summary{}
	if err := persistRow(canceled, store, userID, 2, storyGraph, importRow{work: library.CreateWorkInput{Title: "Never"}}, rowSum); !errors.Is(err, context.Canceled) {
		t.Fatalf("persistRow canceled err = %v, want context.Canceled", err)
	}
	if rowSum.RowsProcessed != 0 || rowSum.Skipped != 0 || len(rowSum.Errors) != 0 {
		t.Fatalf("persistRow canceled summary = %+v", rowSum)
	}
	if err := addImportedRuns(canceled, store, userID, "w1", "storygraph", importRow{
		runs: []parsedRun{{finished: "2024-01-01", status: "finished"}},
	}, rowSum, func(effect string, err error) {
		t.Fatalf("unexpected row error %s: %v", effect, err)
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("addImportedRuns canceled err = %v, want context.Canceled", err)
	}

	// Canceling mid-import stops before remaining rows, returns context.Canceled, and keeps committed summary honest.
	midCtx, midCancel, stopWatch := cancelAfterCount(t, conn, "works", 1)
	defer midCancel()
	sum, err := ImportStoryGraphCSV(midCtx, store, userID, strings.NewReader(data))
	stopWatch()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("mid-import cancel err = %v, want context.Canceled", err)
	}
	c := counts(t, conn)
	if sum == nil || sum.WorksCreated < 1 || sum.WorksCreated >= totalRows ||
		sum.RowsProcessed != sum.WorksCreated || sum.WorksCreated != c[0] ||
		sum.CopiesAdded != c[2] || sum.ReadRunsAdded != c[3] ||
		sum.Skipped != 0 || len(sum.Errors) != 0 || !sum.EnrichmentPending {
		t.Fatalf("mid-import cancel summary = %+v, db counts = %v", sum, c)
	}

	// Canceling mid-run inside a single row's Dates Read stops before remaining runs.
	const totalRuns = 150
	conn2, store2, userID2 := importFixture(t)
	dates := make([]string, totalRuns)
	for i := range totalRuns {
		dates[i] = fmt.Sprintf("2020/%02d/%02d", (i/28)%12+1, i%28+1)
		if i >= 28*12 {
			dates[i] = fmt.Sprintf("2021/%02d/%02d", ((i-28*12)/28)%12+1, (i-28*12)%28+1)
		}
	}
	oneRow := "Title,Authors,Format,Read Status,Dates Read\nLong,Writer,paperback,read,\"" + strings.Join(dates, ",") + "\"\n"
	midRunCtx, midRunCancel, stopRunWatch := cancelAfterCount(t, conn2, "read_runs", 1)
	defer midRunCancel()
	sum2, err := ImportStoryGraphCSV(midRunCtx, store2, userID2, strings.NewReader(oneRow))
	stopRunWatch()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("mid-run cancel err = %v, want context.Canceled", err)
	}
	c2 := counts(t, conn2)
	if sum2 == nil || sum2.WorksCreated != 1 || sum2.ReadRunsAdded < 1 || sum2.ReadRunsAdded >= totalRuns ||
		sum2.ReadRunsAdded != c2[3] || len(sum2.Errors) != 0 || !sum2.EnrichmentPending {
		t.Fatalf("mid-run cancel summary = %+v, db counts = %v", sum2, c2)
	}
}

func TestStoryGraphImportSignalsEnrichment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	user, err := auth.NewStore(conn).SetupAdmin(ctx, "reader@example.test", "Reader", "password123")
	if err != nil {
		t.Fatal(err)
	}
	store := library.NewStore(conn, filepath.Join(dir, "covers"))
	settle := func() {
		t.Helper()
		pending, err := store.ListPendingEnrichment(ctx, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range pending {
			if ok, err := store.ApplyEnrichment(ctx, p, &library.CandidateBook{Description: "Desc"}, "c.png", ""); !ok || err != nil {
				t.Fatal(ok, err)
			}
		}
	}
	header := "Title,Authors,Contributors,ISBN/UID,Format,Read Status,Date Added,Last Date Read,Dates Read,Read Count,Moods,Pace,Star Rating,Review,Tags,Owned?\n"
	for _, step := range []struct {
		isbn string
		want bool
	}{{"", true}, {"", false}, {"9780441172719", true}, {"9780441172719", false}} {
		sum, err := ImportStoryGraphCSV(ctx, store, user.ID, strings.NewReader(header+"Dune,Frank Herbert,,"+step.isbn+",,to-read,,,,,,,,,,No\n"))
		if err != nil || len(sum.Errors) != 0 || sum.EnrichmentPending != step.want {
			t.Fatalf("isbn %q: sum=%+v err=%v want pending=%v", step.isbn, sum, err, step.want)
		}
		settle()
	}
}

func TestStoryGraphImportPrintTBRLifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, store, userID := importFixture(t)
	for title, status := range map[string]string{"Kept Active": "reading", "Owned Active": "dnf"} {
		w, err := store.CreateWork(ctx, userID, library.CreateWorkInput{Title: title, Authors: []string{"Writer"}, Status: status})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.UpsertUserState(ctx, userID, w.ID, library.UserStateInput{Status: &status}); err != nil {
			t.Fatal(err)
		}
	}
	csvData := "Title,Authors,Format,Read Status,Owned?\n" +
		"Owned Blank,Writer,paperback,,Yes\n" +
		"Owned Hardcover,Writer,hardcover,unknown-shelf,Yes\n" +
		"Owned Ebook,Writer,ebook,,Yes\n" +
		"Owned Read,Writer,hardcover,read,Yes\n" +
		"Kept Active,Writer,paperback,,No\n" +
		"Owned Active,Writer,paperback,,Yes\n"
	want := map[string]string{
		"Owned Blank": "tbr", "Owned Hardcover": "tbr", "Owned Ebook": "none",
		"Owned Read": "read", "Kept Active": "reading", "Owned Active": "dnf",
	}
	for i := range 2 {
		sum, err := ImportStoryGraphCSV(ctx, store, userID, strings.NewReader(csvData))
		if err != nil || len(sum.Errors) != 0 || sum.CopiesAdded != 5*(1-i) {
			t.Fatalf("import %d: %+v %v", i, sum, err)
		}
		for title, status := range want {
			if w := findWork(t, store, userID, title); w.UserBook.Status != status {
				t.Fatalf("import %d %s: status %q want %q", i, title, w.UserBook.Status, status)
			}
		}
	}
}

func TestStoryGraphImportContentWarnings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, store, userID := importFixture(t)

	// Pre-seed a manual warning on the same work; import must leave it untouched.
	existing, err := store.CreateWork(ctx, userID, library.CreateWorkInput{Title: "Grouped", Authors: []string{"Writer"}})
	if err != nil {
		t.Fatal(err)
	}
	manual, err := store.AddContentWarning(ctx, userID, existing.ID, library.ContentWarningInput{
		Label: "Violence", Severity: "minor", Note: "Manual note",
	})
	if err != nil {
		t.Fatal(err)
	}

	longLabel := strings.Repeat("a", 81)
	csvData := "Title,Authors,Read Status,Content Warnings,Content Warning Description\n" +
		"Grouped,Writer,to-read,\"graphic: Violence, Gore; MODERATE: Grief; Minor: Alcohol; Spiders, Note: ending; ;\",\"Heavy scenes\"\n" +
		"DescOnly,Writer,to-read,,\"Flashing lights\"\n" +
		"FormulaCW,Writer,to-read,\"'=Formula, +Plus\",\"'=Formula note\"\n" +
		"TooLong,Writer,to-read,\"Graphic: " + longLabel + "\",\"Bad row\"\n" +
		"AfterErr,Writer,to-read,\"Minor: Fire\",\"Still imported\"\n"

	first, err := ImportStoryGraphCSV(ctx, store, userID, strings.NewReader(csvData))
	if err != nil {
		t.Fatalf("first import: %v", err)
	}
	if first.RowsProcessed != 5 || len(first.Errors) != 1 || !strings.HasPrefix(first.Errors[0], "row 5 (TooLong) content warnings: ") {
		t.Fatalf("first import summary = %+v", first)
	}

	assertWarnings := func() {
		t.Helper()
		grouped := findWork(t, store, userID, "Grouped")
		wantGrouped := []struct {
			label, severity, note, source string
		}{
			{"Gore", "graphic", "Heavy scenes", "StoryGraph"},
			{"Grief", "moderate", "Heavy scenes", "StoryGraph"},
			{"Alcohol", "minor", "Heavy scenes", "StoryGraph"},
			{"Violence", "minor", "Manual note", "manual"},
			{"Note: ending", "", "Heavy scenes", "StoryGraph"},
			{"Spiders", "", "Heavy scenes", "StoryGraph"},
		}
		if len(grouped.ContentWarnings) != len(wantGrouped) {
			t.Fatalf("Grouped warnings = %+v, want %d", grouped.ContentWarnings, len(wantGrouped))
		}
		for i, w := range wantGrouped {
			got := grouped.ContentWarnings[i]
			if got.Label != w.label || got.Severity != w.severity || got.Note != w.note || got.Source != w.source {
				t.Errorf("Grouped[%d] = %+v, want %+v", i, got, w)
			}
			if got.Label == "Violence" && (got.ID != manual.ID || got.UpdatedAt != manual.UpdatedAt) {
				t.Errorf("manual warning modified: got %+v, want id=%s updated_at=%d", got, manual.ID, manual.UpdatedAt)
			}
		}

		descOnly := findWork(t, store, userID, "DescOnly")
		if len(descOnly.ContentWarnings) != 1 ||
			descOnly.ContentWarnings[0].Label != "Content warning" ||
			descOnly.ContentWarnings[0].Severity != "" ||
			descOnly.ContentWarnings[0].Note != "Flashing lights" ||
			descOnly.ContentWarnings[0].Source != "StoryGraph" {
			t.Fatalf("DescOnly warnings = %+v", descOnly.ContentWarnings)
		}

		formulaCW := findWork(t, store, userID, "FormulaCW")
		if len(formulaCW.ContentWarnings) != 2 ||
			formulaCW.ContentWarnings[0].Label != "+Plus" ||
			formulaCW.ContentWarnings[1].Label != "=Formula" ||
			formulaCW.ContentWarnings[0].Note != "=Formula note" {
			t.Fatalf("FormulaCW warnings = %+v", formulaCW.ContentWarnings)
		}

		if tooLong := findWork(t, store, userID, "TooLong"); len(tooLong.ContentWarnings) != 0 {
			t.Fatalf("TooLong should have no warnings, got %+v", tooLong.ContentWarnings)
		}
		if after := findWork(t, store, userID, "AfterErr"); len(after.ContentWarnings) != 1 || after.ContentWarnings[0].Label != "Fire" {
			t.Fatalf("AfterErr warnings = %+v", after.ContentWarnings)
		}
	}
	assertWarnings()

	// Re-import exact same CSV: nothing duplicated and manual/existing rows untouched.
	before := findWork(t, store, userID, "Grouped").ContentWarnings
	second, err := ImportStoryGraphCSV(ctx, store, userID, strings.NewReader(csvData))
	if err != nil || len(second.Errors) != 1 || !strings.HasPrefix(second.Errors[0], "row 5 (TooLong) content warnings: ") {
		t.Fatalf("second import = %+v, err=%v", second, err)
	}
	assertWarnings()
	after := findWork(t, store, userID, "Grouped").ContentWarnings
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("re-import mutated content warnings:\ngot  %+v\nwant %+v", after, before)
	}
}
