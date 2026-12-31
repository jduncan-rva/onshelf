package library

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
)

func audiobookFixture(t *testing.T) (*Store, string, string) {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	users := auth.NewStore(conn)
	a, err := users.SetupAdmin(context.Background(), "a@example.test", "A", "password123")
	if err != nil {
		t.Fatal(err)
	}
	b, err := users.CreateUser(context.Background(), "b@example.test", "B", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	return NewStore(conn, filepath.Join(dir, "covers")), a.ID, b.ID
}

func TestAudiobookMatchingAndSnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, a, b := audiobookFixture(t)
	create := func(in CreateWorkInput) *WorkDetail {
		t.Helper()
		w, err := s.CreateWork(ctx, a, in)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	get := func(userID, workID string) *WorkDetail {
		t.Helper()
		w, err := s.GetWork(ctx, userID, workID)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	upsert := func(userID string, in AudiobookRunInput) {
		t.Helper()
		if err := s.UpsertAudiobookRun(ctx, userID, in); err != nil {
			t.Fatal(err)
		}
	}
	rating := 4.5
	isbn := create(CreateWorkInput{Title: "ISBN book", ISBN: "9780441172719", Owned: true, Rating: &rating, Tags: []string{"favorite"}})
	asin := create(CreateWorkInput{Title: "ASIN book", ASIN: "B123"})
	title := create(CreateWorkInput{Title: "The Title!", Authors: []string{"A. Writer"}})
	notes, review := "private", "good"
	reflection := MergeReflection(review, notes)
	if _, err := s.UpsertUserState(ctx, a, isbn.ID, UserStateInput{Reflection: &reflection}); err != nil {
		t.Fatal(err)
	}
	manual, err := s.AddReadRun(ctx, a, isbn.ID, ReadRunInput{Status: "finished", Format: "paperback", FinishedAt: "2025-01-01"})
	if err != nil {
		t.Fatal(err)
	}
	in := AudiobookRunInput{Title: "Title", Author: "a writer", ISBN: "0-441-17271-7", ASIN: " b123 ", SourceKey: "item", Status: "reading", StartedAt: "2026-01-01T12:00:00Z"}
	upsert(a, in)
	before := get(a, isbn.ID)
	if before.UserStatus != "read" || len(before.ReadRuns) != 2 {
		t.Fatalf("ISBN match or read preservation failed: %+v", before)
	}
	var imported ReadRun
	for _, r := range before.ReadRuns {
		if r.Source == "audiobookshelf" {
			imported = r
		}
	}
	if imported.ID == "" || imported.EditionID != isbn.Editions[0].ID || imported.Status != "reading" {
		t.Fatalf("ISBN must win: %+v", imported)
	}
	upsert(a, in)
	duration := 7200
	in.Status, in.FinishedAt, in.DurationSeconds = "finished", "2026-01-02T12:00:00Z", &duration
	in.ISBN = "" // metadata change must not move an existing run
	upsert(a, in)
	after := get(a, isbn.ID)
	if len(after.ReadRuns) != 2 || !reflect.DeepEqual(before.Copies, after.Copies) {
		t.Fatalf("run/copy count changed: %+v", after)
	}
	for _, r := range after.ReadRuns {
		if r.ID == manual.ID {
			if !reflect.DeepEqual(*manual, r) {
				t.Fatalf("manual run mutated: %+v", r)
			}
		} else if r.ID != imported.ID || r.Status != "finished" || r.Format != "audiobook" || r.StartedAt != in.StartedAt || r.FinishedAt != in.FinishedAt || r.DurationSeconds == nil || *r.DurationSeconds != duration {
			t.Fatalf("snapshot not updated: %+v", r)
		}
	}
	if after.UserBook.Reflection != reflection || after.UserBook.Rating == nil || *after.UserBook.Rating != rating || !reflect.DeepEqual(after.Tags, []string{"favorite"}) {
		t.Fatalf("private state changed: %+v", after.UserBook)
	}
	in.SourceKey, in.Status, in.FinishedAt = "asin", "reading", ""
	upsert(a, in)
	if w := get(a, asin.ID); len(w.ReadRuns) != 1 || w.UserStatus != "reading" || w.ReadRuns[0].EditionID != asin.Editions[0].ID {
		t.Fatalf("ASIN match failed: %+v", w)
	}
	in.SourceKey, in.ASIN = "title", ""
	upsert(a, in)
	if w := get(a, title.ID); len(w.ReadRuns) != 1 || w.UserStatus != "reading" {
		t.Fatalf("title match failed: %+v", w)
	}
	in.SourceKey, in.ISBN = "item", "9780441172719"
	upsert(b, in)
	if w := get(b, isbn.ID); len(w.ReadRuns) != 1 || w.ReadRuns[0].ID == imported.ID || w.UserStatus != "reading" || w.UserBook.Reflection != "" || w.UserBook.Rating != nil {
		t.Fatalf("user isolation failed: %+v", w)
	}
	if w := get(a, isbn.ID); w.UserStatus != "read" || len(w.ReadRuns) != 2 {
		t.Fatalf("other user's sync changed reader state: %+v", w)
	}
	in.Status = "finished"
	upsert(b, in)
	if w := get(b, isbn.ID); w.UserStatus != "read" || len(w.ReadRuns) != 1 {
		t.Fatalf("reading to finished did not mark reader read: %+v", w)
	}

	fresh := AudiobookRunInput{Title: "Unmatched Journey", Author: "New Author", SourceKey: "new", Status: "reading"}
	upsert(a, fresh)
	upsert(a, fresh)
	results, count, err := s.ListWorks(ctx, a, ListFilter{Query: "Unmatched Journey"})
	if err != nil || count != 1 || len(results) != 1 {
		t.Fatalf("new work not searchable or duplicated: %+v, %d, %v", results, count, err)
	}
	w := get(a, results[0].ID)
	if len(w.ReadRuns) != 1 || len(w.Copies) != 0 || w.UserStatus != "reading" || len(w.Authors) != 1 || w.Authors[0].Name != fresh.Author {
		t.Fatalf("new work not populated: %+v", w)
	}

}

func TestAudiobookCompetingCreates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, a, _ := audiobookFixture(t)
	in := AudiobookRunInput{Title: "Unmatched Adventure", Author: "Book Writer", ASIN: "B567", SourceKey: "item", Status: "reading"}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if err := s.UpsertAudiobookRun(ctx, a, in); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		// Same ASIN, different title; manual creation must share transactional matching.
		if _, err := s.CreateWork(ctx, a, CreateWorkInput{Title: "Unmatched Adventure (audio)", ASIN: "b567", Authors: []string{"Book Writer"}}); err != nil {
			t.Error(err)
		}
	}()
	close(start)
	wg.Wait()
	works, count, err := s.ListWorks(ctx, a, ListFilter{Query: "Unmatched"})
	if err != nil || count != 1 || len(works) != 1 {
		t.Fatalf("search: count=%d results=%+v err=%v", count, works, err)
	}
	w, err := s.GetWork(ctx, a, works[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(w.ReadRuns) != 1 || len(w.Editions) != 1 || len(w.Copies) != 0 || w.ReadRuns[0].EditionID != w.Editions[0].ID || w.UserStatus != "reading" {
		t.Fatalf("competing creation duplicated or corrupted data: %+v", w)
	}
	all, total, err := s.ListWorks(ctx, a, ListFilter{})
	if err != nil || total != 1 || len(all) != 1 {
		t.Fatalf("duplicate catalog works: %d, %v", total, err)
	}
}

func TestAudiobookSnapshotDoesNotRebuildCatalog(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, user, _ := audiobookFixture(t)
	in := AudiobookRunInput{Title: "Snapshot", SourceKey: "snapshot", Status: "reading"}
	if err := s.UpsertAudiobookRun(ctx, user, in); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `DROP TABLE works_fts`); err != nil {
		t.Fatal(err)
	}
	in.Status = "finished"
	if err := s.UpsertAudiobookRun(ctx, user, in); err != nil {
		t.Fatalf("update snapshot: %v", err)
	}
	var status string
	if err := s.db.QueryRowContext(ctx, `SELECT status FROM read_runs WHERE source_key = ?`, in.SourceKey).Scan(&status); err != nil || status != "finished" {
		t.Fatalf("status=%q err=%v", status, err)
	}
}

func TestCatalogIndexFailureRollsBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, user, _ := audiobookFixture(t)
	if _, err := s.db.ExecContext(ctx, `DROP TABLE works_fts`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateWork(ctx, user, CreateWorkInput{Title: "Must rollback"}); err == nil {
		t.Fatal("expected index failure")
	}
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM works WHERE title = ?`, "Must rollback").Scan(&count); err != nil || count != 0 {
		t.Fatalf("works=%d err=%v", count, err)
	}
}

func TestAudiobookRunSnapshotsAndProgressUpdate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)

	durDone := 3600
	if err := s.UpsertAudiobookRun(ctx, alice, AudiobookRunInput{
		Title: "Reading Book", Author: "A. One", SourceKey: "k_reading",
		Status: "reading", StartedAt: "2026-01-01T00:00:00Z",
	}); err != nil {
		t.Fatalf("upsert reading: %v", err)
	}
	if err := s.UpsertAudiobookRun(ctx, alice, AudiobookRunInput{
		Title: "Finished Book", Author: "A. Two", SourceKey: "k_finished",
		Status: "finished", StartedAt: "2026-01-02T00:00:00Z", FinishedAt: "2026-01-03T00:00:00Z",
		DurationSeconds: &durDone,
	}); err != nil {
		t.Fatalf("upsert finished: %v", err)
	}
	if err := s.UpsertAudiobookRun(ctx, bob, AudiobookRunInput{
		Title: "Bob Book", Author: "B. Author", SourceKey: "k_bob",
		Status: "reading", StartedAt: "2026-01-04T00:00:00Z",
	}); err != nil {
		t.Fatalf("upsert bob: %v", err)
	}
	manualWork, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Manual Book"})
	if err != nil {
		t.Fatalf("create manual work: %v", err)
	}
	if _, err := s.AddReadRun(ctx, alice, manualWork.ID, ReadRunInput{Status: "finished", Format: "paperback"}); err != nil {
		t.Fatalf("add manual run: %v", err)
	}

	snaps, err := s.ListAudiobookRunSnapshots(ctx, alice)
	if err != nil {
		t.Fatalf("list snapshots: %v", err)
	}
	wantSnaps := map[string]AudiobookRunSnapshot{
		"k_reading":  {Status: "reading", StartedAt: "2026-01-01T00:00:00Z"},
		"k_finished": {Status: "finished", StartedAt: "2026-01-02T00:00:00Z", FinishedAt: "2026-01-03T00:00:00Z", DurationSeconds: &durDone},
	}
	if !reflect.DeepEqual(snaps, wantSnaps) {
		t.Fatalf("snapshots = %+v, want %+v", snaps, wantSnaps)
	}

	assertUpdateAudiobookProgress(t, s, alice)
	assertUpdateAudiobookProgressErrorsAndFallback(t, s, alice)
}

func assertUpdateAudiobookProgress(t *testing.T, s *Store, alice string) {
	t.Helper()
	ctx := context.Background()
	workID, origRunID := mustFindSingleRunWork(t, s, alice, "Reading Book")

	// Re-queue work in Up Next; same-status progress update must not evict it.
	if err := s.AddToUpNext(ctx, alice, workID, nil); err != nil {
		t.Fatalf("add up next: %v", err)
	}
	editionBefore := runEditionID(t, s, origRunID)
	durUpdated := 4200
	ok, err := s.UpdateAudiobookRunProgress(ctx, alice, AudiobookRunInput{
		SourceKey:       "k_reading",
		Status:          "reading",
		StartedAt:       "2026-01-01T00:00:00Z",
		DurationSeconds: &durUpdated,
	})
	if err != nil || !ok {
		t.Fatalf("same-status update: ok=%v err=%v", ok, err)
	}
	if got := runEditionID(t, s, origRunID); got != editionBefore {
		t.Fatalf("progress update changed run edition_id: %v -> %v", editionBefore, got)
	}
	assertUpNextIDs(t, s, alice, workID)

	// Transition reading -> finished without Title: updates run in place, marks work read, evicts Up Next.
	ok, err = s.UpdateAudiobookRunProgress(ctx, alice, AudiobookRunInput{
		SourceKey:       "k_reading",
		Status:          "finished",
		StartedAt:       "2026-01-01T00:00:00Z",
		FinishedAt:      "2026-01-05T00:00:00Z",
		DurationSeconds: &durUpdated,
	})
	if err != nil || !ok {
		t.Fatalf("finished transition: ok=%v err=%v", ok, err)
	}
	assertUpNextIDs(t, s, alice)
	assertFinishedRunInPlace(t, s, alice, workID, origRunID, "2026-01-05T00:00:00Z", durUpdated)
}

func runEditionID(t *testing.T, s *Store, runID string) sql.NullString {
	t.Helper()
	var edition sql.NullString
	if err := s.db.QueryRowContext(context.Background(), `SELECT edition_id FROM read_runs WHERE id = ?`, runID).Scan(&edition); err != nil {
		t.Fatalf("read run edition: %v", err)
	}
	return edition
}

func mustFindSingleRunWork(t *testing.T, s *Store, userID, query string) (string, string) {
	t.Helper()
	ctx := context.Background()
	works, _, err := s.ListWorks(ctx, userID, ListFilter{Query: query})
	if err != nil || len(works) != 1 {
		t.Fatalf("find %q: %+v (%v)", query, works, err)
	}
	before, err := s.GetWork(ctx, userID, works[0].ID)
	if err != nil || len(before.ReadRuns) != 1 {
		t.Fatalf("get %q: %+v (%v)", query, before, err)
	}
	return works[0].ID, before.ReadRuns[0].ID
}

func assertUpNextIDs(t *testing.T, s *Store, userID string, wantIDs ...string) {
	t.Helper()
	q, _, err := s.GetUpNext(context.Background(), userID)
	if err != nil || len(q) != len(wantIDs) {
		t.Fatalf("up next = %+v (err=%v), want %v", q, err, wantIDs)
	}
	for i, want := range wantIDs {
		if q[i].ID != want {
			t.Fatalf("up next[%d] = %s, want %s", i, q[i].ID, want)
		}
	}
}

func assertFinishedRunInPlace(t *testing.T, s *Store, userID, workID, origRunID, wantFinished string, wantDur int) {
	t.Helper()
	after, err := s.GetWork(context.Background(), userID, workID)
	if err != nil || after.UserStatus != "read" || len(after.ReadRuns) != 1 {
		t.Fatalf("after update work: %+v (%v)", after, err)
	}
	r := after.ReadRuns[0]
	if r.ID != origRunID || r.Status != "finished" || r.FinishedAt != wantFinished || r.DurationSeconds == nil || *r.DurationSeconds != wantDur {
		t.Fatalf("unexpected updated run: %+v", r)
	}
}

func assertUpdateAudiobookProgressErrorsAndFallback(t *testing.T, s *Store, alice string) {
	t.Helper()
	ctx := context.Background()
	for _, key := range []string{"missing_key", "k_bob"} {
		ok, err := s.UpdateAudiobookRunProgress(ctx, alice, AudiobookRunInput{SourceKey: key, Status: "reading"})
		if err != nil || ok {
			t.Fatalf("UpdateAudiobookRunProgress(%q) = (%v, %v), want (false, nil)", key, ok, err)
		}
	}
	if _, err := s.UpdateAudiobookRunProgress(ctx, alice, AudiobookRunInput{SourceKey: "", Status: "reading"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("empty source key err = %v, want ErrInvalidInput", err)
	}
	if _, err := s.UpdateAudiobookRunProgress(ctx, alice, AudiobookRunInput{SourceKey: "k_reading", Status: "dnf"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid status err = %v, want ErrInvalidInput", err)
	}
}

func TestAudiobookProgressTransitionRollsBackOnQueueFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	transitions := map[string]func(s *Store, alice string, in AudiobookRunInput) error{
		"update": func(s *Store, alice string, in AudiobookRunInput) error {
			_, err := s.UpdateAudiobookRunProgress(ctx, alice, in)
			return err
		},
		"upsert": func(s *Store, alice string, in AudiobookRunInput) error {
			return s.UpsertAudiobookRun(ctx, alice, in)
		},
	}
	for name, transition := range transitions {
		t.Run(name, func(t *testing.T) {
			s, alice, _ := audiobookFixture(t)
			key := "k_" + name
			const title = "Transition Book"
			if err := s.UpsertAudiobookRun(ctx, alice, AudiobookRunInput{
				Title: title, Author: "T. Writer", SourceKey: key, Status: "reading", StartedAt: "2026-02-01T00:00:00Z",
			}); err != nil {
				t.Fatalf("seed reading run: %v", err)
			}
			workID, runID := mustFindSingleRunWork(t, s, alice, title)
			next, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Next Book"})
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{workID, next.ID} {
				if err := s.AddToUpNext(ctx, alice, id, nil); err != nil {
					t.Fatalf("add up next: %v", err)
				}
			}
			assertUpNextIDs(t, s, alice, workID, next.ID)

			// Fail the queue eviction that runs after the read_runs and user_books writes.
			if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER reject_queue_delete BEFORE DELETE ON user_up_next
				BEGIN SELECT RAISE(ABORT, 'queue write rejected'); END`); err != nil {
				t.Fatal(err)
			}
			finish := AudiobookRunInput{
				Title: title, Author: "T. Writer", SourceKey: key, Status: "finished",
				StartedAt: "2026-02-01T00:00:00Z", FinishedAt: "2026-02-03T00:00:00Z",
			}
			if err := transition(s, alice, finish); err == nil {
				t.Fatal("expected transition to fail on queue write")
			}
			snaps, err := s.ListAudiobookRunSnapshots(ctx, alice)
			if err != nil || !reflect.DeepEqual(snaps[key], AudiobookRunSnapshot{Status: "reading", StartedAt: "2026-02-01T00:00:00Z"}) {
				t.Fatalf("snapshot after failure = %+v (err=%v), want unchanged reading run", snaps[key], err)
			}
			w, err := s.GetWork(ctx, alice, workID)
			if err != nil || w.UserStatus != "reading" || len(w.ReadRuns) != 1 || w.ReadRuns[0].ID != runID {
				t.Fatalf("work after failure: %+v (err=%v)", w, err)
			}
			assertUpNextIDs(t, s, alice, workID, next.ID)

			if _, err := s.db.ExecContext(ctx, `DROP TRIGGER reject_queue_delete`); err != nil {
				t.Fatal(err)
			}
			if err := transition(s, alice, finish); err != nil {
				t.Fatalf("retry transition: %v", err)
			}
			w, err = s.GetWork(ctx, alice, workID)
			if err != nil || w.UserStatus != "read" || len(w.ReadRuns) != 1 || w.ReadRuns[0].ID != runID || w.ReadRuns[0].Status != "finished" || w.ReadRuns[0].FinishedAt != finish.FinishedAt {
				t.Fatalf("work after retry: %+v (err=%v)", w, err)
			}
			assertUpNextIDs(t, s, alice, next.ID)
		})
	}
}

