package library

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
)

func TestNormalizeIndexTags(t *testing.T) {
	t.Parallel()
	got := NormalizeIndexTags([]string{
		"  Haunted   House ",
		"haunted house",
		"",
		"   ",
		"cold war",
		"this label is definitely much longer than forty runes total",
		"1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11", "12",
	})
	want := []string{"haunted house", "cold war", "1", "2", "3", "4", "5", "6", "7", "8", "9", "10"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("NormalizeIndexTags = %v, want %v", got, want)
	}
	if empty := NormalizeIndexTags(nil); empty == nil || len(empty) != 0 {
		t.Fatalf("NormalizeIndexTags(nil) = %#v, want empty non-nil slice", empty)
	}
}

func TestWorkIndexTagsFTSAndPrivacy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	users := auth.NewStore(conn)
	alice, err := users.SetupAdmin(ctx, "alice@test.test", "Alice", "password123")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := users.CreateUser(ctx, "bob@test.test", "Bob", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(conn, filepath.Join(dir, "covers"))

	// Create owned work with synopsis and genres, plus a private work owned only by Bob.
	owned, err := s.CreateWork(ctx, alice.ID, CreateWorkInput{
		Title:       "House of Echoes",
		Description: "A Victorian mansion haunted by forgotten letters.",
		Owned:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	genres := []string{"Gothic Fiction"}
	if _, err := s.UpdateWork(ctx, alice.ID, owned.ID, UpdateWorkInput{Genres: &genres}); err != nil {
		t.Fatal(err)
	}
	bobPrivate, err := s.CreateWork(ctx, bob.ID, CreateWorkInput{
		Title: "Secret Diary",
		Tags:  []string{"bob-only"},
	})
	if err != nil {
		t.Fatal(err)
	}
	manualTags := []string{"manual-secret-theme"}
	if _, err := s.UpdateWork(ctx, bob.ID, bobPrivate.ID, UpdateWorkInput{IndexTags: &manualTags}); err != nil {
		t.Fatal(err)
	}

	// Queue and apply LLM index tags for alice's visible work.
	queued, err := s.BackfillWorkTagIndexing(ctx, alice.ID)
	if err != nil || queued != 1 {
		t.Fatalf("BackfillWorkTagIndexing = %d, %v; want 1", queued, err)
	}
	jobs, err := s.ListPendingWorkTagIndexing(ctx, 10, false)
	if err != nil || len(jobs) != 1 || jobs[0].WorkID != owned.ID {
		t.Fatalf("ListPendingWorkTagIndexing = %+v, %v", jobs, err)
	}
	if committed, err := s.ApplyWorkIndexTags(ctx, jobs[0], []string{"Found Family", "haunted house", "found family"}); err != nil || !committed {
		t.Fatalf("apply committed=%v err=%v, want committed", committed, err)
	}

	// Search matches genres, index_tags, and description via works_fts.
	for _, q := range []string{"gothic", "haunted house", "victorian", "found family"} {
		works, total, err := s.ListWorks(ctx, alice.ID, ListFilter{Query: q})
		if err != nil || total != 1 || len(works) != 1 || works[0].ID != owned.ID {
			t.Fatalf("search %q = %d %+v err=%v", q, total, works, err)
		}
	}

	// Tag filter and ListTags include catalog index_tags without leaking Bob's private work or tags.
	filtered, total, err := s.ListWorks(ctx, alice.ID, ListFilter{Tags: []string{"HAUNTED HOUSE"}})
	if err != nil || total != 1 || filtered[0].ID != owned.ID {
		t.Fatalf("tag filter = %d %+v err=%v", total, filtered, err)
	}
	aliceTags, err := s.ListTags(ctx, alice.ID, FacetScope{})
	if err != nil {
		t.Fatal(err)
	}
	wantTags := []LabelCount{{Label: "found family", Count: 1}, {Label: "haunted house", Count: 1}}
	if !reflect.DeepEqual(aliceTags, wantTags) {
		t.Fatalf("alice ListTags = %v, want %v", aliceTags, wantTags)
	}

	// Manual edit locks index_tags so ApplyWorkIndexTags won't overwrite it.
	override := []string{"epistolary"}
	if _, err := s.UpdateWork(ctx, alice.ID, owned.ID, UpdateWorkInput{IndexTags: &override}); err != nil {
		t.Fatal(err)
	}
	if committed, err := s.ApplyWorkIndexTags(ctx, jobs[0], []string{"should-not-apply"}); err != nil || committed {
		t.Fatalf("apply on overridden work committed=%v err=%v, want no-op", committed, err)
	}
	got, err := s.GetWork(ctx, alice.ID, owned.ID)
	if err != nil || !reflect.DeepEqual(got.IndexTags, []string{"epistolary"}) {
		t.Fatalf("after manual override got %v, err=%v", got.IndexTags, err)
	}
	if n, err := s.BackfillWorkTagIndexing(ctx, alice.ID); err != nil || n != 0 {
		t.Fatalf("locked work queued by backfill: %d err=%v", n, err)
	}
}

func TestBackfillWorkTagIndexingVisibility(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	users := auth.NewStore(conn)
	alice, err := users.SetupAdmin(ctx, "alice@test.test", "Alice", "password123")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := users.CreateUser(ctx, "bob@test.test", "Bob", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(conn, filepath.Join(dir, "covers"))

	bobPrivate, err := s.CreateWork(ctx, bob.ID, CreateWorkInput{
		Title: "Bob Unindexed",
		Tags:  []string{"bob-only"},
	})
	if err != nil {
		t.Fatal(err)
	}
	status := func() string {
		t.Helper()
		var st string
		if err := conn.QueryRowContext(ctx, `SELECT index_tags_status FROM works WHERE id = ?`, bobPrivate.ID).Scan(&st); err != nil {
			t.Fatal(err)
		}
		return st
	}
	if st := status(); st != "" {
		t.Fatalf("setup bob work index_tags_status = %q, want empty", st)
	}

	if queued, err := s.BackfillWorkTagIndexing(ctx, alice.ID); err != nil || queued != 0 {
		t.Fatalf("alice backfill = %d, %v; want 0", queued, err)
	}
	if st := status(); st != "" {
		t.Fatalf("after alice backfill bob work index_tags_status = %q, want empty", st)
	}

	// Confirm the work was actually eligible for its owner.
	if queued, err := s.BackfillWorkTagIndexing(ctx, bob.ID); err != nil || queued != 1 {
		t.Fatalf("bob backfill = %d, %v; want 1", queued, err)
	}
	if st := status(); st != "pending" {
		t.Fatalf("after bob backfill bob work index_tags_status = %q, want pending", st)
	}
}

func TestWorkIndexTagsAutoBackfillAndRetryBackoff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	users := auth.NewStore(conn)
	alice, err := users.SetupAdmin(ctx, "alice@test.test", "Alice", "password123")
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(conn, filepath.Join(dir, "covers"))
	base := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	now := base
	s.now = func() time.Time { return now }

	// Seed an unindexed work, a placeholder ISBN work, and a locked work.
	unindexed, err := s.CreateWork(ctx, alice.ID, CreateWorkInput{Title: "Legacy Book", Owned: true})
	if err != nil {
		t.Fatal(err)
	}
	placeholder, err := s.CreateWork(ctx, alice.ID, CreateWorkInput{Title: ISBNPlaceholderTitle("9780441172719"), Owned: true})
	if err != nil {
		t.Fatal(err)
	}
	locked, err := s.CreateWork(ctx, alice.ID, CreateWorkInput{Title: "Locked Book", Owned: true})
	if err != nil {
		t.Fatal(err)
	}
	empty := []string{}
	if _, err := s.UpdateWork(ctx, alice.ID, locked.ID, UpdateWorkInput{IndexTags: &empty}); err != nil {
		t.Fatal(err)
	}

	// autoBackfill=false never promotes unindexed '' rows.
	if jobs, err := s.ListPendingWorkTagIndexing(ctx, 10, false); err != nil || len(jobs) != 0 {
		t.Fatalf("autoBackfill=false promoted %+v, err=%v", jobs, err)
	}

	// autoBackfill=true promotes only unindexed unlocked non-placeholder works.
	jobs, err := s.ListPendingWorkTagIndexing(ctx, 10, true)
	if err != nil || len(jobs) != 1 || jobs[0].WorkID != unindexed.ID {
		t.Fatalf("autoBackfill=true got %+v, err=%v", jobs, err)
	}
	_ = placeholder

	// Fail through all backoff delays (len(failureBackoff) retries) then give up.
	for attempt := 1; attempt <= len(failureBackoff)+1; attempt++ {
		if err := s.FailWorkIndexTags(ctx, jobs[0], "upstream timeout"); err != nil {
			t.Fatal(err)
		}
		var status string
		var attempts int
		var nextAt int64
		if err := conn.QueryRowContext(ctx, `SELECT index_tags_status, index_tags_attempts, index_tags_next_at FROM works WHERE id = ?`, unindexed.ID).
			Scan(&status, &attempts, &nextAt); err != nil {
			t.Fatal(err)
		}
		if status != "failed" || attempts != attempt {
			t.Fatalf("attempt %d: status=%q attempts=%d", attempt, status, attempts)
		}
		if attempt <= len(failureBackoff) {
			wantNext := now.Add(failureBackoff[attempt-1]).UnixMilli()
			if nextAt != wantNext {
				t.Fatalf("attempt %d: nextAt=%d, want %d", attempt, nextAt, wantNext)
			}
			// Before due time: not promoted.
			if due, err := s.ListPendingWorkTagIndexing(ctx, 10, true); err != nil || len(due) != 0 {
				t.Fatalf("attempt %d promoted early: %+v err=%v", attempt, due, err)
			}
			// At due time: promoted back to pending.
			now = now.Add(failureBackoff[attempt-1])
			due, err := s.ListPendingWorkTagIndexing(ctx, 10, true)
			if err != nil || len(due) != 1 || due[0].WorkID != unindexed.ID {
				t.Fatalf("attempt %d not promoted at due time: %+v err=%v", attempt, due, err)
			}
			jobs = due
		} else {
			if nextAt != 0 {
				t.Fatalf("final failure scheduled retry nextAt=%d, want 0", nextAt)
			}
			now = now.Add(48 * time.Hour)
			if due, err := s.ListPendingWorkTagIndexing(ctx, 10, true); err != nil || len(due) != 0 {
				t.Fatalf("exhausted work still promoted: %+v err=%v", due, err)
			}
		}
	}
}

// TestWorkIndexTagsFollowEnrichment checks that automatic tags always end up
// generated from enriched catalog metadata, whatever the worker ordering.
func TestWorkIndexTagsFollowEnrichment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	year := 1911
	enriched := &CandidateBook{
		Authors:            []string{"Ada Keeper"},
		Description:        "A lighthouse keeper guards a storm island.",
		FirstPublishedYear: &year,
		Genres:             []string{"Maritime Fiction"},
		SeriesName:         "Beacon Cycle",
	}
	wantPrompt := WorkIndexPrompt{
		Title: "The Lamp", Authors: []string{"Ada Keeper"}, Series: []string{"Beacon Cycle"},
		FirstPublishedYear: &year, Genres: []string{"Maritime Fiction"}, Description: enriched.Description,
	}
	// Frozen clock: requeues within the same millisecond must still supersede stale jobs.
	setup := func(t *testing.T) (*Store, string, string) {
		store, user, _ := clockStore(t)
		enableLLM(t, store, true)
		w, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "The Lamp", Owned: true})
		if err != nil {
			t.Fatal(err)
		}
		// Indexing is queued immediately, so it still runs when enrichment is disabled.
		if w.IndexTagsStatus != "pending" {
			t.Fatalf("new work index_tags_status = %q, want pending", w.IndexTagsStatus)
		}
		return store, user, w.ID
	}
	enrich := func(t *testing.T, store *Store, id string, cand *CandidateBook, enrichErr string) {
		t.Helper()
		if committed, err := store.ApplyEnrichment(ctx, pendingSnapshot(t, store, id), cand, "", enrichErr); !committed || err != nil {
			t.Fatalf("ApplyEnrichment committed=%v err=%v", committed, err)
		}
	}
	listOne := func(t *testing.T, store *Store) WorkIndexJob {
		t.Helper()
		jobs, err := store.ListPendingWorkTagIndexing(ctx, 10, true)
		if err != nil || len(jobs) != 1 {
			t.Fatalf("ListPendingWorkTagIndexing = %+v, %v; want one job", jobs, err)
		}
		return jobs[0]
	}
	applyEnriched := func(t *testing.T, store *Store, user, id string) {
		t.Helper()
		job := listOne(t, store)
		if got := job.Prompt(); !reflect.DeepEqual(got, wantPrompt) {
			t.Fatalf("prompt = %+v, want enriched %+v", got, wantPrompt)
		}
		if _, err := store.ApplyWorkIndexTags(ctx, job, []string{"storm island"}); err != nil {
			t.Fatal(err)
		}
		got, err := store.GetWork(ctx, user, id)
		if err != nil || got.IndexTagsStatus != "complete" || !reflect.DeepEqual(got.IndexTags, []string{"storm island"}) {
			t.Fatalf("indexed work status=%q tags=%v err=%v", got.IndexTagsStatus, got.IndexTags, err)
		}
		works, total, err := store.ListWorks(ctx, user, ListFilter{Query: "storm island"})
		if err != nil || total != 1 || works[0].ID != id {
			t.Fatalf("search enriched tag = %d %+v err=%v", total, works, err)
		}
	}

	t.Run("enrichment before indexing", func(t *testing.T) {
		t.Parallel()
		store, user, id := setup(t)
		enrich(t, store, id, enriched, "")
		applyEnriched(t, store, user, id)
	})

	t.Run("indexing completed before enrichment", func(t *testing.T) {
		t.Parallel()
		store, user, id := setup(t)
		if _, err := store.ApplyWorkIndexTags(ctx, listOne(t, store), []string{"title only guess"}); err != nil {
			t.Fatal(err)
		}
		enrich(t, store, id, enriched, "")
		applyEnriched(t, store, user, id)
		if _, total, err := store.ListWorks(ctx, user, ListFilter{Query: "title only guess"}); err != nil || total != 0 {
			t.Fatalf("pre-enrichment tags still searchable: total=%d err=%v", total, err)
		}
	})

	t.Run("indexing in flight during enrichment", func(t *testing.T) {
		t.Parallel()
		store, user, id := setup(t)
		stale := listOne(t, store)
		enrich(t, store, id, enriched, "")
		if err := store.FailWorkIndexTags(ctx, stale, "late failure"); err != nil {
			t.Fatal(err)
		}
		if committed, err := store.ApplyWorkIndexTags(ctx, stale, []string{"stale guess"}); err != nil || committed {
			t.Fatalf("stale apply committed=%v err=%v, want no-op", committed, err)
		}
		if got, err := store.GetWork(ctx, user, id); err != nil || got.IndexTagsStatus != "pending" || len(got.IndexTags) != 0 {
			t.Fatalf("stale job result landed: status=%q tags=%v err=%v", got.IndexTagsStatus, got.IndexTags, err)
		}
		applyEnriched(t, store, user, id)
	})

	t.Run("manual override and failed enrichment never requeue", func(t *testing.T) {
		t.Parallel()
		store, user, id := setup(t)
		manual := []string{"hand picked"}
		if _, err := store.UpdateWork(ctx, user, id, UpdateWorkInput{IndexTags: &manual}); err != nil {
			t.Fatal(err)
		}
		enrich(t, store, id, enriched, "")
		if err := store.QueueEnrichment(ctx, user, id); err != nil {
			t.Fatal(err)
		}
		enrich(t, store, id, nil, "upstream 503")
		if jobs, err := store.ListPendingWorkTagIndexing(ctx, 10, true); err != nil || len(jobs) != 0 {
			t.Fatalf("locked work requeued: %+v err=%v", jobs, err)
		}
		got, err := store.GetWork(ctx, user, id)
		if err != nil || got.IndexTagsStatus != "complete" || !reflect.DeepEqual(got.IndexTags, manual) {
			t.Fatalf("manual tags status=%q tags=%v err=%v", got.IndexTagsStatus, got.IndexTags, err)
		}
	})
}

