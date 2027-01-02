package library

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
)

type queryHook func(n int) error

type countingConnector struct {
	drv     driver.Driver
	dsn     string
	queries atomic.Int64
	onQuery atomic.Pointer[queryHook]
}

func (c *countingConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.drv.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &countingConn{Conn: conn, parent: c}, nil
}

func (c *countingConnector) Driver() driver.Driver { return c.drv }

type countingConn struct {
	driver.Conn
	parent *countingConnector
}

func (c *countingConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
}

func (c *countingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	n := int(c.parent.queries.Add(1))
	if hook := c.parent.onQuery.Load(); hook != nil {
		if err := (*hook)(n); err != nil {
			return nil, err
		}
	}
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func (c *countingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func openExportTestDB(t *testing.T) (path string, s *Store, conn *sql.DB, alice, bob string) {
	t.Helper()
	dir := t.TempDir()
	path = filepath.Join(dir, "onshelf.db")
	conn, err := db.Open(path)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	as := auth.NewStore(conn)
	ctx := context.Background()
	a, err := as.CreateUser(ctx, "alice@example.test", "Alice", "password123", "admin")
	if err != nil {
		t.Fatalf("create alice: %v", err)
	}
	b, err := as.CreateUser(ctx, "bob@example.test", "Bob", "password123", "member")
	if err != nil {
		t.Fatalf("create bob: %v", err)
	}
	return path, NewStore(conn, filepath.Join(dir, "covers")), conn, a.ID, b.ID
}

func openCountingStore(t *testing.T, baseConn *sql.DB, dbPath string) (*Store, *countingConnector) {
	t.Helper()
	dsn := "file:" + filepath.ToSlash(dbPath) + "?_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)"
	cc := &countingConnector{drv: baseConn.Driver(), dsn: dsn}
	observed := sql.OpenDB(cc)
	observed.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = observed.Close() })
	return NewStore(observed, filepath.Join(filepath.Dir(dbPath), "covers")), cc
}

func valPtr[T any](v T) *T { return &v }