func explainAudiobookPlan(t *testing.T, s *Store, query string, args ...any) string {
	t.Helper()
	rows, err := s.db.QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatalf("explain %s: %v", query, err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(plan, "; ")
}

func TestAudiobookRunLookupUsesSourceKeyIndex(t *testing.T) {
	t.Parallel()
	s, user, _ := audiobookFixture(t)
	plan := explainAudiobookPlan(t, s, audiobookRunLookupSQL, user, "key")
	if !strings.Contains(plan, "USING INDEX idx_read_runs_source_key") {
		t.Fatalf("run lookup plan does not use idx_read_runs_source_key: %s", plan)
	}
}

func ptrFloat64(v float64) *float64 { return &v }

func assertSeriesRefs(t *testing.T, got []SeriesRef, want []struct {
	name  string
	pos   *float64
	label string
}) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("series = %+v, want %+v", got, want)
	}
	for i := range want {
		posMatch := (got[i].Position == nil && want[i].pos == nil) ||
			(got[i].Position != nil && want[i].pos != nil && *got[i].Position == *want[i].pos)
		if got[i].Name != want[i].name || !posMatch || got[i].PositionLabel != want[i].label {
			t.Fatalf("series[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func workUpdatedAt(t *testing.T, s *Store, workID string) int64 {
	t.Helper()
	var ts int64
	if err := s.db.QueryRowContext(context.Background(), `SELECT updated_at FROM works WHERE id = ?`, workID).Scan(&ts); err != nil {
		t.Fatalf("select updated_at(%s): %v", workID, err)
	}
	return ts
}

func TestAudiobookRunSeriesBackfillAndOverrides(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, _ := audiobookFixture(t)
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }

	multiSeries := []AudiobookSeriesInput{
		{Name: "Cosmere", Position: ptrFloat64(2.5)},
		{Name: "Stormlight", PositionLabel: "Prologue"},
		{Name: "Standalone Arc"},
		{Name: "Alpha", Position: ptrFloat64(1)},
		{Name: "alpha", PositionLabel: "Book 1"},
		{Name: "   "},
		{Name: "!!!"},
	}
	wantMulti := []struct {
		name  string
		pos   *float64
		label string
	}{
		{"Alpha", ptrFloat64(1), "Book 1"},
		{"Cosmere", ptrFloat64(2.5), "2.5"},
		{"Standalone Arc", nil, ""},
		{"Stormlight", nil, "Prologue"},
	}

	// 1. Existing run without series is backfilled on subsequent sync and indexed in FTS.
	if err := s.UpsertAudiobookRun(ctx, alice, AudiobookRunInput{
		Title: "Oathbringer", Author: "Brandon Sanderson", SourceKey: "sk_backfill", Status: "reading",
	}); err != nil {
		t.Fatal(err)
	}
	backfillID, _ := mustFindSingleRunWork(t, s, alice, "Oathbringer")
	initialTS := workUpdatedAt(t, s, backfillID)

	// Blank/punctuation-only series names do not bump updated_at.
	now = now.Add(time.Minute)
	if err := s.UpsertAudiobookRun(ctx, alice, AudiobookRunInput{
		Title: "Oathbringer", Author: "Brandon Sanderson", SourceKey: "sk_backfill", Status: "reading",
		Series: []AudiobookSeriesInput{{Name: "  "}, {Name: "---"}},
	}); err != nil {
		t.Fatal(err)
	}
	if got := workUpdatedAt(t, s, backfillID); got != initialTS {
		t.Fatalf("blank series updated_at = %d, want %d", got, initialTS)
	}

	now = now.Add(time.Minute)
	if err := s.UpsertAudiobookRun(ctx, alice, AudiobookRunInput{
		Title: "Oathbringer", Author: "Brandon Sanderson", SourceKey: "sk_backfill", Status: "reading",
		Series: multiSeries,
	}); err != nil {
		t.Fatal(err)
	}
	gotWork, err := s.GetWork(ctx, alice, backfillID)
	if err != nil {
		t.Fatal(err)
	}
	assertSeriesRefs(t, gotWork.Series, wantMulti)
	backfilledTS := workUpdatedAt(t, s, backfillID)
	if backfilledTS != now.UnixMilli() {
		t.Fatalf("backfilled updated_at = %d, want %d", backfilledTS, now.UnixMilli())
	}
	if found, total, err := s.ListWorks(ctx, alice, ListFilter{Query: "Cosmere"}); err != nil || total != 1 || found[0].ID != backfillID {
		t.Fatalf("FTS lookup by backfilled series failed: total=%d found=%+v err=%v", total, found, err)
	}

	// 2. Existing work with series, manually edited series, and manually cleared series are untouched.
	existingSeries, err := s.CreateWork(ctx, alice, CreateWorkInput{
		Title: "Has Series", Authors: []string{"A"}, ASIN: "B001", SeriesName: "Original", SeriesPosition: ptrFloat64(3),
	})
	if err != nil {
		t.Fatal(err)
	}
	editedSeries, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Edited Series", ASIN: "B002"})
	if err != nil {
		t.Fatal(err)
	}
	editName := "User Choice"
	if _, err := s.UpdateWork(ctx, alice, editedSeries.ID, UpdateWorkInput{SeriesName: &editName, SeriesPosition: ptrFloat64(9)}); err != nil {
		t.Fatal(err)
	}
	clearedSeries, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Cleared Series", ASIN: "B003"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateWork(ctx, alice, clearedSeries.ID, UpdateWorkInput{ClearSeries: true}); err != nil {
		t.Fatal(err)
	}
	matchedEmpty, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Matched Empty", ASIN: "B004"})
	if err != nil {
		t.Fatal(err)
	}
	tsExisting, tsEdited, tsCleared := workUpdatedAt(t, s, existingSeries.ID), workUpdatedAt(t, s, editedSeries.ID), workUpdatedAt(t, s, clearedSeries.ID)

	now = now.Add(time.Minute)
	overrideSeries := []AudiobookSeriesInput{{Name: "Should Not Apply", Position: ptrFloat64(1)}}
	for _, tc := range []AudiobookRunInput{
		{Title: "Has Series", ASIN: "B001", SourceKey: "sk_has", Status: "reading", Series: overrideSeries},
		{Title: "Edited Series", ASIN: "B002", SourceKey: "sk_edit", Status: "reading", Series: overrideSeries},
		{Title: "Cleared Series", ASIN: "B003", SourceKey: "sk_clear", Status: "reading", Series: overrideSeries},
		{Title: "Matched Empty", ASIN: "B004", SourceKey: "sk_match", Status: "reading", Series: multiSeries},
		{Title: "Brand New", Author: "New", SourceKey: "sk_new", Status: "reading", Series: multiSeries},
	} {
		if err := s.UpsertAudiobookRun(ctx, alice, tc); err != nil {
			t.Fatal(err)
		}
	}
	checkSeries := func(workID string, want []struct {
		name  string
		pos   *float64
		label string
	}) {
		w, err := s.GetWork(ctx, alice, workID)
		if err != nil {
			t.Fatal(err)
		}
		assertSeriesRefs(t, w.Series, want)
	}
	checkSeries(existingSeries.ID, []struct {
		name  string
		pos   *float64
		label string
	}{{"Original", ptrFloat64(3), "3"}})
	checkSeries(editedSeries.ID, []struct {
		name  string
		pos   *float64
		label string
	}{{"User Choice", ptrFloat64(9), "9"}})
	checkSeries(clearedSeries.ID, nil)
	checkSeries(matchedEmpty.ID, wantMulti)
	newID, _ := mustFindSingleRunWork(t, s, alice, "Brand New")
	checkSeries(newID, wantMulti)
	if workUpdatedAt(t, s, existingSeries.ID) != tsExisting || workUpdatedAt(t, s, editedSeries.ID) != tsEdited || workUpdatedAt(t, s, clearedSeries.ID) != tsCleared {
		t.Fatalf("protected works updated_at changed")
	}

	// 3. Repeat sync on already-backfilled/protected works does not rebuild works_fts or bump updated_at.
	if _, err := s.db.ExecContext(ctx, `DROP TABLE works_fts`); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if err := s.UpsertAudiobookRun(ctx, alice, AudiobookRunInput{
		Title: "Oathbringer", Author: "Brandon Sanderson", SourceKey: "sk_backfill", Status: "finished",
		Series: multiSeries,
	}); err != nil {
		t.Fatalf("repeat run with existing series should not rebuild FTS: %v", err)
	}
	if got := workUpdatedAt(t, s, backfillID); got != backfilledTS {
		t.Fatalf("repeat sync updated_at = %d, want %d", got, backfilledTS)
	}
}

