package library

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
)

type fakeResolver struct {
	byISBN map[string]*CandidateBook
}

func (f fakeResolver) LookupISBN(_ context.Context, isbn string) (*CandidateBook, error) {
	_, i13, _ := NormalizeISBN(isbn)
	if c, ok := f.byISBN[i13]; ok {
		return c, nil
	}
	return f.byISBN[isbn], nil
}

func (fakeResolver) Search(context.Context, string) ([]CandidateBook, error) {
	return nil, nil
}

func TestNormalizeISBN(t *testing.T) {
	t.Parallel()
	i10, i13, ok := NormalizeISBN("0-441-17271-7")
	if !ok || i10 != "0441172717" || i13 != "9780441172719" {
		t.Fatalf("got (%q, %q, %v)", i10, i13, ok)
	}
	i10b, i13b, ok := NormalizeISBN("978-0-441-17271-9")
	if !ok || i10b != "0441172717" || i13b != "9780441172719" {
		t.Fatalf("got (%q, %q, %v)", i10b, i13b, ok)
	}
	if _, _, ok := NormalizeISBN("not-an-isbn"); ok {
		t.Fatal("expected invalid ISBN")
	}
}

func TestWorkLevelCheckSeriesGapsAndStats(t *testing.T) {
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
	store := NewStore(conn, filepath.Join(dir, "covers"))
	store.now = func() time.Time { return time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC) }
	ctx := context.Background()

	pos1 := 1.0
	pos2 := 2.0
	pos25 := 2.5
	pos4 := 4.0
	pages := 658
	rating := 4.75

	w1, err := store.CreateWork(ctx, user.ID, CreateWorkInput{
		Title:              "Dune",
		Authors:            []string{"Frank Herbert"},
		ISBN:               "9780441172719",
		OpenLibraryWorkKey: "/works/OL893415W",
		SeriesName:         "Dune Chronicles",
		SeriesPosition:     &pos1,
		Format:             "hardcover",
		PageCount:          &pages,
		Owned:              true,
		Status:             "tbr",
		Rating:             &rating,
	})
	if err != nil {
		t.Fatalf("create dune: %v", err)
	}
	if _, err := store.CreateWork(ctx, user.ID, CreateWorkInput{
		Title:          "Dune Messiah",
		Authors:        []string{"Frank Herbert"},
		SeriesName:     "Dune Chronicles",
		SeriesPosition: &pos2,
		Owned:          true,
		Status:         "read",
	}); err != nil {
		t.Fatalf("create book 2: %v", err)
	}
	if _, err := store.CreateWork(ctx, user.ID, CreateWorkInput{
		Title:          "Dune Novella",
		Authors:        []string{"Frank Herbert"},
		SeriesName:     "Dune Chronicles",
		SeriesPosition: &pos25,
		Status:         "tbr",
	}); err != nil {
		t.Fatalf("create novella: %v", err)
	}
	if _, err := store.CreateWork(ctx, user.ID, CreateWorkInput{
		Title:          "God Emperor of Dune",
		Authors:        []string{"Frank Herbert"},
		SeriesName:     "Dune Chronicles",
		SeriesPosition: &pos4,
		Status:         "tbr",
	}); err != nil {
		t.Fatalf("create book 4: %v", err)
	}

	// Simulate scanning a DIFFERENT paperback ISBN in a bookstore that resolves to the same Open Library work key.
	res := fakeResolver{
		byISBN: map[string]*CandidateBook{
			"9780441013593": {
				Title:              "Dune",
				Authors:            []string{"Frank Herbert"},
				OpenLibraryWorkKey: "/works/OL893415W",
				ISBN13:             "9780441013593",
			},
		},
	}
	chk, err := store.CheckBook(ctx, user.ID, "978-0-441-01359-3", res)
	if err != nil {
		t.Fatalf("check book: %v", err)
	}
	if chk.Verdict != "owned_unread" || chk.Work == nil || chk.Work.ID != w1.ID {
		t.Fatalf("expected owned_unread match for Dune, got %+v", chk)
	}
	if chk.Headline != "Owned (print) · Unread (on your TBR)" || strings.Contains(chk.Headline, " · ·") {
		t.Fatalf("unexpected headline %q", chk.Headline)
	}
	if len(chk.Work.Copies) != 1 || chk.Work.Copies[0].Format != "hardcover" || chk.Work.Copies[0].Quantity != 1 {
		t.Fatalf("unexpected copies: %+v", chk.Work.Copies)
	}
	if chk.MatchedBy != "work_openlibrary_work_key" {
		t.Fatalf("expected work_openlibrary_work_key match, got %q", chk.MatchedBy)
	}

	// Series gap check: 1, 2, 2.5, 4 -> missing integer position 3.
	seriesList, err := store.ListSeries(ctx, user.ID)
	if err != nil || len(seriesList) != 1 {
		t.Fatalf("expected 1 series, got %+v err=%v", seriesList, err)
	}
	if !reflect.DeepEqual(seriesList[0].MissingPositions, []int{3}) {
		t.Fatalf("expected missing [3], got %+v", seriesList[0].MissingPositions)
	}

	// Log a read run and check stats.
	if _, err := store.AddReadRun(ctx, user.ID, w1.ID, ReadRunInput{
		Format:     "hardcover",
		Status:     "finished",
		StartedAt:  "2026-05-01",
		FinishedAt: "2026-05-20",
		PagesRead:  &pages,
	}); err != nil {
		t.Fatalf("add read run: %v", err)
	}
	stats, err := store.Stats(ctx, user.ID, "2026")
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if stats.Summary.ReadThisYear != 1 || stats.Summary.PagesThisYear != 658 {
		t.Fatalf("unexpected yearly stats: %+v", stats.Summary)
	}
	if stats.BooksByMonth[4].Books != 1 || stats.BooksByMonth[4].Pages != 658 {
		t.Fatalf("expected May 2026 bucket populated, got %+v", stats.BooksByMonth[4])
	}

	// Manual override lock prevents enrichment overwrite.
	newDesc := "My custom synopsis"
	if _, err := store.UpdateWork(ctx, user.ID, w1.ID, UpdateWorkInput{Description: &newDesc}); err != nil {
		t.Fatalf("update work: %v", err)
	}
	if committed, err := store.ApplyEnrichment(ctx, queuedSnapshot(t, store, w1.ID), &CandidateBook{Description: "Upstream synopsis"}, "", ""); !committed || err != nil {
		t.Fatalf("apply enrichment: %v", err)
	}
	after, err := store.GetWork(ctx, user.ID, w1.ID)
	if err != nil || after.Description != "My custom synopsis" {
		t.Fatalf("manual override was clobbered: got %q (err=%v)", after.Description, err)
	}
}