func TestExportWorksMatchesGetWork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, s, conn, alice, bob := openExportTestDB(t)

	// Empty library returns a non-nil empty slice.
	empty, err := s.ExportWorks(ctx, alice)
	if err != nil {
		t.Fatalf("empty ExportWorks: %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Fatalf("empty ExportWorks = %#v, want non-nil empty slice", empty)
	}

	// Richly populated work with every WorkDetail field set, plus Bob's private state.
	pos := 1.5
	pages := 412
	rich, err := s.CreateWork(ctx, alice, CreateWorkInput{
		Title:              "The Alpha Chronology",
		Authors:            []string{"Ada Primary", "Grace Coauthor"},
		Description:        "Rich description",
		FirstPublishedYear: valPtr(2020),
		OpenLibraryWorkKey: "/works/OL1W",
		ISBN:               "9780441172719",
		ASIN:               "B000ALPHA1",
		Format:             "hardcover",
		PageCount:          &pages,
		SeriesName:         "Zeta Cycle",
		SeriesPosition:     &pos,
		Status:             "read",
		Rating:             valPtr(4.75),
		Tags:               []string{"fav", "reread"},
		Owned:              true,
	})
	if err != nil {
		t.Fatalf("create rich work: %v", err)
	}
	// Populate extra catalog columns (cover, hardcover ID, overrides, enrichment/index tags errors),
	// a second series with explicit position_label, and a second author role.
	if _, err := conn.ExecContext(ctx, `
		UPDATE works SET
			hardcover_book_id = 42,
			cover_path = 'alpha.jpg',
			metadata_overrides_json = '["title","description"]',
			enrichment_status = 'failed',
			enrichment_error = 'timeout',
			genres_json = '["Sci-Fi","Space"]',
			index_tags_json = '["space opera","found family"]',
			index_tags_status = 'failed',
			index_tags_error = 'rate limited'
		WHERE id = ?`, rich.ID); err != nil {
		t.Fatalf("update rich work metadata: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `UPDATE work_series SET position_label = '' WHERE work_id = ? AND series_id IN (SELECT id FROM series WHERE name = 'Zeta Cycle')`, rich.ID); err != nil {
		t.Fatalf("clear zeta cycle position_label: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO series (id, name, normalized_name, created_at) VALUES ('ser-a', 'Alpha Quartet', 'alpha quartet', 1), ('ser-m', 'Middle Unnumbered', 'middle unnumbered', 2)`); err != nil {
		t.Fatalf("insert extra series: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO work_series (work_id, series_id, position, position_label) VALUES (?, 'ser-a', 2.0, 'Book Two'), (?, 'ser-m', NULL, '')`, rich.ID, rich.ID); err != nil {
		t.Fatalf("link extra series: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO authors (id, name, normalized_name, created_at) VALUES ('auth-nar', 'Narrator Ned', 'narrator ned', 1), ('auth-tr', 'Aaron Translator', 'aaron translator', 2)`); err != nil {
		t.Fatalf("insert extra authors: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO work_authors (work_id, author_id, role, position) VALUES (?, 'auth-nar', 'narrator', 2), (?, 'auth-tr', 'translator', 3)`, rich.ID, rich.ID); err != nil {
		t.Fatalf("link extra authors: %v", err)
	}
	// Add a second edition with later created_at and a lower-priority edition to verify PrimaryISBN/PageCount selection.
	if _, err := conn.ExecContext(ctx, `
		INSERT INTO editions (id, work_id, isbn10, isbn13, asin, format, title, publisher, published_year, page_count, duration_seconds, language, created_at)
		VALUES ('ed-audio', ?, '', '', 'B000AUDIO1', 'audiobook', 'Audio Ed', 'Sound Pub', 2021, NULL, 36000, 'en', 9999999999999)`, rich.ID); err != nil {
		t.Fatalf("insert audio edition: %v", err)
	}
	// Second copy for Alice: managed Audiobookshelf copy observed by Alice (also observed by Bob), plus Bob's manual copy.
	if _, err := conn.ExecContext(ctx, `
		INSERT INTO copies (id, work_id, edition_id, format, quantity, owner_user_id, lent_to, notes, acquired_at, source, audiobookshelf_url, created_at, updated_at)
		VALUES ('copy-abs', ?, 'ed-audio', 'audiobook', 1, NULL, '', '', '', 'audiobookshelf', 'https://abs.example.test/item/li_alpha', 2000, 2000)`, rich.ID); err != nil {
		t.Fatalf("insert abs copy: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `
		INSERT INTO audiobookshelf_connections (user_id, server_url, encrypted_token, created_at, updated_at)
		VALUES (?, 'https://abs.example.test', X'01', 2000, 2000), (?, 'https://abs.example.test', X'01', 2000, 2000)`, alice, bob); err != nil {
		t.Fatalf("insert abs connections: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `
		INSERT INTO audiobookshelf_copy_observations (user_id, copy_id)
		VALUES (?, 'copy-abs'), (?, 'copy-abs')`, alice, bob); err != nil {
		t.Fatalf("insert abs observations: %v", err)
	}
	if _, err := s.AddCopy(ctx, bob, rich.ID, CopyInput{Format: "ebook", Quantity: 1, Notes: "bob-private-copy", LentTo: "BobFriend"}); err != nil {
		t.Fatalf("add bob copy: %v", err)
	}
	// Ownerless legacy copy must not be exported or count as owned.
	if _, err := conn.ExecContext(ctx, `
		INSERT INTO copies (id, work_id, format, quantity, owner_user_id, lent_to, notes, acquired_at, source, audiobookshelf_url, created_at, updated_at)
		VALUES ('copy-legacy', ?, 'paperback', 3, NULL, '', 'legacy-orphan', '', 'manual', '', 1500, 1500)`, rich.ID); err != nil {
		t.Fatalf("insert legacy copy: %v", err)
	}
	// Alice's full user_book with impression, overflow, lock, and extraction state.
	if _, err := s.UpsertUserState(ctx, alice, rich.ID, UserStateInput{
		Status:             valPtr("read"),
		Rating:             valPtr(4.75),
		Reflection:         valPtr("Alice reflection"),
		Tags:               []string{"fav", "reread"},
		DateAdded:          valPtr("2024-01-02"),
		Impression:         &Impression{Summary: "Sharp and moving", Moods: []string{"reflective", "hopeful"}, Pace: valPtr("medium"), Worked: []string{"writing"}, Dragged: []string{"pacing"}, Keep: valPtr("reread")},
		ImpressionOverflow: &ImpressionOverflow{Moods: []string{"CustomMood"}, Pace: valPtr("Brisk")},
	}); err != nil {
		t.Fatalf("upsert alice user state: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `
		INSERT INTO impression_extractions (user_id, work_id, status, error, job_id, updated_at)
		VALUES (?, ?, 'failed', 'provider error', 'job-1', 12345)`, alice, rich.ID); err != nil {
		t.Fatalf("insert extraction: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO user_up_next (user_id, work_id, position, added_at) VALUES (?, ?, 1, 100)`, alice, rich.ID); err != nil {
		t.Fatalf("insert up next: %v", err)
	}
	// Alice's read runs: one finished with dates + metrics, one finished without dates, one dnf.
	if _, err := s.AddReadRun(ctx, alice, rich.ID, ReadRunInput{EditionID: "ed-audio", Format: "audiobook", Status: "finished", StartedAt: "2024-01-05", FinishedAt: "2024-02-01", DurationSeconds: valPtr(36000), Source: "audiobookshelf", SourceKey: "abs:1"}); err != nil {
		t.Fatalf("add finished run 1: %v", err)
	}
	if _, err := s.AddReadRun(ctx, alice, rich.ID, ReadRunInput{Format: "hardcover", Status: "finished", PagesRead: valPtr(412), Source: "manual"}); err != nil {
		t.Fatalf("add finished run 2: %v", err)
	}
	if _, err := s.AddReadRun(ctx, alice, rich.ID, ReadRunInput{Format: "hardcover", Status: "dnf", StartedAt: "2023-06-01", FinishedAt: "2023-06-15"}); err != nil {
		t.Fatalf("add dnf run: %v", err)
	}
	// Bob's personal state and read run on the shared work must never leak to Alice.
	if _, err := s.UpsertUserState(ctx, bob, rich.ID, UserStateInput{
		Status:     valPtr("dnf"),
		Rating:     valPtr(1.25),
		Reflection: valPtr("Bob secret reflection"),
		Tags:       []string{"bob-tag"},
	}); err != nil {
		t.Fatalf("upsert bob user state: %v", err)
	}
	if _, err := s.AddReadRun(ctx, bob, rich.ID, ReadRunInput{Format: "ebook", Status: "finished", FinishedAt: "2025-05-05"}); err != nil {
		t.Fatalf("add bob run: %v", err)
	}

	// Minimal work visible only via Up Next (no user_books, copies, runs, authors, series, editions, cover).
	upNextOnly, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Minimal Queue Book"})
	if err != nil {
		t.Fatalf("create upNextOnly: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `DELETE FROM user_books WHERE user_id = ? AND work_id = ?`, alice, upNextOnly.ID); err != nil {
		t.Fatalf("clear upNextOnly user_book: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO user_up_next (user_id, work_id, position, added_at) VALUES (?, ?, 2, 101)`, alice, upNextOnly.ID); err != nil {
		t.Fatalf("insert upNextOnly queue: %v", err)
	}

	// Run-only work (no user_books, no copies).
	runOnly, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Run Only Book"})
	if err != nil {
		t.Fatalf("create runOnly: %v", err)
	}
	if _, err := s.AddReadRun(ctx, alice, runOnly.ID, ReadRunInput{Format: "paperback", Status: "reading", StartedAt: "2025-01-01"}); err != nil {
		t.Fatalf("add runOnly run: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `DELETE FROM user_books WHERE user_id = ? AND work_id = ?`, alice, runOnly.ID); err != nil {
		t.Fatalf("clear runOnly user_book: %v", err)
	}

	// Copy-only work (same sort_title as another work to check id tie-breaker).
	copyOnlyA, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Tie Title", Authors: []string{"Tie Author A"}, Owned: true})
	if err != nil {
		t.Fatalf("create copyOnlyA: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `DELETE FROM user_books WHERE user_id = ? AND work_id = ?`, alice, copyOnlyA.ID); err != nil {
		t.Fatalf("clear copyOnlyA user_book: %v", err)
	}
	copyOnlyB, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Tie Title", Authors: []string{"Tie Author B"}, Owned: true})
	if err != nil {
		t.Fatalf("create copyOnlyB: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `DELETE FROM user_books WHERE user_id = ? AND work_id = ?`, alice, copyOnlyB.ID); err != nil {
		t.Fatalf("clear copyOnlyB user_book: %v", err)
	}

	// Bob-only hidden work must not appear in Alice's export.
	if _, err := s.CreateWork(ctx, bob, CreateWorkInput{Title: "Bob Hidden Work", Owned: true, Status: "reading"}); err != nil {
		t.Fatalf("create bob hidden work: %v", err)
	}

	got, err := s.ExportWorks(ctx, alice)
	if err != nil {
		t.Fatalf("ExportWorks: %v", err)
	}
	if len(got) != 5 {
		t.Fatalf("len(ExportWorks) = %d, want 5", len(got))
	}
	for i := 1; i < len(got); i++ {
		prev, cur := got[i-1], got[i]
		if prev.SortTitle > cur.SortTitle || (prev.SortTitle == cur.SortTitle && prev.ID >= cur.ID) {
			t.Fatalf("out of order: (%q, %q) before (%q, %q)", prev.SortTitle, prev.ID, cur.SortTitle, cur.ID)
		}
	}
	for _, exported := range got {
		want, err := s.GetWork(ctx, alice, exported.ID)
		if err != nil {
			t.Fatalf("GetWork(%s): %v", exported.ID, err)
		}
		if !reflect.DeepEqual(exported, *want) {
			t.Fatalf("ExportWorks(%s) mismatch:\n got: %#v\nwant: %#v", exported.ID, exported, *want)
		}
	}

	// Verify Bob's private data did not leak into the exported rich work.
	for _, exported := range got {
		if exported.ID != rich.ID {
			continue
		}
		if exported.OwnedCopies != 2 || len(exported.Copies) != 2 {
			t.Fatalf("rich work copies = %d (%#v), want 2", exported.OwnedCopies, exported.Copies)
		}
		if exported.ReadCount != 2 || exported.LastFinishedAt != "2024-02-01" {
			t.Fatalf("rich work read stats = (%d, %q), want (2, 2024-02-01)", exported.ReadCount, exported.LastFinishedAt)
		}
		if exported.UserBook.ImpressionExtraction == nil || exported.UserBook.ImpressionExtraction.Status != "failed" {
			t.Fatalf("rich work extraction = %#v, want failed extraction", exported.UserBook.ImpressionExtraction)
		}
	}

	// Verify author ordering/roles, series ordering/positions/labels, and empty arrays agree across views.
	assertWorkRelationships(t, ctx, s, alice, got, rich.ID, upNextOnly.ID)

	// Empty userID sees nothing and succeeds without error.
	anon, err := s.ExportWorks(ctx, "")
	if err != nil || anon == nil || len(anon) != 0 {
		t.Fatalf("ExportWorks('') = %#v, %v; want non-nil empty slice", anon, err)
	}
}

func assertWorkRelationships(t *testing.T, ctx context.Context, s *Store, userID string, exported []WorkDetail, richID, emptyID string) {
	t.Helper()
	search, err := s.SearchWorks(ctx, userID, ListFilter{}, SearchProviders{})
	if err != nil {
		t.Fatalf("SearchWorks: %v", err)
	}
	summaries := make(map[string]WorkSummary, len(search.Works))
	for _, w := range search.Works {
		summaries[w.ID] = w
	}
	wantAuthors := []struct{ name, role string }{
		{"Ada Primary", "author"},
		{"Grace Coauthor", "author"},
		{"Narrator Ned", "narrator"},
		{"Aaron Translator", "translator"},
	}
	wantSeries := []struct {
		name  string
		pos   *float64
		label string
	}{
		{"Alpha Quartet", valPtr(2.0), "Book Two"},
		{"Middle Unnumbered", nil, ""},
		{"Zeta Cycle", valPtr(1.5), "1.5"},
	}
	for _, d := range exported {
		ws, ok := summaries[d.ID]
		if !ok {
			t.Fatalf("SearchWorks missing exported work %s", d.ID)
		}
		if !reflect.DeepEqual(ws.Authors, d.Authors) || !reflect.DeepEqual(ws.Series, d.Series) {
			t.Fatalf("work %s relationship mismatch between SearchWorks and ExportWorks:\n search: %#v / %#v\n export: %#v / %#v", d.ID, ws.Authors, ws.Series, d.Authors, d.Series)
		}
		if d.ID == richID {
			if len(d.Authors) != len(wantAuthors) {
				t.Fatalf("rich authors = %#v, want %d entries", d.Authors, len(wantAuthors))
			}
			for i, want := range wantAuthors {
				if d.Authors[i].Name != want.name || d.Authors[i].Role != want.role {
					t.Fatalf("rich author[%d] = %#v, want %+v", i, d.Authors[i], want)
				}
			}
			if len(d.Series) != len(wantSeries) {
				t.Fatalf("rich series = %#v, want %d entries", d.Series, len(wantSeries))
			}
			for i, want := range wantSeries {
				if d.Series[i].Name != want.name || !reflect.DeepEqual(d.Series[i].Position, want.pos) || d.Series[i].PositionLabel != want.label {
					t.Fatalf("rich series[%d] = %#v, want %+v", i, d.Series[i], want)
				}
			}
		}
		if d.ID == emptyID {
			if d.Authors == nil || len(d.Authors) != 0 || d.Series == nil || len(d.Series) != 0 {
				t.Fatalf("empty work relationships = %#v / %#v, want non-nil empty slices", d.Authors, d.Series)
			}
		}
	}
}

func TestExportWorksConstantQueryCount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath, s, conn, alice, _ := openExportTestDB(t)
	observed, cc := openCountingStore(t, conn, dbPath)

	next := 0
	seed := func(total int) {
		for i := 0; i < total; i++ {
			next++
			if _, err := s.CreateWork(ctx, alice, CreateWorkInput{
				Title:   fmt.Sprintf("Book %04d", next),
				Authors: []string{fmt.Sprintf("Author %d", next%10)},
				Owned:   true,
				Status:  "read",
				Rating:  valPtr(4.0),
				Tags:    []string{"tag"},
			}); err != nil {
				t.Fatalf("seed work %d: %v", next, err)
			}
		}
	}

	seed(1)
	cc.queries.Store(0)
	got1, err := observed.ExportWorks(ctx, alice)
	if err != nil || len(got1) != 1 {
		t.Fatalf("ExportWorks(1): len=%d err=%v", len(got1), err)
	}
	q1 := cc.queries.Load()

	seed(9) // total 10
	cc.queries.Store(0)
	got10, err := observed.ExportWorks(ctx, alice)
	if err != nil || len(got10) != 10 {
		t.Fatalf("ExportWorks(10): len=%d err=%v", len(got10), err)
	}
	q10 := cc.queries.Load()

	seed(140) // total 150
	cc.queries.Store(0)
	got150, err := observed.ExportWorks(ctx, alice)
	if err != nil || len(got150) != 150 {
		t.Fatalf("ExportWorks(150): len=%d err=%v", len(got150), err)
	}
	q150 := cc.queries.Load()

	if q1 != 9 || q10 != q1 || q150 != q1 {
		t.Fatalf("query counts not constant: 1=%d, 10=%d, 150=%d (want 9 each)", q1, q10, q150)
	}
}

func TestExportWorksSnapshotIsolationUnderConcurrentDeletes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath, writer, writerConn, alice, _ := openExportTestDB(t)
	reader, cc := openCountingStore(t, writerConn, dbPath)

	deletedWork, err := writer.CreateWork(ctx, alice, CreateWorkInput{
		Title:   "Deleted Mid Export",
		Authors: []string{"Gone Author"},
		Owned:   true,
		Status:  "read",
		Rating:  valPtr(5.0),
	})
	if err != nil {
		t.Fatalf("create deletedWork: %v", err)
	}
	if _, err := writer.AddReadRun(ctx, alice, deletedWork.ID, ReadRunInput{Format: "paperback", Status: "finished", FinishedAt: "2024-03-01"}); err != nil {
		t.Fatalf("add deletedWork run: %v", err)
	}

	copyOnlyWork, err := writer.CreateWork(ctx, alice, CreateWorkInput{
		Title:   "Copy Removed Mid Export",
		Authors: []string{"Copy Author"},
		Owned:   true,
	})
	if err != nil {
		t.Fatalf("create copyOnlyWork: %v", err)
	}
	if _, err := writerConn.ExecContext(ctx, `DELETE FROM user_books WHERE user_id = ? AND work_id = ?`, alice, copyOnlyWork.ID); err != nil {
		t.Fatalf("clear copyOnlyWork user_book: %v", err)
	}

	twoCopyWork, err := writer.CreateWork(ctx, alice, CreateWorkInput{
		Title:   "One Copy Removed Mid Export",
		Authors: []string{"Shared Author"},
		Owned:   true,
	})
	if err != nil {
		t.Fatalf("create twoCopyWork: %v", err)
	}
	extraCopy, err := writer.AddCopy(ctx, alice, twoCopyWork.ID, CopyInput{Format: "hardcover", Quantity: 1, Notes: "removed"})
	if err != nil {
		t.Fatalf("add extra copy: %v", err)
	}

	// Capture expected pre-mutation snapshot via GetWork.
	wantByID := map[string]WorkDetail{}
	for _, id := range []string{deletedWork.ID, copyOnlyWork.ID, twoCopyWork.ID} {
		d, err := writer.GetWork(ctx, alice, id)
		if err != nil {
			t.Fatalf("GetWork(%s): %v", id, err)
		}
		wantByID[id] = *d
	}

	// Right before query #2 (after the works snapshot query #1 has closed inside
	// ExportWorks's read-only transaction), delete a work and remove copies on the
	// separate writer connection.
	var fired atomic.Bool
	hook := queryHook(func(n int) error {
		if n != 2 || !fired.CompareAndSwap(false, true) {
			return nil
		}
		if _, err := writerConn.ExecContext(ctx, `DELETE FROM works WHERE id = ?`, deletedWork.ID); err != nil {
			return fmt.Errorf("concurrent delete work: %w", err)
		}
		if err := writer.DeleteCopy(ctx, alice, copyOnlyWork.Copies[0].ID); err != nil {
			return fmt.Errorf("concurrent delete last copy: %w", err)
		}
		if err := writer.DeleteCopy(ctx, alice, extraCopy.ID); err != nil {
			return fmt.Errorf("concurrent delete extra copy: %w", err)
		}
		return nil
	})
	cc.onQuery.Store(&hook)

	snapshot, err := reader.ExportWorks(ctx, alice)
	if err != nil {
		t.Fatalf("ExportWorks under concurrent delete/copy removal failed: %v", err)
	}
	if !fired.Load() {
		t.Fatal("concurrent mutation hook never fired")
	}
	if len(snapshot) != 3 {
		t.Fatalf("snapshot len = %d, want 3 (pre-mutation snapshot)", len(snapshot))
	}
	for _, got := range snapshot {
		want := wantByID[got.ID]
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("snapshot mismatch for %s:\n got: %#v\nwant: %#v", got.ID, got, want)
		}
	}

	// A subsequent export sees the committed deletions and copy removal.
	cc.onQuery.Store(nil)
	after, err := reader.ExportWorks(ctx, alice)
	if err != nil {
		t.Fatalf("post-mutation ExportWorks: %v", err)
	}
	if len(after) != 1 || after[0].ID != twoCopyWork.ID || after[0].OwnedCopies != 1 {
		t.Fatalf("post-mutation ExportWorks = %#v, want only twoCopyWork with 1 copy", after)
	}
}

func TestExportWorksIncludesKindleCopies(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, s, _, alice, _ := openExportTestDB(t)
	w, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Kindle Export", Owned: true, Provider: "kindle", ASIN: "B00EXPORT1"})
	if err != nil {
		t.Fatalf("create kindle work: %v", err)
	}
	got, err := s.ExportWorks(ctx, alice)
	if err != nil || len(got) != 1 {
		t.Fatalf("ExportWorks = %#v, %v", got, err)
	}
	if !reflect.DeepEqual(got[0], *w) {
		t.Fatalf("export mismatch:\n got: %#v\nwant: %#v", got[0], *w)
	}
	raw, err := json.Marshal(got[0])
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded struct {
		KindleURL string `json:"kindle_url"`
		Copies    []struct {
			Provider   string `json:"provider"`
			KindleASIN string `json:"kindle_asin"`
		} `json:"copies"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded.KindleURL != "https://read.amazon.com/?asin=B00EXPORT1" || len(decoded.Copies) != 1 ||
		decoded.Copies[0].Provider != "kindle" || decoded.Copies[0].KindleASIN != "B00EXPORT1" {
		t.Fatalf("exported JSON = %s", raw)
	}
}

func TestPrimaryISBNAgreesAcrossGetWorkSearchAndExport(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, s, conn, alice, _ := openExportTestDB(t)

	multi, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Primary Multi", ISBN: "9780441172719", Owned: true})
	if err != nil {
		t.Fatalf("create multi: %v", err)
	}
	// Older ISBN-10-only edition must lose to the ISBN-13 edition by rank.
	if _, err := conn.ExecContext(ctx, `
		INSERT INTO editions (id, work_id, isbn10, isbn13, asin, format, title, publisher, published_year, page_count, duration_seconds, language, created_at)
		VALUES ('ed-isbn10', ?, '0553573403', '', '', 'paperback', '', '', 1990, 300, 0, 'en', 1)`, multi.ID); err != nil {
		t.Fatalf("insert isbn10 edition: %v", err)
	}
	noISBN, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Primary None", Owned: true})
	if err != nil {
		t.Fatalf("create no-isbn: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `
		INSERT INTO editions (id, work_id, isbn10, isbn13, asin, format, title, publisher, published_year, page_count, duration_seconds, language, created_at)
		VALUES ('ed-asin', ?, '', '', 'B000NOISBN', 'audiobook', '', '', 2000, NULL, 3600, 'en', 1)`, noISBN.ID); err != nil {
		t.Fatalf("insert asin edition: %v", err)
	}

	exported, err := s.ExportWorks(ctx, alice)
	if err != nil {
		t.Fatalf("ExportWorks: %v", err)
	}
	search, err := s.SearchWorks(ctx, alice, ListFilter{}, SearchProviders{})
	if err != nil {
		t.Fatalf("SearchWorks: %v", err)
	}
	wantISBN := map[string]string{multi.ID: "9780441172719", noISBN.ID: ""}
	for id, want := range wantISBN {
		detail, err := s.GetWork(ctx, alice, id)
		if err != nil {
			t.Fatalf("GetWork(%s): %v", id, err)
		}
		if detail.PrimaryISBN != want {
			t.Fatalf("GetWork(%s).PrimaryISBN = %q, want %q", id, detail.PrimaryISBN, want)
		}
		for _, w := range search.Works {
			if w.ID == id && w.PrimaryISBN != want {
				t.Fatalf("SearchWorks(%s).PrimaryISBN = %q, want %q", id, w.PrimaryISBN, want)
			}
		}
		for _, w := range exported {
			if w.ID == id && w.PrimaryISBN != want {
				t.Fatalf("ExportWorks(%s).PrimaryISBN = %q, want %q", id, w.PrimaryISBN, want)
			}
		}
	}
}

func TestExportWorksAudiobookshelfObserverVisibility(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, s, conn, alice, bob := openExportTestDB(t)
	work, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Observed audiobook"})
	if err != nil {
		t.Fatalf("create work: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `DELETE FROM user_books WHERE user_id = ? AND work_id = ?`, alice, work.ID); err != nil {
		t.Fatalf("remove personal state: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO copies (id, work_id, format, quantity, owner_user_id, source, audiobookshelf_url, created_at, updated_at)
		VALUES ('observed-copy', ?, 'audiobook', 1, NULL, 'audiobookshelf', 'https://abs.example.test/item/1', 1, 1)`, work.ID); err != nil {
		t.Fatalf("insert managed copy: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO audiobookshelf_connections (user_id, server_url, encrypted_token, created_at, updated_at)
		VALUES (?, 'https://abs.example.test', X'01', 1, 1)`, alice); err != nil {
		t.Fatalf("insert connection: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO audiobookshelf_copy_observations (user_id, copy_id) VALUES (?, 'observed-copy')`, alice); err != nil {
		t.Fatalf("insert observation: %v", err)
	}
	observed, err := s.ExportWorks(ctx, alice)
	if err != nil || len(observed) != 1 {
		t.Fatalf("observer export = %#v, %v; want one work", observed, err)
	}
	if observed[0].ID != work.ID || observed[0].OwnedCopies != 1 || len(observed[0].Copies) != 1 || observed[0].Copies[0].ID != "observed-copy" {
		t.Fatalf("observer export = %#v; want work with owned managed copy", observed[0])
	}
	hidden, err := s.ExportWorks(ctx, bob)
	if err != nil || len(hidden) != 0 {
		t.Fatalf("non-observer export before visibility = %#v, %v; want empty", hidden, err)
	}
	if _, err := s.UpsertUserState(ctx, bob, work.ID, UserStateInput{Status: valPtr("tbr")}); err != nil {
		t.Fatalf("add independent visibility: %v", err)
	}
	visible, err := s.ExportWorks(ctx, bob)
	if err != nil || len(visible) != 1 {
		t.Fatalf("non-observer export after visibility = %#v, %v; want one work", visible, err)
	}
	if visible[0].ID != work.ID || visible[0].OwnedCopies != 0 || len(visible[0].Copies) != 0 {
		t.Fatalf("non-observer export = %#v; want work without managed copy or ownership", visible[0])
	}
}