func TestAudiobookDNFTransitionClearsDNFReason(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	str := func(v string) *string { return &v }
	rating := 3.5
	dnfStatus := "dnf"
	baseImp := func(reason *string) Impression {
		return Impression{
			Summary:   "Not clicking right now",
			Moods:     []string{"dark", "tense"},
			Pace:      str("slow"),
			Worked:    []string{"atmosphere"},
			Dragged:   []string{"pacing"},
			DNFReason: reason,
			Keep:      str("unhaul"),
		}
	}
	wantOverflow := &ImpressionOverflow{Moods: []string{"moody"}, Pace: str("uneven")}

	cases := []struct {
		name      string
		runStatus string
		wantState string
		apply     func(s *Store, userID string, in AudiobookRunInput) error
	}{
		{
			name:      "upsert_to_reading",
			runStatus: "reading",
			wantState: "reading",
			apply: func(s *Store, userID string, in AudiobookRunInput) error {
				return s.UpsertAudiobookRun(ctx, userID, in)
			},
		},
		{
			name:      "upsert_to_read",
			runStatus: "finished",
			wantState: "read",
			apply: func(s *Store, userID string, in AudiobookRunInput) error {
				return s.UpsertAudiobookRun(ctx, userID, in)
			},
		},
		{
			name:      "update_to_reading",
			runStatus: "reading",
			wantState: "reading",
			apply: func(s *Store, userID string, in AudiobookRunInput) error {
				ok, err := s.UpdateAudiobookRunProgress(ctx, userID, in)
				if err != nil {
					return err
				}
				if !ok {
					t.Fatalf("expected UpdateAudiobookRunProgress to match existing run")
				}
				return nil
			},
		},
		{
			name:      "update_to_read",
			runStatus: "finished",
			wantState: "read",
			apply: func(s *Store, userID string, in AudiobookRunInput) error {
				ok, err := s.UpdateAudiobookRunProgress(ctx, userID, in)
				if err != nil {
					return err
				}
				if !ok {
					t.Fatalf("expected UpdateAudiobookRunProgress to match existing run")
				}
				return nil
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, alice, bob := audiobookFixture(t)
			key := "k_" + tc.name
			const title = "DNF Audiobook"
			if err := s.UpsertAudiobookRun(ctx, alice, AudiobookRunInput{
				Title: title, Author: "D. Author", SourceKey: key, Status: "reading", StartedAt: "2026-03-01T00:00:00Z",
			}); err != nil {
				t.Fatalf("seed alice run: %v", err)
			}
			workID, _ := mustFindSingleRunWork(t, s, alice, title)

			aliceImp := baseImp(str("pacing"))
			if _, err := s.UpsertUserState(ctx, alice, workID, UserStateInput{
				Status:             &dnfStatus,
				Impression:         &aliceImp,
				ImpressionOverflow: wantOverflow,
			}); err != nil {
				t.Fatalf("set alice dnf state: %v", err)
			}
			if err := s.UpsertAudiobookRun(ctx, bob, AudiobookRunInput{
				Title: title, Author: "D. Author", SourceKey: key + "_bob", Status: "reading", StartedAt: "2026-03-01T00:00:00Z",
			}); err != nil {
				t.Fatalf("seed bob run: %v", err)
			}
			bobImp := baseImp(str("content"))
			if _, err := s.UpsertUserState(ctx, bob, workID, UserStateInput{
				Status:     &dnfStatus,
				Impression: &bobImp,
			}); err != nil {
				t.Fatalf("set bob dnf state: %v", err)
			}

			in := AudiobookRunInput{
				Title: title, Author: "D. Author", SourceKey: key,
				Status: tc.runStatus, StartedAt: "2026-03-01T00:00:00Z",
			}
			if tc.runStatus == "finished" {
				in.FinishedAt = "2026-03-05T00:00:00Z"
			}
			if err := tc.apply(s, alice, in); err != nil {
				t.Fatalf("apply audiobook transition: %v", err)
			}

			gotAlice, err := s.GetWork(ctx, alice, workID)
			if err != nil {
				t.Fatal(err)
			}
			wantAliceImp := baseImp(nil)
			if gotAlice.UserStatus != tc.wantState {
				t.Fatalf("alice status = %q, want %q", gotAlice.UserStatus, tc.wantState)
			}
			if gotAlice.UserBook.Impression == nil || !reflect.DeepEqual(*gotAlice.UserBook.Impression, wantAliceImp) {
				t.Fatalf("alice impression = %+v, want %+v", gotAlice.UserBook.Impression, wantAliceImp)
			}
			if !gotAlice.UserBook.ImpressionLocked || !reflect.DeepEqual(gotAlice.UserBook.ImpressionOverflow, wantOverflow) {
				t.Fatalf("alice lock/overflow = (%v, %+v), want (true, %+v)", gotAlice.UserBook.ImpressionLocked, gotAlice.UserBook.ImpressionOverflow, wantOverflow)
			}

			// Raw DB column must also have dnf_reason cleared so JSON queries/facets/stats agree.
			var rawDNFReason *string
			if err := s.db.QueryRowContext(ctx, `SELECT json_extract(impression_json, '$.dnf_reason') FROM user_books WHERE user_id = ? AND work_id = ?`, alice, workID).Scan(&rawDNFReason); err != nil {
				t.Fatal(err)
			}
			if rawDNFReason != nil {
				t.Fatalf("raw impression_json dnf_reason = %q, want NULL", *rawDNFReason)
			}

			// Subsequent partial user-state update without status must succeed.
			if _, err := s.UpsertUserState(ctx, alice, workID, UserStateInput{Rating: &rating}); err != nil {
				t.Fatalf("partial UpsertUserState after transition failed: %v", err)
			}

			// Bob's account state must remain isolated and untouched.
			gotBob, err := s.GetWork(ctx, bob, workID)
			if err != nil {
				t.Fatal(err)
			}
			if gotBob.UserStatus != "dnf" || gotBob.UserBook.Impression == nil || !reflect.DeepEqual(*gotBob.UserBook.Impression, bobImp) {
				t.Fatalf("bob state changed: status=%q imp=%+v", gotBob.UserStatus, gotBob.UserBook.Impression)
			}
		})
	}
}