func TestDeleteWorkGuardsOtherUsersHistory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ctx := context.Background()
	as := auth.NewStore(conn)
	alice, err := as.SetupAdmin(ctx, "alice@example.test", "Alice", "password123")
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	bob, err := as.CreateUser(ctx, "bob@example.test", "Bob", "password123", "member")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	store := NewStore(conn, filepath.Join(dir, "covers"))
	mk := func(title string) string {
		t.Helper()
		w, err := store.CreateWork(ctx, alice.ID, CreateWorkInput{Title: title, Authors: []string{"A"}, Owned: true})
		if err != nil {
			t.Fatalf("create %s: %v", title, err)
		}
		return w.ID
	}
	count := func(id string) int {
		t.Helper()
		var n int
		if err := conn.QueryRowContext(ctx, `SELECT COUNT(1) FROM works WHERE id = ?`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// Sole user deletes.
	solo := mk("Solo")
	if err := store.DeleteWork(ctx, alice.ID, solo); err != nil || count(solo) != 0 {
		t.Fatalf("sole delete err=%v count=%d", err, count(solo))
	}

	// Stateless placeholder row for another user does not block.
	ph := mk("Placeholder")
	if _, err := conn.ExecContext(ctx, `INSERT INTO user_books (user_id, work_id, updated_at) VALUES (?, ?, 0)`, bob.ID, ph); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteWork(ctx, alice.ID, ph); err != nil || count(ph) != 0 {
		t.Fatalf("placeholder delete err=%v count=%d", err, count(ph))
	}

	// Other user's personal state blocks; data intact.
	st := mk("Stateful")
	status := "read"
	if _, err := store.UpsertUserState(ctx, bob.ID, st, UserStateInput{Status: &status}); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteWork(ctx, alice.ID, st); !errors.Is(err, ErrConflict) || count(st) != 1 {
		t.Fatalf("state delete err=%v count=%d", err, count(st))
	}

	// Other user's read run alone blocks.
	rr := mk("RunOnly")
	if _, err := conn.ExecContext(ctx, `INSERT INTO read_runs (id, user_id, work_id, status, created_at) VALUES ('rr1', ?, ?, 'finished', 0)`, bob.ID, rr); err != nil {
		t.Fatalf("insert run: %v", err)
	}
	if err := store.DeleteWork(ctx, alice.ID, rr); !errors.Is(err, ErrConflict) || count(rr) != 1 {
		t.Fatalf("run delete err=%v count=%d", err, count(rr))
	}

	// Other user's private_notes, review, rating, moods, or pace alone (status='none', no tags/runs/queue) each block and stay intact.
	note := "Keep this private note"
	review := "Keep this review"
	rating := 4.5
	moods := []string{"adventurous", "hopeful"}
	pace := "fast"
	for _, tc := range []struct {
		name   string
		input  UserStateInput
		notes  string
		review string
		rating *float64
		moods  []string
		pace   string
	}{
		{name: "NotesOnly", input: UserStateInput{PrivateNotes: &note}, notes: note},
		{name: "ReviewOnly", input: UserStateInput{Review: &review}, review: review},
		{name: "RatingOnly", input: UserStateInput{Rating: &rating}, rating: &rating},
		{name: "MoodsOnly", input: UserStateInput{Moods: moods}, moods: moods},
		{name: "PaceOnly", input: UserStateInput{Pace: &pace}, pace: pace},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := mk(tc.name)
			if _, err := store.UpsertUserState(ctx, bob.ID, id, tc.input); err != nil {
				t.Fatalf("upsert state: %v", err)
			}
			if err := store.DeleteWork(ctx, alice.ID, id); !errors.Is(err, ErrConflict) || count(id) != 1 {
				t.Fatalf("%s delete err=%v count=%d", tc.name, err, count(id))
			}
			got, err := store.GetWork(ctx, bob.ID, id)
			if err != nil {
				t.Fatalf("%s get work: %v", tc.name, err)
			}
			if got.UserBook.Status != "none" || got.UserBook.PrivateNotes != tc.notes || got.UserBook.Review != tc.review || len(got.UserBook.Tags) != 0 || !slices.Equal(got.UserBook.Moods, tc.moods) || got.UserBook.Pace != tc.pace {
				t.Fatalf("%s state altered: user_book=%+v", tc.name, got.UserBook)
			}
			if (got.UserBook.Rating == nil) != (tc.rating == nil) || (tc.rating != nil && *got.UserBook.Rating != *tc.rating) {
				t.Fatalf("%s rating altered: got=%v want=%v", tc.name, got.UserBook.Rating, tc.rating)
			}
		})
	}
}