func TestRequestWorkTagIndexingClearsOnlyIndexTagsOverride(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	users := auth.NewStore(conn)
	alice, err := users.SetupAdmin(ctx, "alice@test.test", "Alice", "password123")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := users.CreateUser(ctx, "bob@test.test", "Bob", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(conn, filepath.Join(dir, "covers"))

	work, err := s.CreateWork(ctx, alice.ID, CreateWorkInput{Title: "Locked Tags", Owned: true})
	if err != nil {
		t.Fatal(err)
	}
	manual := []string{"manual-theme"}
	genres := []string{"Mystery"}
	if _, err := s.UpdateWork(ctx, alice.ID, work.ID, UpdateWorkInput{IndexTags: &manual, Genres: &genres}); err != nil {
		t.Fatal(err)
	}
	overrides := func() []string {
		var j string
		if err := conn.QueryRowContext(ctx, `SELECT metadata_overrides_json FROM works WHERE id = ?`, work.ID).Scan(&j); err != nil {
			t.Fatal(err)
		}
		return decodeStringSlice(j)
	}
	if !hasOverrideKey(overrides(), "index_tags") || !hasOverrideKey(overrides(), "genres") {
		t.Fatalf("setup overrides = %v", overrides())
	}

	// A caller who cannot see the work changes nothing.
	if _, err := s.RequestWorkTagIndexing(ctx, bob.ID, work.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("hidden RequestWorkTagIndexing err = %v, want ErrNotFound", err)
	}
	if got, err := s.GetWork(ctx, alice.ID, work.ID); err != nil || !reflect.DeepEqual(got.IndexTags, manual) || !hasOverrideKey(overrides(), "index_tags") {
		t.Fatalf("after hidden request tags=%v overrides=%v err=%v", got.IndexTags, overrides(), err)
	}

	if _, err := s.RequestWorkTagIndexing(ctx, alice.ID, work.ID); err != nil {
		t.Fatal(err)
	}
	if hasOverrideKey(overrides(), "index_tags") || !hasOverrideKey(overrides(), "genres") {
		t.Fatalf("overrides after request = %v, want only genres", overrides())
	}
	jobs, err := s.ListPendingWorkTagIndexing(ctx, 10, false)
	if err != nil || len(jobs) != 1 || jobs[0].WorkID != work.ID {
		t.Fatalf("ListPendingWorkTagIndexing = %+v, %v", jobs, err)
	}
	if _, err := s.ApplyWorkIndexTags(ctx, jobs[0], []string{"llm-sleuth"}); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := conn.QueryRowContext(ctx, `SELECT index_tags_status FROM works WHERE id = ?`, work.ID).Scan(&status); err != nil || status != "complete" {
		t.Fatalf("status = %q, err=%v", status, err)
	}
	found, total, err := s.ListWorks(ctx, alice.ID, ListFilter{Query: "llm-sleuth"})
	if err != nil || total != 1 || found[0].ID != work.ID {
		t.Fatalf("search llm tag = %d %+v err=%v", total, found, err)
	}
}

func hasOverrideKey(keys []string, key string) bool {
	for _, k := range keys {
		if k == key {
			return true
		}
	}
	return false
}

func TestGetWorkProjectsPendingTagIndexingWhileLLMDisabled(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	alice, err := auth.NewStore(conn).SetupAdmin(ctx, "alice@test.test", "Alice", "password123")
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(conn, filepath.Join(dir, "covers"))
	enabled := true
	s.SetLLMEnabledLookup(func(context.Context, *sql.Tx) (bool, error) { return enabled, nil })
	w, err := s.CreateWork(ctx, alice.ID, CreateWorkInput{Title: "Queued Book", Owned: true})
	if err != nil {
		t.Fatal(err)
	}
	if d, err := s.GetWork(ctx, alice.ID, w.ID); err != nil || d.IndexTagsStatus != "pending" || d.IndexTagsError != "" {
		t.Fatalf("enabled: status=%q err=%q, %v", d.IndexTagsStatus, d.IndexTagsError, err)
	}
	enabled = false
	d, err := s.GetWork(ctx, alice.ID, w.ID)
	if err != nil || d.IndexTagsStatus != "failed" || d.IndexTagsError != ExtractionDisabledError {
		t.Fatalf("disabled: status=%q err=%q, %v", d.IndexTagsStatus, d.IndexTagsError, err)
	}
	var status string
	var attempts int
	if err := conn.QueryRowContext(ctx, `SELECT index_tags_status, index_tags_attempts FROM works WHERE id = ?`, w.ID).Scan(&status, &attempts); err != nil || status != "pending" || attempts != 0 {
		t.Fatalf("stored row status=%q attempts=%d, %v", status, attempts, err)
	}
	enabled = true
	if d, err := s.GetWork(ctx, alice.ID, w.ID); err != nil || d.IndexTagsStatus != "pending" {
		t.Fatalf("re-enabled: status=%q, %v", d.IndexTagsStatus, err)
	}
}