type audiobookRunRowState struct {
	ID              string
	UserID          string
	WorkID          string
	EditionID       sql.NullString
	Format          string
	Status          string
	StartedAt       string
	FinishedAt      string
	DurationSeconds sql.NullInt64
	Source          string
	SourceKey       string
	CreatedAt       int64
}

type audiobookParityState struct {
	Run        audiobookRunRowState
	Status     string
	UpdatedAt  int64
	Rating     *float64
	Reflection string
	Tags       []string
	UpNextIDs  []string
}

func readAudiobookParityState(t *testing.T, s *Store, userID, workID, runID string) audiobookParityState {
	t.Helper()
	ctx := context.Background()
	var st audiobookParityState
	if err := s.db.QueryRowContext(ctx, `
		SELECT id, user_id, work_id, edition_id, format, status, started_at, finished_at, duration_seconds, source, source_key, created_at
		FROM read_runs WHERE id = ?
	`, runID).Scan(
		&st.Run.ID, &st.Run.UserID, &st.Run.WorkID, &st.Run.EditionID, &st.Run.Format,
		&st.Run.Status, &st.Run.StartedAt, &st.Run.FinishedAt, &st.Run.DurationSeconds,
		&st.Run.Source, &st.Run.SourceKey, &st.Run.CreatedAt,
	); err != nil {
		t.Fatalf("query read_runs(%s): %v", runID, err)
	}
	w, err := s.GetWork(ctx, userID, workID)
	if err != nil {
		t.Fatalf("get work(%s): %v", workID, err)
	}
	st.Status = w.UserStatus
	st.Rating = w.UserBook.Rating
	st.Reflection = w.UserBook.Reflection
	st.Tags = w.Tags
	if err := s.db.QueryRowContext(ctx, `SELECT updated_at FROM user_books WHERE user_id = ? AND work_id = ?`, userID, workID).Scan(&st.UpdatedAt); err != nil {
		t.Fatalf("query user_books.updated_at: %v", err)
	}
	q, _, err := s.GetUpNext(ctx, userID)
	if err != nil {
		t.Fatalf("get up next: %v", err)
	}
	for _, item := range q {
		st.UpNextIDs = append(st.UpNextIDs, item.ID)
	}
	return st
}