func TestGetSeriesDecodesNullableEntries(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	authStore := auth.NewStore(conn)
	user, err := authStore.SetupAdmin(context.Background(), "series@example.test", "Series", "password123")
	if err != nil {
		t.Fatalf("setup admin: %v", err)
	}
	store := NewStore(conn, filepath.Join(dir, "covers"))
	ctx := context.Background()

	year := 1999
	hardcover := 42
	pos1 := 1.0
	pos25 := 2.5
	alpha, err := store.CreateWork(ctx, user.ID, CreateWorkInput{
		Title: "Alpha", Authors: []string{"A"}, SeriesName: "Saga", SeriesPosition: &pos1,
		FirstPublishedYear: &year, HardcoverBookID: &hardcover, Owned: true,
	})
	if err != nil {
		t.Fatalf("create alpha: %v", err)
	}
	beta, err := store.CreateWork(ctx, user.ID, CreateWorkInput{
		Title: "Beta", Authors: []string{"B"}, SeriesName: "Saga", SeriesPosition: &pos25, Owned: true,
	})
	if err != nil {
		t.Fatalf("create beta: %v", err)
	}
	gamma, err := store.CreateWork(ctx, user.ID, CreateWorkInput{
		Title: "Gamma", Authors: []string{"C"}, SeriesName: "Saga", Owned: true,
	})
	if err != nil {
		t.Fatalf("create gamma: %v", err)
	}

	// Alpha: cover present, derived label (stored label cleared). Beta: explicit label overrides derived.
	if _, err := store.db.ExecContext(ctx, `UPDATE works SET cover_path = 'alpha.jpg' WHERE id = ?`, alpha.ID); err != nil {
		t.Fatalf("set cover: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE work_series SET position_label = '' WHERE work_id = ?`, alpha.ID); err != nil {
		t.Fatalf("clear alpha label: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE work_series SET position_label = 'Part 2.5' WHERE work_id = ?`, beta.ID); err != nil {
		t.Fatalf("set beta label: %v", err)
	}

	sd, err := store.GetSeries(ctx, user.ID, alpha.Series[0].ID)
	if err != nil {
		t.Fatalf("get series: %v", err)
	}
	if len(sd.Entries) != 3 {
		t.Fatalf("expected 3 entries, got %+v", sd.Entries)
	}
	a, b, c := sd.Entries[0], sd.Entries[1], sd.Entries[2]
	if a.Work.ID != alpha.ID || b.Work.ID != beta.ID || c.Work.ID != gamma.ID {
		t.Fatalf("unexpected entry order: %s %s %s", a.Work.ID, b.Work.ID, c.Work.ID)
	}

	if a.Work.FirstPublishedYear == nil || *a.Work.FirstPublishedYear != 1999 ||
		a.Work.HardcoverBookID == nil || *a.Work.HardcoverBookID != 42 ||
		!a.Work.HasCover || a.Position == nil || *a.Position != 1 || a.PositionLabel != "1" {
		t.Fatalf("unexpected alpha entry: %+v", a)
	}
	if b.Work.FirstPublishedYear != nil || b.Work.HardcoverBookID != nil || b.Work.HasCover ||
		b.Position == nil || *b.Position != 2.5 || b.PositionLabel != "Part 2.5" {
		t.Fatalf("unexpected beta entry: %+v", b)
	}
	if c.Position != nil || c.PositionLabel != "" || c.Work.FirstPublishedYear != nil || c.Work.HasCover {
		t.Fatalf("unexpected gamma entry: %+v", c)
	}

	if _, err := store.GetSeries(ctx, user.ID, "missing-series"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing series, got %v", err)
	}
}

func TestEnsureHouseholdCopies(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ctx := context.Background()
	as := auth.NewStore(conn)
	alice, err := as.SetupAdmin(ctx, "alice@example.test", "Alice", "password123")
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(conn, filepath.Join(dir, "covers"))

	if c, added, err := store.EnsureHouseholdCopies(ctx, alice.ID, "missing-work", 1, CopyInput{Format: "hardcover"}); !errors.Is(err, ErrNotFound) || added || c != nil {
		t.Fatalf("missing work = copy:%+v added:%v err:%v, want ErrNotFound", c, added, err)
	}

	work, err := store.CreateWork(ctx, alice.ID, CreateWorkInput{
		Title: "Dune", Authors: []string{"Frank Herbert"}, ISBN: "9780441172719", Format: "hardcover",
	})
	if err != nil {
		t.Fatal(err)
	}
	if c, added, err := store.EnsureHouseholdCopies(ctx, alice.ID, work.ID, 0, CopyInput{Format: "hardcover"}); err != nil || added || c != nil {
		t.Fatalf("zero min = copy:%+v added:%v err:%v", c, added, err)
	}
	edID := work.Editions[0].ID
	c1, added, err := store.EnsureHouseholdCopies(ctx, alice.ID, work.ID, 3, CopyInput{
		EditionID: edID, Format: "hardcover", Source: "goodreads", AcquiredAt: "2024-01-02",
	})
	if err != nil || !added || c1 == nil || c1.Quantity != 3 || c1.EditionID != edID || c1.Format != "hardcover" || c1.Source != "goodreads" {
		t.Fatalf("top up to 3 = copy:%+v added:%v err:%v", c1, added, err)
	}
	for _, minQty := range []int{2, 3} {
		if c, added, err := store.EnsureHouseholdCopies(ctx, alice.ID, work.ID, minQty, CopyInput{Format: "paperback"}); err != nil || added || c != nil {
			t.Fatalf("min=%d when have=3 = copy:%+v added:%v err:%v", minQty, c, added, err)
		}
	}
	c2, added, err := store.EnsureHouseholdCopies(ctx, alice.ID, work.ID, 5, CopyInput{Format: "paperback", Source: "storygraph"})
	if err != nil || !added || c2 == nil || c2.Quantity != 2 || c2.Format != "paperback" {
		t.Fatalf("top up to 5 = copy:%+v added:%v err:%v", c2, added, err)
	}
	detail, err := store.GetWork(ctx, alice.ID, work.ID)
	if err != nil || len(detail.Copies) != 2 || detail.Copies[0].ID != c1.ID || detail.Copies[0].Quantity != 3 || detail.Copies[1].Quantity != 2 {
		t.Fatalf("copies = %+v, err=%v", detail.Copies, err)
	}
}

func TestEnsureHouseholdCopiesConcurrent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		hasManual bool
		minQty    int
		wantAdded int
		wantRows  int
	}{
		{name: "no_existing", hasManual: false, minQty: 3, wantAdded: 3, wantRows: 1},
		{name: "with_manual", hasManual: true, minQty: 3, wantAdded: 2, wantRows: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			ctx := context.Background()
			as := auth.NewStore(conn)
			alice, err := as.SetupAdmin(ctx, "alice@example.test", "Alice", "password123")
			if err != nil {
				t.Fatal(err)
			}
			bob, err := as.CreateUser(ctx, "bob@example.test", "Bob", "password123", "member")
			if err != nil {
				t.Fatal(err)
			}
			store := NewStore(conn, filepath.Join(dir, "covers"))
			work, err := store.CreateWork(ctx, alice.ID, CreateWorkInput{
				Title: "Dune", Authors: []string{"Frank Herbert"}, Owned: tc.hasManual, Format: "paperback",
			})
			if err != nil {
				t.Fatal(err)
			}

			const workers = 8
			start := make(chan struct{})
			type result struct {
				copy  *Copy
				added bool
				err   error
			}
			results := make([]result, workers)
			var wg sync.WaitGroup
			for i := range workers {
				uid := alice.ID
				if i%2 == 1 {
					uid = bob.ID
				}
				wg.Add(1)
				go func(idx int, userID string) {
					defer wg.Done()
					<-start
					c, added, err := store.EnsureHouseholdCopies(ctx, userID, work.ID, tc.minQty, CopyInput{
						Format: "hardcover", Source: "goodreads",
					})
					results[idx] = result{copy: c, added: added, err: err}
				}(i, uid)
			}
			close(start)
			wg.Wait()

			addedCount := 0
			for i, r := range results {
				if r.err != nil {
					t.Fatalf("worker %d err=%v", i, r.err)
				}
				if r.added {
					addedCount++
					if r.copy == nil || r.copy.Quantity != tc.wantAdded {
						t.Fatalf("worker %d added copy=%+v, want quantity=%d", i, r.copy, tc.wantAdded)
					}
				}
			}
			if addedCount != 1 {
				t.Fatalf("addedCount=%d, want 1", addedCount)
			}
			detail, err := store.GetWork(ctx, alice.ID, work.ID)
			if err != nil {
				t.Fatal(err)
			}
			total := 0
			for _, c := range detail.Copies {
				total += c.Quantity
			}
			if len(detail.Copies) != tc.wantRows || total != tc.minQty {
				t.Fatalf("copies=%+v total=%d, want rows=%d total=%d", detail.Copies, total, tc.wantRows, tc.minQty)
			}
			if tc.hasManual && (detail.Copies[0].Source != "manual" || detail.Copies[0].Quantity != 1 || detail.Copies[0].Format != "paperback") {
				t.Fatalf("manual copy modified: %+v", detail.Copies[0])
			}
		})
	}
}

