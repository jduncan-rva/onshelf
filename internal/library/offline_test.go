package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestOfflineWorksVisibilityAndVerdict(t *testing.T) {
	t.Parallel()
	s, alice, bob := audiobookFixture(t)
	ctx := t.Context()
	create := func(user string, input CreateWorkInput) *WorkDetail {
		t.Helper()
		w, err := s.CreateWork(ctx, user, input)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	rating := 4.5
	shared := create(bob, CreateWorkInput{Title: "Shared", ISBN: "9780441172719", Authors: []string{"Author"}, SeriesName: "Series", Owned: true, Status: "read", Rating: &rating, Tags: []string{"secret-tag"}})
	secret, reading := "secret-review-and-notes", "reading"
	if _, err := s.UpsertUserState(ctx, bob, shared.ID, UserStateInput{Reflection: &secret}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertUserState(ctx, alice, shared.ID, UserStateInput{Status: &reading}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddCopy(ctx, alice, shared.ID, CopyInput{Quantity: 2, Notes: secret}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO editions(id,work_id,isbn13,created_at) VALUES('secondary',?,'9780441478125',1)`, shared.ID); err != nil {
		t.Fatal(err)
	}
	create(bob, CreateWorkInput{Title: "Bob private work", Status: "tbr"})
	tracked := create(alice, CreateWorkInput{Title: "Tracked", Status: "tbr"})
	runOnly := create(alice, CreateWorkInput{Title: "Run only"})
	if _, err := s.AddReadRun(ctx, alice, runOnly.ID, ReadRunInput{Status: "finished", FinishedAt: "2025-01-01"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM user_books WHERE work_id=?`, runOnly.ID); err != nil {
		t.Fatal(err)
	}

	works, err := s.OfflineWorks(ctx, alice)
	if err != nil || len(works) != 3 {
		t.Fatalf("offline works=%+v err=%v", works, err)
	}
	byID := map[string]OfflineWork{}
	for _, w := range works {
		byID[w.ID] = w
		if w.Authors == nil || w.Series == nil || w.ISBN10s == nil || w.ISBN13s == nil || w.ASINs == nil || w.OwnedFormats == nil {
			t.Fatalf("null lists: %+v", w)
		}
	}
	w := byID[shared.ID]
	check, err := s.CheckBook(ctx, alice, "9780441478125", nil)
	if err != nil || check.Work == nil || check.Work.ID != shared.ID || w.OwnedCopies != 2 || w.UserStatus != "reading" || w.Verdict != "owned_reading" || w.Verdict != check.Verdict || w.Headline != check.Headline {
		t.Fatalf("snapshot=%+v check=%+v err=%v", w, check, err)
	}
	if !reflect.DeepEqual(w.ISBN10s, []string{"0441172717", "0441478123"}) || !reflect.DeepEqual(w.ISBN13s, []string{"9780441172719", "9780441478125"}) || len(w.Authors) != 1 || len(w.Series) != 1 {
		t.Fatalf("offline metadata: %+v", w)
	}
	if byID[tracked.ID].Verdict != "not_owned_tbr" || byID[runOnly.ID].ID == "" {
		t.Fatalf("missing personal works: %+v", byID)
	}
	raw, err := json.Marshal(works)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{secret, "secret-tag", "Bob private work", bob, "rating", "read_runs", "reflection", "impression", "household_activity"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("snapshot leaked %q: %s", forbidden, raw)
		}
	}
}

func TestOfflineWorksNoPaginationLimit(t *testing.T) {
	t.Parallel()
	s, alice, _ := audiobookFixture(t)
	ctx := t.Context()
	works, err := s.OfflineWorks(ctx, alice)
	if err != nil || works == nil || len(works) != 0 {
		t.Fatalf("empty works=%+v err=%v", works, err)
	}
	for n := range 501 {
		id := fmt.Sprintf("work-%03d", n)
		if _, err := s.db.ExecContext(ctx, `INSERT INTO works(id,title,sort_title,normalized_key,created_at,updated_at) VALUES(?,?,?,?,0,0)`, id, id, id, id); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, `INSERT INTO user_books(user_id,work_id,updated_at) VALUES(?,?,0)`, alice, id); err != nil {
			t.Fatal(err)
		}
	}
	works, err = s.OfflineWorks(ctx, alice)
	if err != nil || len(works) != 501 {
		t.Fatalf("len=%d err=%v", len(works), err)
	}
	for n, w := range works {
		if w.ID != fmt.Sprintf("work-%03d", n) {
			t.Fatalf("unexpected offline work at %d: %+v", n, w)
		}
	}
}

func TestOfflineWorksProjectionAndParity(t *testing.T) {
	t.Parallel()
	s, alice, bob := audiobookFixture(t)
	ctx := t.Context()

	// Up-next-only work (no copy, no user_books, no read_runs): visible to alice only, empty non-nil arrays.
	if _, err := s.db.ExecContext(ctx, `INSERT INTO works(id,title,sort_title,normalized_key,created_at,updated_at) VALUES('up-next-only','Up Next Only','alpha','up-next-only',0,0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO user_up_next(user_id,work_id,position,added_at) VALUES(?,'up-next-only',1,0)`, alice); err != nil {
		t.Fatal(err)
	}

	// Same sort_title ordering tie-break by id ASC.
	for i, id := range []string{"tie-b", "tie-a"} {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO works(id,title,sort_title,normalized_key,created_at,updated_at) VALUES(?,'Same','same',?,0,0)`, id, id); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, `INSERT INTO user_up_next(user_id,work_id,position,added_at) VALUES(?,?,?,0)`, alice, id, i+2); err != nil {
			t.Fatal(err)
		}
	}

	// Household-owned work with multiple authors, series, editions, and copies (no fan-out).
	// Bob has read status; alice has NO user_books row so caller status must default to "none".
	rich, err := s.CreateWork(ctx, bob, CreateWorkInput{
		Title: "Rich Work", Format: "paperback", Owned: true, Status: "read",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE works SET sort_title = 'zeta' WHERE id = ?`, rich.ID); err != nil {
		t.Fatal(err)
	}
	// Multiple authors in non-alphabetical position order with roles.
	for _, a := range []struct {
		id, name, role string
		pos            int
	}{
		{"a-zed", "Zed Author", "author", 0},
		{"a-amy", "Amy Editor", "editor", 1},
		{"a-mid", "Mid Translator", "translator", 2},
	} {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO authors(id,name,normalized_name,created_at) VALUES(?,?,?,0)`, a.id, a.name, strings.ToLower(a.name)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, `INSERT INTO work_authors(work_id,author_id,role,position) VALUES(?,?,?,?)`, rich.ID, a.id, a.role, a.pos); err != nil {
			t.Fatal(err)
		}
	}
	// Multiple series in non-insertion name order covering null position, float fallback label, and explicit label.
	for _, sr := range []struct {
		id, name string
		pos      any
		label    string
	}{
		{"s-gamma", "Gamma Series", 2.0, "Book Two"},
		{"s-alpha", "Alpha Series", nil, ""},
		{"s-beta", "Beta Series", 1.5, ""},
	} {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO series(id,name,normalized_name,created_at) VALUES(?,?,?,0)`, sr.id, sr.name, strings.ToLower(sr.name)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, `INSERT INTO work_series(work_id,series_id,position,position_label) VALUES(?,?,?,?)`, rich.ID, sr.id, sr.pos, sr.label); err != nil {
			t.Fatal(err)
		}
	}
	// Multiple editions: overlapping ISBN-10/13, empty ISBN edition, ASIN-only editions, equivalent normalization.
	for _, ed := range []struct{ id, i10, i13, asin string }{
		{"ed-1", "", "9780441172719", " b08gb58kd5 "},
		{"ed-2", "0441478123", "", ""},
		{"ed-3", "", "", ""},
		{"ed-4", "0441172717", "9780140449136", "B08GB58KD5"},
		{"ed-5", "", "", "b00b7npry8"},
	} {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO editions(id,work_id,isbn10,isbn13,asin,created_at) VALUES(?,?,?,?,?,0)`, ed.id, rich.ID, ed.i10, ed.i13, ed.asin); err != nil {
			t.Fatal(err)
		}
	}
	// Mixed format copies + observed valid/invalid Audiobookshelf URLs.
	linkABSConnection(t, s, alice, "https://abs.example", []byte("token"))
	const earlierURL = "https://abs.example/item/li_aaa"
	const laterURL = "https://abs.example/item/li_zzz"
	for _, c := range []struct {
		id, format string
		qty        int
		url        string
	}{
		{"c-hc", "hardcover", 2, ""},
		{"c-eb", "ebook", 1, ""},
		{"c-ab-late", "audiobook", 1, laterURL},
		{"c-ab-early", "audiobook", 1, earlierURL},
		{"c-ab-bad", "audiobook", 1, "javascript:alert(1)/item/bad"},
		{"c-hc-badurl", "hardcover", 1, "https://abs.example/item/li_000"},
	} {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO copies(id,work_id,format,quantity,audiobookshelf_url,owner_user_id,created_at,updated_at) VALUES(?,?,?,?,?,?,0,0)`, c.id, rich.ID, c.format, c.qty, c.url, alice); err != nil {
			t.Fatal(err)
		}
		if c.url != "" {
			if _, err := s.db.ExecContext(ctx, "INSERT INTO audiobookshelf_copy_observations(user_id,copy_id) VALUES(?,?)", alice, c.id); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Bob sees only his owned work (not alice's up-next works).
	bobWorks, err := s.OfflineWorks(ctx, bob)
	if err != nil || len(bobWorks) != 1 || bobWorks[0].ID != rich.ID || bobWorks[0].UserStatus != "read" || bobWorks[0].Verdict != "owned_read" {
		t.Fatalf("bob offline works=%+v err=%v", bobWorks, err)
	}

	// Alice sees all 4 works in sort_title ASC, id ASC order.
	aliceWorks, err := s.OfflineWorks(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	wantIDs := []string{"up-next-only", "tie-a", "tie-b", rich.ID}
	gotIDs := make([]string, len(aliceWorks))
	for i, w := range aliceWorks {
		gotIDs[i] = w.ID
	}
	if !reflect.DeepEqual(gotIDs, wantIDs) {
		t.Fatalf("order got=%v want=%v", gotIDs, wantIDs)
	}

	// Up-next-only work has empty non-nil arrays and default none/not_in_library state.
	upNext := aliceWorks[0]
	if upNext.UserStatus != "none" || upNext.OwnedCopies != 0 || upNext.Verdict != "not_in_library" || upNext.Headline != "Not owned · Not on your shelf" {
		t.Fatalf("up-next-only=%+v", upNext)
	}
	rawUpNext, err := json.Marshal(upNext)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawUpNext), "null") || !strings.Contains(string(rawUpNext), `"asins":[]`) {
		t.Fatalf("up-next-only unexpected array JSON: %s", rawUpNext)
	}

	// Rich work matches GetWork and CheckBook exactly without fan-out.
	gotRich := aliceWorks[3]
	detail, err := s.GetWork(ctx, alice, rich.ID)
	if err != nil {
		t.Fatal(err)
	}
	chk, err := s.CheckBook(ctx, alice, "9780441172719", nil)
	if err != nil {
		t.Fatal(err)
	}
	if gotRich.UserStatus != "none" || gotRich.OwnedCopies != 7 || gotRich.OwnedCopies != detail.OwnedCopies {
		t.Fatalf("rich counts/status mismatch: off=%+v detail=%+v", gotRich, detail.WorkSummary)
	}
	if !reflect.DeepEqual(gotRich.OwnedFormats, detail.OwnedFormats) || gotRich.AudiobookshelfURL != earlierURL || gotRich.AudiobookshelfURL != detail.AudiobookshelfURL {
		t.Fatalf("rich ownership mismatch: off=%+v detail=%+v", gotRich, detail.WorkSummary)
	}
	if gotRich.Verdict != chk.Verdict || gotRich.Headline != chk.Headline || gotRich.Verdict != "owned_unread" {
		t.Fatalf("rich verdict mismatch: off=%+v chk=%+v", gotRich, chk)
	}
	if !reflect.DeepEqual(gotRich.Authors, detail.Authors) || len(gotRich.Authors) != 3 || gotRich.Authors[0].ID != "a-zed" || gotRich.Authors[1].ID != "a-amy" || gotRich.Authors[2].ID != "a-mid" {
		t.Fatalf("rich authors mismatch: off=%+v detail=%+v", gotRich.Authors, detail.Authors)
	}
	if !reflect.DeepEqual(gotRich.Series, detail.Series) || len(gotRich.Series) != 3 {
		t.Fatalf("rich series mismatch: off=%+v detail=%+v", gotRich.Series, detail.Series)
	}
	if gotRich.Series[0].Name != "Alpha Series" || gotRich.Series[0].Position != nil || gotRich.Series[0].PositionLabel != "" ||
		gotRich.Series[1].Name != "Beta Series" || gotRich.Series[1].PositionLabel != "1.5" ||
		gotRich.Series[2].Name != "Gamma Series" || gotRich.Series[2].PositionLabel != "Book Two" {
		t.Fatalf("rich series labels/positions unexpected: %+v", gotRich.Series)
	}
	wantISBN10 := []string{"0140449132", "0441172717", "0441478123"}
	wantISBN13 := []string{"9780140449136", "9780441172719", "9780441478125"}
	wantASINs := []string{"B00B7NPRY8", "B08GB58KD5"}
	if !reflect.DeepEqual(gotRich.ISBN10s, wantISBN10) || !reflect.DeepEqual(gotRich.ISBN13s, wantISBN13) || !reflect.DeepEqual(gotRich.ASINs, wantASINs) {
		t.Fatalf("rich identifiers got10=%v got13=%v gotASINs=%v", gotRich.ISBN10s, gotRich.ISBN13s, gotRich.ASINs)
	}
}

func TestOfflineWorksQueryError(t *testing.T) {
	t.Parallel()
	s, alice, _ := audiobookFixture(t)
	ctx := t.Context()
	if _, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Error Test", Owned: true}); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"user_books", "work_authors", "work_series", "editions", "copies", "work_content_warnings", "work_content_warning_dismissals"} {
		if _, err := s.db.ExecContext(ctx, "ALTER TABLE "+table+" RENAME TO broken_"+table); err != nil {
			t.Fatal(err)
		}
		works, err := s.OfflineWorks(ctx, alice)
		if err == nil || works != nil || !strings.Contains(err.Error(), table) {
			t.Fatalf("table %s: got works=%+v err=%v", table, works, err)
		}
		if _, err := s.db.ExecContext(ctx, "ALTER TABLE broken_"+table+" RENAME TO "+table); err != nil {
			t.Fatal(err)
		}
	}
}

