package library

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
)

func TestWorkSummaryAgreesWithDetail(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)
	rating := 4.25
	w, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Shared", Owned: true, Status: "read", Rating: &rating, Tags: []string{"Favourite"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddCopy(ctx, alice, w.ID, CopyInput{Quantity: 2, Format: "hardcover"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddReadRun(ctx, alice, w.ID, ReadRunInput{Status: "finished", FinishedAt: "2025-02-01"}); err != nil {
		t.Fatal(err)
	}
	for _, userID := range []string{alice, bob, ""} {
		d, err := s.GetWork(ctx, userID, w.ID)
		if userID != alice {
			if err != ErrNotFound {
				t.Fatalf("other reader detail %v", err)
			}
			list, total, err := s.ListWorks(ctx, userID, ListFilter{})
			if err != nil || total != 0 || len(list) != 0 {
				t.Fatalf("other reader listing %+v %d %v", list, total, err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if d.OwnedCopies != 3 || !d.Owned || len(d.Copies) != 2 {
			t.Fatalf("user %q: unexpected copies: %+v", userID, d)
		}
		if d.UserStatus != d.UserBook.Status || !reflect.DeepEqual(d.UserRating, d.UserBook.Rating) || !reflect.DeepEqual(d.Tags, d.UserBook.Tags) {
			t.Fatalf("user %q: summary and detail disagree: %+v", userID, d)
		}
		if userID == alice {
			if d.UserStatus != "read" || d.UserRating == nil || *d.UserRating != rating || !reflect.DeepEqual(d.Tags, []string{"Favourite"}) || d.ReadCount != 1 || d.LastFinishedAt != "2025-02-01" {
				t.Fatalf("caller state: %+v", d)
			}
		} else if d.UserStatus != "none" || d.UserRating != nil || len(d.Tags) != 0 || len(d.ReadRuns) != 0 || d.ReadCount != 0 || d.LastFinishedAt != "" {
			t.Fatalf("user %q: leaked personal state: %+v", userID, d)
		}
		list, total, err := s.ListWorks(ctx, userID, ListFilter{})
		if err != nil || total != 1 || len(list) != 1 || !reflect.DeepEqual(list[0], d.WorkSummary) {
			t.Fatalf("user %q: list and detail disagree: %+v total=%d err=%v", userID, list, total, err)
		}
	}
}

func TestWorkHydrationReadError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, _ := audiobookFixture(t)
	w, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Broken catalog", Authors: []string{"Writer"}})
	if err != nil {
		t.Fatal(err)
	}
	// Visibility and the work row still work, but a hydration query fails.
	if _, err := s.db.ExecContext(ctx, "ALTER TABLE work_authors RENAME TO broken_work_authors"); err != nil {
		t.Fatal(err)
	}
	if d, err := s.GetWork(ctx, alice, w.ID); err == nil || !strings.Contains(err.Error(), "work_authors") || d != nil {
		t.Fatalf("GetWork: detail=%+v err=%v", d, err)
	}
	if list, total, err := s.ListWorks(ctx, alice, ListFilter{Sort: "title"}); err == nil || !strings.Contains(err.Error(), "work_authors") || list != nil || total != 0 {
		t.Fatalf("ListWorks: list=%+v total=%d err=%v", list, total, err)
	}
}

func hydrationStore(tb testing.TB) (*Store, string, string) {
	tb.Helper()
	dir := tb.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = conn.Close() })
	users := auth.NewStore(conn)
	a, err := users.SetupAdmin(context.Background(), "a@example.test", "A", "password123")
	if err != nil {
		tb.Fatal(err)
	}
	b, err := users.CreateUser(context.Background(), "b@example.test", "B", "password123", "member")
	if err != nil {
		tb.Fatal(err)
	}
	return NewStore(conn, filepath.Join(dir, "covers")), a.ID, b.ID
}

func testISBN13(n int) string {
	base := fmt.Sprintf("978%09d", n)
	sum := 0
	for i, c := range base {
		sum += int(c-'0') * (1 + 2*(i%2))
	}
	return fmt.Sprintf("%s%d", base, (10-sum%10)%10)
}