func seedAudiobookParityFixture(t *testing.T, now *time.Time) (*Store, string, string, string, string) {
	t.Helper()
	ctx := context.Background()
	s, alice, _ := audiobookFixture(t)
	s.now = func() time.Time { return *now }

	rating := 4.25
	target, err := s.CreateWork(ctx, alice, CreateWorkInput{
		Title: "Target Book", Authors: []string{"T. Author"}, ISBN: "9780441172719", ASIN: "B111",
		Rating: &rating, Tags: []string{"sci-fi"},
	})
	if err != nil {
		t.Fatal(err)
	}
	refl := "keep me"
	if _, err := s.UpsertUserState(ctx, alice, target.ID, UserStateInput{Reflection: &refl}); err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateWork(ctx, alice, CreateWorkInput{
		Title: "Different Book", Authors: []string{"Other Author"}, ISBN: "9780553293357", ASIN: "B222",
	})
	if err != nil {
		t.Fatal(err)
	}
	durInit := 1800
	if err := s.UpsertAudiobookRun(ctx, alice, AudiobookRunInput{
		Title: "Target Book", Author: "T. Author", ISBN: "9780441172719",
		SourceKey: "k_parity", Status: "reading", StartedAt: "2026-04-01T00:00:00Z", DurationSeconds: &durInit,
	}); err != nil {
		t.Fatal(err)
	}
	workID, runID := mustFindSingleRunWork(t, s, alice, "Target Book")
	if err := s.AddToUpNext(ctx, alice, workID, nil); err != nil {
		t.Fatal(err)
	}
	return s, alice, workID, runID, other.ID
}