func TestCopyEditionMustBelongToWork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user := catalogFixture(t)

	workA, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Work A", ISBN: "9780441172719"})
	if err != nil {
		t.Fatal(err)
	}
	workB, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Work B", ISBN: "9780441013593"})
	if err != nil {
		t.Fatal(err)
	}
	edA := workA.Editions[0].ID
	edB := workB.Editions[0].ID

	countCopies := func() int {
		t.Helper()
		var n int
		if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM copies`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	for _, badEd := range []string{edB, "unknown-edition"} {
		if c, err := store.AddCopy(ctx, user, workA.ID, CopyInput{EditionID: badEd, Format: "paperback"}); !errors.Is(err, ErrInvalidInput) || c != nil {
			t.Fatalf("AddCopy(%q) = (%+v, %v), want ErrInvalidInput", badEd, c, err)
		}
		if c, added, err := store.EnsureHouseholdCopies(ctx, user, workA.ID, 1, CopyInput{EditionID: badEd, Format: "paperback"}); !errors.Is(err, ErrInvalidInput) || added || c != nil {
			t.Fatalf("EnsureHouseholdCopies(%q) = (%+v, %v, %v), want ErrInvalidInput", badEd, c, added, err)
		}
	}
	if n := countCopies(); n != 0 {
		t.Fatalf("copies count after rejected inserts = %d, want 0", n)
	}

	c1, err := store.AddCopy(ctx, user, workA.ID, CopyInput{EditionID: edA, Format: "hardcover"})
	if err != nil || c1.EditionID != edA {
		t.Fatalf("AddCopy matching edition = (%+v, %v)", c1, err)
	}
	c2, added, err := store.EnsureHouseholdCopies(ctx, user, workA.ID, 2, CopyInput{EditionID: edA, Format: "paperback"})
	if err != nil || !added || c2 == nil || c2.EditionID != edA || c2.Quantity != 1 {
		t.Fatalf("EnsureHouseholdCopies matching edition = (%+v, %v, %v)", c2, added, err)
	}
	if n := countCopies(); n != 2 {
		t.Fatalf("copies count after valid inserts = %d, want 2", n)
	}
}