// seedHydrationCatalog creates n varied works for alice in series "Saga", all
// repeated in series "Omnibus" and queued for alice in reverse creation order,
// plus bob's private activity. It returns alice's work IDs in creation order.
func seedHydrationCatalog(tb testing.TB, s *Store, alice, bob string, n int) []string {
	tb.Helper()
	ctx := context.Background()
	statuses := []string{"", "tbr", "reading", "read", "dnf"}
	ids := make([]string, 0, n)
	for i := range n {
		in := CreateWorkInput{Title: fmt.Sprintf("Work %03d", i), SeriesName: "Saga", Owned: i%3 != 1, Status: statuses[i%5]}
		if i%5 != 0 {
			in.Authors = []string{fmt.Sprintf("Author %d", i%7), "Co Writer"}
		}
		if i%6 != 0 {
			pos := float64(i + 1)
			in.SeriesPosition = &pos
		}
		if i%4 != 0 {
			in.ISBN = testISBN13(i)
			rating := 0.25 * float64(i%20+1)
			in.Rating = &rating
		}
		if i%3 == 0 {
			pages := 100 + i
			in.PageCount = &pages
		}
		if i%2 == 0 {
			in.Tags = []string{"Even", fmt.Sprintf("t%d", i)}
		}
		w, err := s.CreateWork(ctx, alice, in)
		if err != nil {
			tb.Fatal(err)
		}
		ids = append(ids, w.ID)
		if i%5 == 3 {
			if _, err := s.AddReadRun(ctx, alice, w.ID, ReadRunInput{Status: "finished", FinishedAt: fmt.Sprintf("2025-01-%02d", i%28+1)}); err != nil {
				tb.Fatal(err)
			}
		}
		if i%10 == 0 {
			revealTo(tb, s, bob, w.ID)
			if _, err := s.AddReadRun(ctx, bob, w.ID, ReadRunInput{Status: "finished", FinishedAt: "2024-06-01"}); err != nil {
				tb.Fatal(err)
			}
		}
		if i%9 == 0 {
			if _, err := s.AddCopy(ctx, alice, w.ID, CopyInput{Format: "audiobook", Quantity: 1}); err != nil {
				tb.Fatal(err)
			}
		}
	}
	bobRating := 2.0
	if _, err := s.CreateWork(ctx, bob, CreateWorkInput{Title: "Bob only", SeriesName: "Saga", Rating: &bobRating}); err != nil {
		tb.Fatal(err)
	}
	if _, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Omnibus opener", SeriesName: "Omnibus"}); err != nil {
		tb.Fatal(err)
	}
	for i, id := range ids {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO work_series(work_id, series_id, position)
			SELECT ?, id, ? FROM series WHERE name = 'Omnibus'`, id, map[bool]any{true: nil, false: i + 2}[i%4 == 0]); err != nil {
			tb.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, `INSERT INTO user_up_next(user_id, work_id, position, added_at) VALUES (?, ?, ?, 1)`, alice, id, n-i); err != nil {
			tb.Fatal(err)
		}
	}
	return ids
}

func TestWorkSummaryPrimaryISBNPreference(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := hydrationStore(t)

	type editionSpec struct {
		id        string
		isbn10    string
		isbn13    string
		pages     *int
		createdAt int64
	}
	intPtr := func(v int) *int { return &v }
	cases := []struct {
		title     string
		editions  []editionSpec
		wantISBN  string
		wantPages *int
	}{
		{
			title: "ISBN-10-only beats earlier ISBN-less; pages come from first positive print edition",
			editions: []editionSpec{
				{id: "ed-no-isbn-pages", pages: intPtr(320), createdAt: 1},
				{id: "ed-isbn10-nopages", isbn10: "0140449132", createdAt: 2},
			},
			wantISBN:  "0140449132",
			wantPages: intPtr(320),
		},
		{
			title: "ISBN-13 beats earlier ISBN-10 and ISBN-less with page counts",
			editions: []editionSpec{
				{id: "ed-mixed-none", pages: intPtr(200), createdAt: 1},
				{id: "ed-mixed-10", isbn10: "0306406152", pages: intPtr(250), createdAt: 2},
				{id: "ed-mixed-13", isbn13: "9780441172719", createdAt: 3},
			},
			wantISBN:  "9780441172719",
			wantPages: intPtr(250), // next edition in primary order with pages
		},
		{
			title: "ISBN-10 tier prefers edition with page count",
			editions: []editionSpec{
				{id: "ed-10-nopages", isbn10: "0451524934", createdAt: 1},
				{id: "ed-10-pages", isbn10: "0451526341", pages: intPtr(328), createdAt: 2},
			},
			wantISBN:  "0451526341",
			wantPages: intPtr(328),
		},
		{
			title: "ISBN-13 tier prefers edition with page count",
			editions: []editionSpec{
				{id: "ed-13-nopages", isbn13: "9780141439518", createdAt: 1},
				{id: "ed-13-pages", isbn13: "9780141439556", pages: intPtr(432), createdAt: 2},
			},
			wantISBN:  "9780141439556",
			wantPages: intPtr(432),
		},
		{
			title: "No ISBN selects ISBN-less edition with page count",
			editions: []editionSpec{
				{id: "ed-none-nopages", createdAt: 1},
				{id: "ed-none-pages", pages: intPtr(180), createdAt: 2},
			},
			wantISBN:  "",
			wantPages: intPtr(180),
		},
	}

	wantByID := make(map[string]struct {
		isbn  string
		pages *int
	}, len(cases))
	for _, tc := range cases {
		w, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: tc.title, Owned: true})
		if err != nil {
			t.Fatalf("%s: CreateWork: %v", tc.title, err)
		}
		for _, ed := range tc.editions {
			if _, err := s.db.ExecContext(ctx,
				`INSERT INTO editions (id, work_id, isbn10, isbn13, page_count, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
				ed.id, w.ID, ed.isbn10, ed.isbn13, ed.pages, ed.createdAt,
			); err != nil {
				t.Fatalf("%s: insert edition %s: %v", tc.title, ed.id, err)
			}
		}
		wantByID[w.ID] = struct {
			isbn  string
			pages *int
		}{isbn: tc.wantISBN, pages: tc.wantPages}
	}

	for _, userID := range []string{alice, bob, ""} {
		list, total, err := s.ListWorks(ctx, userID, ListFilter{Sort: "title", Limit: 50})
		wantTotal := len(cases)
		if userID != alice {
			wantTotal = 0
		}
		if err != nil || total != wantTotal || len(list) != wantTotal {
			t.Fatalf("user %q: ListWorks total=%d len=%d err=%v", userID, total, len(list), err)
		}
		for _, ws := range list {
			want := wantByID[ws.ID]
			if ws.PrimaryISBN != want.isbn || !reflect.DeepEqual(ws.PageCount, want.pages) {
				t.Fatalf("user %q work %q: got isbn=%q pages=%v, want isbn=%q pages=%v",
					userID, ws.Title, ws.PrimaryISBN, ws.PageCount, want.isbn, want.pages)
			}
			d, err := s.GetWork(ctx, userID, ws.ID)
			if err != nil {
				t.Fatalf("user %q GetWork %q: %v", userID, ws.Title, err)
			}
			if !reflect.DeepEqual(ws, d.WorkSummary) {
				t.Fatalf("user %q work %q: list %+v != detail %+v", userID, ws.Title, ws, d.WorkSummary)
			}
		}
	}
}