func assertRunParity(t *testing.T, label string, upd, ups audiobookParityState, wantStatus string, wantUpNext bool) {
	t.Helper()
	// Run, user, work, and edition IDs are fixture-specific and checked for preservation by the caller.
	upd.Run.ID, ups.Run.ID = "", ""
	upd.Run.UserID, ups.Run.UserID = "", ""
	upd.Run.WorkID, ups.Run.WorkID = "", ""
	upd.Run.EditionID, ups.Run.EditionID = sql.NullString{}, sql.NullString{}
	if !reflect.DeepEqual(upd.Run, ups.Run) {
		t.Fatalf("%s: run mismatch\nupdate=%+v\nupsert=%+v", label, upd.Run, ups.Run)
	}
	if upd.Status != wantStatus || ups.Status != wantStatus || upd.UpdatedAt != ups.UpdatedAt {
		t.Fatalf("%s: reader status/updated_at mismatch update=(%q,%d) upsert=(%q,%d) want=%q", label, upd.Status, upd.UpdatedAt, ups.Status, ups.UpdatedAt, wantStatus)
	}
	if !reflect.DeepEqual(upd.Rating, ups.Rating) || upd.Reflection != ups.Reflection || !reflect.DeepEqual(upd.Tags, ups.Tags) {
		t.Fatalf("%s: personal fields mismatch\nupdate=(%v,%q,%v)\nupsert=(%v,%q,%v)", label, upd.Rating, upd.Reflection, upd.Tags, ups.Rating, ups.Reflection, ups.Tags)
	}
	wantLen := 0
	if wantUpNext {
		wantLen = 1
	}
	if len(upd.UpNextIDs) != wantLen || len(ups.UpNextIDs) != wantLen {
		t.Fatalf("%s: up next count mismatch update=%v upsert=%v want=%d", label, upd.UpNextIDs, ups.UpNextIDs, wantLen)
	}
}

