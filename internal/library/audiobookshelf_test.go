package library

import (
	"context"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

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
	if _, err := s.UpsertUserState(ctx, a, isbn.ID, UserStateInput{PrivateNotes: &notes, Review: &review}); err != nil {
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
	if after.UserBook.PrivateNotes != notes || after.UserBook.Review != review || after.UserBook.Rating == nil || *after.UserBook.Rating != rating || !reflect.DeepEqual(after.Tags, []string{"favorite"}) {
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
	if w := get(b, isbn.ID); len(w.ReadRuns) != 1 || w.ReadRuns[0].ID == imported.ID || w.UserStatus != "reading" || w.UserBook.PrivateNotes != "" || w.UserBook.Rating != nil {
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