func TestWorkHydrationMatchesDetailAcrossBatches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := hydrationStore(t)
	n := summaryBatchSize + 30
	ids := seedHydrationCatalog(t, s, alice, bob, n)

	for _, userID := range []string{alice, bob, ""} {
		details := map[string]WorkSummary{}
		detail := func(id string) WorkSummary {
			t.Helper()
			if d, ok := details[id]; ok {
				return d
			}
			d, err := s.GetWork(ctx, userID, id)
			if err != nil {
				t.Fatalf("user %q GetWork %s: %v", userID, id, err)
			}
			details[id] = d.WorkSummary
			return d.WorkSummary
		}

		all, total, err := s.ListWorks(ctx, userID, ListFilter{Sort: "title", Limit: 500})
		if err != nil || total != len(all) || (userID == alice && total <= summaryBatchSize) {
			t.Fatalf("user %q: total=%d len=%d err=%v", userID, total, len(all), err)
		}
		for _, w := range all {
			if !reflect.DeepEqual(w, detail(w.ID)) {
				t.Fatalf("user %q: list %+v != detail %+v", userID, w, detail(w.ID))
			}
		}
		paged := []WorkSummary{}
		for offset := 0; offset <= total; offset += 60 {
			page, pageTotal, err := s.ListWorks(ctx, userID, ListFilter{Sort: "title", Limit: 60, Offset: offset})
			if err != nil || pageTotal != total || page == nil {
				t.Fatalf("user %q offset %d: total=%d err=%v", userID, offset, pageTotal, err)
			}
			paged = append(paged, page...)
		}
		if !reflect.DeepEqual(paged, all) {
			t.Fatalf("user %q: paged hydration differs from single page", userID)
		}

		queue, queued, err := s.GetUpNext(ctx, userID)
		if err != nil || queue == nil || queued != len(queue) {
			t.Fatalf("user %q up next: len=%d total=%d err=%v", userID, len(queue), queued, err)
		}
		wantQueue := []string{}
		if userID == alice {
			wantQueue = slices.Clone(ids)
			slices.Reverse(wantQueue)
		}
		gotQueue := []string{}
		for i, w := range queue {
			gotQueue = append(gotQueue, w.ID)
			if !reflect.DeepEqual(w, detail(w.ID)) || *w.UpNextPosition != i+1 {
				t.Fatalf("user %q queue[%d]: %+v != %+v", userID, i, w, detail(w.ID))
			}
		}
		if !reflect.DeepEqual(gotQueue, wantQueue) {
			t.Fatalf("user %q queue order: got %d entries, want %d", userID, len(gotQueue), len(wantQueue))
		}

		series, err := s.ListSeries(ctx, userID)
		if userID == "" {
			if err != nil || len(series) != 0 {
				t.Fatalf("anonymous series %+v %v", series, err)
			}
			continue
		}
		if err != nil || len(series) != 2 || series[0].Name != "Omnibus" || series[1].Name != "Saga" {
			t.Fatalf("user %q series: %+v err=%v", userID, series, err)
		}
		for _, sd := range series {
			one, err := s.GetSeries(ctx, userID, sd.ID)
			if err != nil || !reflect.DeepEqual(*one, sd) {
				t.Fatalf("user %q: GetSeries %s disagrees with ListSeries: err=%v", userID, sd.Name, err)
			}
			owned, read := 0, 0
			for i, e := range sd.Entries {
				d := detail(e.Work.ID)
				if !reflect.DeepEqual(e.Work, d) {
					t.Fatalf("user %q series %s entry %d: %+v != %+v", userID, sd.Name, i, e.Work, d)
				}
				if i > 0 && e.Position != nil && (sd.Entries[i-1].Position == nil || *sd.Entries[i-1].Position > *e.Position) {
					t.Fatalf("user %q series %s: entries out of order at %d", userID, sd.Name, i)
				}
				if d.Owned {
					owned++
				}
				if d.UserStatus == "read" {
					read++
				}
			}
			if sd.TotalBooks != len(sd.Entries) || sd.OwnedBooks != owned || sd.ReadBooks != read || sd.MissingPositions == nil {
				t.Fatalf("user %q series %s counts: %+v", userID, sd.Name, sd)
			}
		}
	}

	page, total, err := s.ListWorks(ctx, alice, ListFilter{Limit: 10, Offset: 10000})
	if err != nil || page == nil || len(page) != 0 || total != n+1 {
		t.Fatalf("empty page: %+v total=%d err=%v", page, total, err)
	}
	if _, err := s.GetSeries(ctx, alice, "missing"); err != ErrNotFound {
		t.Fatalf("missing series: %v", err)
	}
}

// BenchmarkListWorksHydration shows per-page cost scaling with page size;
// hydration issues a fixed set of queries per summaryBatchSize works.
func BenchmarkListWorksHydration(b *testing.B) {
	ctx := context.Background()
	s, alice, bob := hydrationStore(b)
	seedHydrationCatalog(b, s, alice, bob, 400)
	for _, limit := range []int{25, 100, 400} {
		b.Run(fmt.Sprintf("limit=%d", limit), func(b *testing.B) {
			for b.Loop() {
				if _, _, err := s.ListWorks(ctx, alice, ListFilter{Sort: "title", Limit: limit}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
	b.Run("series", func(b *testing.B) {
		for b.Loop() {
			if _, err := s.ListSeries(ctx, alice); err != nil {
				b.Fatal(err)
			}
		}
	})
}