func TestAudiobookExistingRunPathParity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	nowUpd := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)
	nowUps := nowUpd

	sUpd, aUpd, workUpd, runUpd, otherUpd := seedAudiobookParityFixture(t, &nowUpd)
	sUps, aUps, workUps, runUps, otherUps := seedAudiobookParityFixture(t, &nowUps)
	edUpd := runEditionID(t, sUpd, runUpd)
	edUps := runEditionID(t, sUps, runUps)
	if !edUpd.Valid || !edUps.Valid {
		t.Fatalf("expected valid edition IDs: upd=%+v ups=%+v", edUpd, edUps)
	}

	durSame, durDone := 3000, 5400
	steps := []struct {
		name       string
		in         AudiobookRunInput
		wantStatus string
		wantUpNext bool
	}{
		{
			name: "same_status_progress_update",
			in: AudiobookRunInput{
				Title: "Different Book", Author: "Other Author", ISBN: "9780553293357", ASIN: "B222",
				SourceKey: "k_parity", Status: "reading", StartedAt: "2026-04-02T00:00:00Z", DurationSeconds: &durSame,
			},
			wantStatus: "reading",
			wantUpNext: true,
		},
		{
			name: "reading_to_finished",
			in: AudiobookRunInput{
				Title: "Different Book", Author: "Other Author", ISBN: "9780553293357", ASIN: "B222",
				SourceKey: "k_parity", Status: "finished", StartedAt: "2026-04-02T00:00:00Z", FinishedAt: "2026-04-04T00:00:00Z", DurationSeconds: &durDone,
			},
			wantStatus: "read",
			wantUpNext: false,
		},
		{
			name: "clear_finished_and_duration",
			in: AudiobookRunInput{
				Title: "Different Book", Author: "Other Author", ISBN: "9780553293357", ASIN: "B222",
				SourceKey: "k_parity", Status: "reading", StartedAt: "2026-04-03T00:00:00Z",
			},
			wantStatus: "read",
			wantUpNext: false,
		},
	}

	for _, step := range steps {
		nowUpd = nowUpd.Add(time.Minute)
		nowUps = nowUps.Add(time.Minute)
		ok, err := sUpd.UpdateAudiobookRunProgress(ctx, aUpd, step.in)
		if err != nil || !ok {
			t.Fatalf("%s update: ok=%v err=%v", step.name, ok, err)
		}
		if err := sUps.UpsertAudiobookRun(ctx, aUps, step.in); err != nil {
			t.Fatalf("%s upsert: %v", step.name, err)
		}
		stUpd := readAudiobookParityState(t, sUpd, aUpd, workUpd, runUpd)
		stUps := readAudiobookParityState(t, sUps, aUps, workUps, runUps)
		if stUpd.Run.ID != runUpd || stUpd.Run.WorkID != workUpd || stUpd.Run.EditionID != edUpd {
			t.Fatalf("%s update changed catalog association: %+v", step.name, stUpd.Run)
		}
		if stUps.Run.ID != runUps || stUps.Run.WorkID != workUps || stUps.Run.EditionID != edUps {
			t.Fatalf("%s upsert changed catalog association: %+v", step.name, stUps.Run)
		}
		assertRunParity(t, step.name, stUpd, stUps, step.wantStatus, step.wantUpNext)
		if got, err := sUpd.GetWork(ctx, aUpd, otherUpd); err != nil || len(got.ReadRuns) != 0 {
			t.Fatalf("%s update moved run to other work: %+v err=%v", step.name, got, err)
		}
		if got, err := sUps.GetWork(ctx, aUps, otherUps); err != nil || len(got.ReadRuns) != 0 {
			t.Fatalf("%s upsert moved run to other work: %+v err=%v", step.name, got, err)
		}
	}

	// Series backfill remains import-only even on an existing run.
	nowUpd = nowUpd.Add(time.Minute)
	nowUps = nowUps.Add(time.Minute)
	withSeries := AudiobookRunInput{
		Title: "Target Book", SourceKey: "k_parity", Status: "finished",
		StartedAt: "2026-04-03T00:00:00Z", FinishedAt: "2026-04-05T00:00:00Z",
		Series: []AudiobookSeriesInput{{Name: "Dune Saga", Position: ptrFloat64(1)}},
	}
	if ok, err := sUpd.UpdateAudiobookRunProgress(ctx, aUpd, withSeries); err != nil || !ok {
		t.Fatalf("series update: ok=%v err=%v", ok, err)
	}
	if err := sUps.UpsertAudiobookRun(ctx, aUps, withSeries); err != nil {
		t.Fatalf("series upsert: %v", err)
	}
	wUpd, err := sUpd.GetWork(ctx, aUpd, workUpd)
	if err != nil || len(wUpd.Series) != 0 {
		t.Fatalf("progress update must not backfill series: %+v err=%v", wUpd, err)
	}
	wUps, err := sUps.GetWork(ctx, aUps, workUps)
	if err != nil {
		t.Fatal(err)
	}
	assertSeriesRefs(t, wUps.Series, []struct {
		name  string
		pos   *float64
		label string
	}{{"Dune Saga", ptrFloat64(1), "1"}})
}