type stubOfflineOWLookup struct {
	batchCalls int
	lastQuery  []OpenWarningsQuery
	results    []*OpenWarningsResult
}

func (l *stubOfflineOWLookup) LookupBook(context.Context, OpenWarningsQuery) (*OpenWarningsResult, error) {
	return nil, fmt.Errorf("unexpected single LookupBook call in OfflineWorks")
}

func (l *stubOfflineOWLookup) LookupBooksBatch(_ context.Context, queries []OpenWarningsQuery) ([]*OpenWarningsResult, error) {
	l.batchCalls++
	l.lastQuery = append([]OpenWarningsQuery(nil), queries...)
	return l.results, nil
}

func TestOfflineWorksOpenWarningsBatchOverlay(t *testing.T) {
	t.Parallel()
	s, alice, _ := audiobookFixture(t)
	ctx := t.Context()

	wHas, err := s.CreateWork(ctx, alice, CreateWorkInput{
		Title:              "Alpha Book",
		Authors:            []string{"Ada Writer"},
		OpenLibraryWorkKey: "/works/OLALPHA1W",
		ISBN:               "9780441172719",
		Owned:              true,
	})
	if err != nil {
		t.Fatal(err)
	}
	wClean, err := s.CreateWork(ctx, alice, CreateWorkInput{
		Title:   "Beta Clean",
		Authors: []string{"Ben Writer"},
		Owned:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Override gore locally and dismiss violence; leave grief overlaid from dataset.
	if _, err := s.AddContentWarning(ctx, alice, wHas.ID, ContentWarningInput{
		Label:          "Custom Gore",
		Severity:       "minor",
		OpenWarningsID: "ow.gore",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DismissContentWarning(ctx, alice, wHas.ID, "ow.violence", "Violence"); err != nil {
		t.Fatal(err)
	}

	stub := &stubOfflineOWLookup{
		results: []*OpenWarningsResult{
			{
				WarningStatus: "has_warnings",
				Warnings: []OpenWarningsRolledUpWarning{
					{WarningID: "ow.gore", Label: "Gore", Domain: "Violence", Severity: "graphic", Sources: []string{"btw"}},
					{WarningID: "ow.violence", Label: "Violence", Domain: "Violence", Severity: "moderate", Sources: []string{"btw"}},
					{WarningID: "ow.grief", Label: "Grief", Domain: "Death & Grief", Severity: "moderate", Spoiler: true, Sources: []string{"community"}},
				},
			},
			{
				WarningStatus: "verified_none",
			},
		},
	}
	s.SetOpenWarningsLookup(stub)

	works, err := s.OfflineWorks(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	if stub.batchCalls != 1 || len(stub.lastQuery) != 2 {
		t.Fatalf("expected 1 batch lookup of 2 works, got calls=%d len=%d", stub.batchCalls, len(stub.lastQuery))
	}
	if stub.lastQuery[0].OpenLibraryWorkID != "/works/OLALPHA1W" || stub.lastQuery[0].Author != "Ada Writer" {
		t.Fatalf("unexpected batch query[0]: %+v", stub.lastQuery[0])
	}

	byID := map[string]OfflineWork{}
	for _, w := range works {
		byID[w.ID] = w
	}
	alpha := byID[wHas.ID]
	if alpha.ContentWarningStatus != ContentWarningStatusHasWarnings || len(alpha.ContentWarnings) != 2 {
		t.Fatalf("alpha warnings=%+v status=%q", alpha.ContentWarnings, alpha.ContentWarningStatus)
	}
	if alpha.ContentWarnings[0].Label != "Grief" || alpha.ContentWarnings[0].Origin != ContentWarningOriginOpenWarnings || !alpha.ContentWarnings[0].Spoiler {
		t.Fatalf("unexpected overlaid warning: %+v", alpha.ContentWarnings[0])
	}
	if alpha.ContentWarnings[1].Label != "Custom Gore" || alpha.ContentWarnings[1].Origin != ContentWarningOriginLocal || alpha.ContentWarnings[1].WarningID != "ow.gore" {
		t.Fatalf("unexpected local override warning: %+v", alpha.ContentWarnings[1])
	}

	beta := byID[wClean.ID]
	if beta.ContentWarningStatus != ContentWarningStatusVerifiedNone || beta.ContentWarnings == nil || len(beta.ContentWarnings) != 0 {
		t.Fatalf("beta warnings=%#v status=%q", beta.ContentWarnings, beta.ContentWarningStatus)
	}
}

func TestOfflineWarningSnapshotAcrossOverrideCommit(t *testing.T) {
	t.Parallel()
	s, alice, _ := audiobookFixture(t)
	// Allow a writer to commit on a second WAL connection while the reader is open.
	s.db.SetMaxOpenConns(2)
	ctx := t.Context()

	w, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Dismissed warning", Owned: true})
	if err != nil {
		t.Fatal(err)
	}
	const warningID = "ow.violence"
	if _, err := s.DismissContentWarning(ctx, alice, w.ID, warningID, "Violence"); err != nil {
		t.Fatal(err)
	}
	s.SetOpenWarningsLookup(&stubOfflineOWLookup{results: []*OpenWarningsResult{{
		Warnings: []OpenWarningsRolledUpWarning{{WarningID: warningID, Label: "Violence", Severity: "moderate"}},
	}}})

	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	index := map[string]int{w.ID: 0}
	var count int
	err = tx.QueryRowContext(ctx, `SELECT count(*) FROM work_content_warnings`).Scan(&count)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddContentWarning(ctx, alice, w.ID, ContentWarningInput{
		Label: "Local violence", Severity: "minor", OpenWarningsID: warningID,
	}); err != nil {
		t.Fatal(err)
	}
	warningsByID, dismissalsByID, err := loadPersistedWarningSnapshot(ctx, tx, alice)
	if err != nil {
		t.Fatal(err)
	}
	warnings := map[int][]ContentWarning{index[w.ID]: warningsByID[w.ID]}
	dismissals := map[int][]DismissedContentWarning{index[w.ID]: dismissalsByID[w.ID]}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	before := []OfflineWork{{ID: w.ID, Title: w.Title}}
	if err := s.applyOfflineOpenWarnings(ctx, before, []string{""}, warnings, dismissals); err != nil {
		t.Fatal(err)
	}
	if got := before[0].ContentWarnings; len(got) != 0 {
		t.Fatalf("in-flight snapshot resurrected a dismissed warning: %+v", got)
	}

	after, err := s.OfflineWorks(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	if got := after[0].ContentWarnings; len(got) != 1 || got[0].WarningID != warningID || got[0].Origin != ContentWarningOriginLocal {
		t.Fatalf("new snapshot should show only the local override, got %+v", got)
	}
}

type failingOfflineOWLookup struct{ err error }

func (l failingOfflineOWLookup) LookupBook(context.Context, OpenWarningsQuery) (*OpenWarningsResult, error) {
	return nil, l.err
}

func (l failingOfflineOWLookup) LookupBooksBatch(context.Context, []OpenWarningsQuery) ([]*OpenWarningsResult, error) {
	return nil, l.err
}

func TestOfflineWorksOpenWarningsLookupErrorPropagates(t *testing.T) {
	t.Parallel()
	s, alice, _ := audiobookFixture(t)
	ctx := t.Context()
	w, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Local Warned", Owned: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddContentWarning(ctx, alice, w.ID, ContentWarningInput{Label: "Local Gore", Severity: "minor"}); err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("openwarnings unavailable")
	s.SetOpenWarningsLookup(failingOfflineOWLookup{err: sentinel})

	works, err := s.OfflineWorks(ctx, alice)
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected wrapped sentinel, got err=%v", err)
	}
	if works != nil {
		t.Fatalf("expected nil works on lookup failure, got %+v", works)
	}
}