func TestAudiobookMissVsImportCreationAndIsolation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, bob := audiobookFixture(t)

	bobIn := AudiobookRunInput{
		Title: "Bob Owned", Author: "B. Writer", SourceKey: "shared_key",
		Status: "reading", StartedAt: "2026-05-01T00:00:00Z",
	}
	if err := s.UpsertAudiobookRun(ctx, bob, bobIn); err != nil {
		t.Fatal(err)
	}
	bobWorkID, bobRunID := mustFindSingleRunWork(t, s, bob, "Bob Owned")

	count := func(table string) int {
		var n int
		if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	worksBefore, runsBefore, booksBefore := count("works"), count("read_runs"), count("user_books")

	for _, key := range []string{"missing_key", "shared_key"} {
		ok, err := s.UpdateAudiobookRunProgress(ctx, alice, AudiobookRunInput{SourceKey: key, Status: "finished"})
		if err != nil || ok {
			t.Fatalf("UpdateAudiobookRunProgress(%q) = (%v, %v), want (false, nil)", key, ok, err)
		}
	}
	if count("works") != worksBefore || count("read_runs") != runsBefore || count("user_books") != booksBefore {
		t.Fatalf("progress miss mutated tables: works=%d runs=%d user_books=%d", count("works"), count("read_runs"), count("user_books"))
	}

	if err := s.UpsertAudiobookRun(ctx, alice, AudiobookRunInput{
		Title: "Alice Created", Author: "A. Writer", SourceKey: "missing_key", Status: "reading",
	}); err != nil {
		t.Fatal(err)
	}
	if _, aliceRunID := mustFindSingleRunWork(t, s, alice, "Alice Created"); aliceRunID == "" {
		t.Fatal("expected import creation for missing_key")
	}

	if err := s.UpsertAudiobookRun(ctx, alice, AudiobookRunInput{
		Title: "Bob Owned", Author: "B. Writer", SourceKey: "shared_key", Status: "finished",
		FinishedAt: "2026-05-02T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	aliceShared, err := s.GetWork(ctx, alice, bobWorkID)
	if err != nil || len(aliceShared.ReadRuns) != 1 || aliceShared.ReadRuns[0].ID == bobRunID || aliceShared.UserStatus != "read" {
		t.Fatalf("alice shared run unexpected: %+v err=%v", aliceShared, err)
	}
	bobAfter, err := s.GetWork(ctx, bob, bobWorkID)
	if err != nil || len(bobAfter.ReadRuns) != 1 || bobAfter.ReadRuns[0].ID != bobRunID || bobAfter.ReadRuns[0].Status != "reading" || bobAfter.UserStatus != "reading" {
		t.Fatalf("bob state mutated by alice sync: %+v err=%v", bobAfter, err)
	}
}

func TestAudiobookUpsertRollbackOnSeriesFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice, _ := audiobookFixture(t)
	durInit, durNext := 1200, 2400
	if err := s.UpsertAudiobookRun(ctx, alice, AudiobookRunInput{
		Title: "Rollback Series Book", Author: "R. Writer", SourceKey: "k_series_rb",
		Status: "reading", StartedAt: "2026-06-01T00:00:00Z", DurationSeconds: &durInit,
	}); err != nil {
		t.Fatal(err)
	}
	workID, runID := mustFindSingleRunWork(t, s, alice, "Rollback Series Book")
	if err := s.AddToUpNext(ctx, alice, workID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER reject_series_insert BEFORE INSERT ON work_series
		BEGIN SELECT RAISE(ABORT, 'series write rejected'); END`); err != nil {
		t.Fatal(err)
	}
	next := AudiobookRunInput{
		Title: "Rollback Series Book", Author: "R. Writer", SourceKey: "k_series_rb",
		Status: "finished", StartedAt: "2026-06-01T00:00:00Z", FinishedAt: "2026-06-02T00:00:00Z",
		DurationSeconds: &durNext, Series: []AudiobookSeriesInput{{Name: "Rollback Series", Position: ptrFloat64(1)}},
	}
	if err := s.UpsertAudiobookRun(ctx, alice, next); err == nil {
		t.Fatal("expected upsert to fail on series insert trigger")
	}
	snaps, err := s.ListAudiobookRunSnapshots(ctx, alice)
	wantSnap := AudiobookRunSnapshot{Status: "reading", StartedAt: "2026-06-01T00:00:00Z", DurationSeconds: &durInit}
	if err != nil || !reflect.DeepEqual(snaps["k_series_rb"], wantSnap) {
		t.Fatalf("snapshot after rollback = %+v err=%v, want %+v", snaps["k_series_rb"], err, wantSnap)
	}
	w, err := s.GetWork(ctx, alice, workID)
	if err != nil || w.UserStatus != "reading" || len(w.Series) != 0 || len(w.ReadRuns) != 1 || w.ReadRuns[0].ID != runID {
		t.Fatalf("work after rollback = %+v err=%v", w, err)
	}
	assertUpNextIDs(t, s, alice, workID)

	if _, err := s.db.ExecContext(ctx, `DROP TRIGGER reject_series_insert`); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertAudiobookRun(ctx, alice, next); err != nil {
		t.Fatalf("retry upsert: %v", err)
	}
	w, err = s.GetWork(ctx, alice, workID)
	if err != nil || w.UserStatus != "read" || len(w.ReadRuns) != 1 || w.ReadRuns[0].ID != runID || w.ReadRuns[0].Status != "finished" {
		t.Fatalf("work after retry = %+v err=%v", w, err)
	}
	assertSeriesRefs(t, w.Series, []struct {
		name  string
		pos   *float64
		label string
	}{{"Rollback Series", ptrFloat64(1), "1"}})
	assertUpNextIDs(t, s, alice)
}
