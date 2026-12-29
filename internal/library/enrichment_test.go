package library

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func pendingSnapshot(t *testing.T, store *Store, id string) PendingWork {
	t.Helper()
	pending, err := store.ListPendingEnrichment(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pending {
		if p.ID == id {
			return p
		}
	}
	t.Fatalf("work %s not pending", id)
	return PendingWork{}
}

func queuedSnapshot(t *testing.T, store *Store, id string) PendingWork {
	t.Helper()
	ctx := context.Background()
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.requeueEnrichmentTx(ctx, tx, id, ""); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return pendingSnapshot(t, store, id)
}

func TestEnrichmentGeneration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, edit := range []bool{false, true} {
		name := "requeue"
		if edit {
			name = "edit"
		}
		t.Run(name, func(t *testing.T) {
			store, user := catalogFixture(t)
			store.now = func() time.Time { return time.Unix(123, 0) }
			w, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Original", Format: "paperback"})
			if err != nil {
				t.Fatal(err)
			}
			old := pendingSnapshot(t, store, w.ID)
			if edit {
				title := "Renamed"
				if _, err := store.UpdateWork(ctx, user, w.ID, UpdateWorkInput{Title: &title}); err != nil {
					t.Fatal(err)
				}
			} else if err := store.QueueEnrichment(ctx, user, w.ID); err != nil {
				t.Fatal(err)
			}
			fresh := pendingSnapshot(t, store, w.ID)
			if fresh.Generation == old.Generation {
				t.Fatal("generation unchanged")
			}
			before, err := store.GetWork(ctx, user, w.ID)
			if err != nil {
				t.Fatal(err)
			}
			pages := 300
			cand := &CandidateBook{Description: "Stale description", Authors: []string{"Stalewriter"}, Genres: []string{"Stalegenre"}, SeriesName: "Staleseries", PageCount: &pages}
			for _, result := range []struct {
				candidate      *CandidateBook
				cover, failure string
			}{
				{cand, "stale.png", ""}, {nil, "", "stale lookup failure"}, {nil, "stale.png", "stale lookup failure"},
			} {
				if committed, err := store.ApplyEnrichment(ctx, old, result.candidate, result.cover, result.failure); committed || err != nil {
					t.Fatal(err)
				}
				after, err := store.GetWork(ctx, user, w.ID)
				if err != nil || !reflect.DeepEqual(before, after) || after.EnrichmentStatus != "pending" {
					t.Fatalf("stale result changed work: before=%+v after=%+v err=%v", before, after, err)
				}
				_, total, err := store.ListWorks(ctx, user, ListFilter{Query: "Stalewriter"})
				if err != nil || total != 0 {
					t.Fatalf("stale FTS hits=%d err=%v", total, err)
				}
				if _, err := store.GetCoverPath(ctx, user, w.ID); !errors.Is(err, ErrNotFound) {
					t.Fatal(err)
				}
			}
			if committed, err := store.ApplyEnrichment(ctx, fresh, &CandidateBook{Description: "Fresh", Authors: []string{"Freshwriter"}}, "", ""); !committed || err != nil {
				t.Fatal(err)
			}
			after, err := store.GetWork(ctx, user, w.ID)
			if err != nil || after.EnrichmentStatus != "complete" || after.Description != "Fresh" {
				t.Fatalf("fresh attempt: %+v err=%v", after, err)
			}
			if _, err := store.UpdateWork(ctx, user, w.ID, UpdateWorkInput{Description: &after.Description}); err != nil {
				t.Fatal(err)
			}
			pending, err := store.ListPendingEnrichment(ctx, 100)
			if err != nil || len(pending) != 0 {
				t.Fatalf("completed edit queued: %+v err=%v", pending, err)
			}
		})
	}
}

func TestEnrichmentSnapshotQueryErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ table, want string }{{"authors", "author"}, {"editions", "edition"}, {"works", "list pending enrichment"}} {
		t.Run(tc.table, func(t *testing.T) {
			ctx := context.Background()
			store, user := catalogFixture(t)
			w, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Bare"})
			if err != nil {
				t.Fatal(err)
			}
			p := pendingSnapshot(t, store, w.ID)
			if _, err := store.GetCoverPath(ctx, user, w.ID); !errors.Is(err, ErrNotFound) {
				t.Fatalf("empty cover path error=%v", err)
			}
			if p.PrimaryAuthor != "" || p.ISBN10 != "" || p.ISBN13 != "" || p.HasCover {
				t.Fatalf("unexpected metadata %+v", p)
			}
			if _, err := store.db.ExecContext(ctx, "ALTER TABLE "+tc.table+" RENAME TO broken_"+tc.table); err != nil {
				t.Fatal(err)
			}
			list, err := store.ListPendingEnrichment(ctx, 10)
			if list != nil || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("list=%+v err=%v", list, err)
			}
			if tc.table == "works" {
				if _, err := store.GetCoverPath(ctx, user, w.ID); err == nil || errors.Is(err, ErrNotFound) {
					t.Fatalf("cover error=%v", err)
				}
			}
		})
	}
}

func TestGetCoverPathConfinement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user := catalogFixture(t)
	coversDir := store.coversDir
	outsideDir := filepath.Dir(coversDir)
	if err := os.MkdirAll(filepath.Join(coversDir, "subdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	validCover := filepath.Join(coversDir, "ok.png")
	if err := os.WriteFile(validCover, []byte("png-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outsideDir, "outside.png")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(coversDir, "escape.png")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(coversDir, "escape-dir")); err != nil {
		t.Fatal(err)
	}

	w, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Cover Test"})
	if err != nil {
		t.Fatal(err)
	}
	setCover := func(path string) {
		t.Helper()
		if _, err := store.db.ExecContext(ctx, `UPDATE works SET cover_path = ? WHERE id = ?`, path, w.ID); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := store.GetCoverPath(ctx, user, "missing-work"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing work err=%v", err)
	}
	for _, stored := range []string{"ok.png", "nested/ok.png", "../covers/ok.png"} {
		setCover(stored)
		got, err := store.GetCoverPath(ctx, user, w.ID)
		if err != nil || got != validCover {
			t.Fatalf("stored=%q got=%q want=%q err=%v", stored, got, validCover, err)
		}
	}
	for _, stored := range []string{
		"", ".", "..", "/", "///", "a/..", "a/.",
		"missing.png", "../outside.png", "subdir", "escape.png", "escape-dir",
	} {
		setCover(stored)
		if got, err := store.GetCoverPath(ctx, user, w.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("stored=%q got=%q err=%v, want ErrNotFound", stored, got, err)
		}
	}

	// Non-directory coversDir produces a real stat error (ENOTDIR), not ErrNotFound.
	notDir := filepath.Join(outsideDir, "not-a-dir")
	if err := os.WriteFile(notDir, []byte("file"), 0o644); err != nil {
		t.Fatal(err)
	}
	badStore := NewStore(store.db, notDir)
	setCover("ok.png")
	if _, err := badStore.GetCoverPath(ctx, user, w.ID); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("stat error got=%v, want non-ErrNotFound error", err)
	}
}

func TestApplyEnrichmentCoverAndDeletedTarget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user := catalogFixture(t)
	if err := os.MkdirAll(store.coversDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.coversDir, "cover.png"), []byte("img"), 0o644); err != nil {
		t.Fatal(err)
	}

	lockedDesc := "Manual description"
	w, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Enrich Me", Description: lockedDesc})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateWork(ctx, user, w.ID, UpdateWorkInput{Description: &lockedDesc}); err != nil {
		t.Fatal(err)
	}
	snap := queuedSnapshot(t, store, w.ID)
	if committed, err := store.ApplyEnrichment(ctx, snap, &CandidateBook{Description: "Upstream description"}, "nested/dir/cover.png", "partial lookup error"); !committed || err != nil {
		t.Fatal(err)
	}
	var storedCover, status, enrichErr, desc string
	if err := store.db.QueryRowContext(ctx, `SELECT cover_path, enrichment_status, enrichment_error, description FROM works WHERE id = ?`, w.ID).
		Scan(&storedCover, &status, &enrichErr, &desc); err != nil {
		t.Fatal(err)
	}
	if storedCover != "cover.png" || status != "failed" || enrichErr != "partial lookup error" || desc != lockedDesc {
		t.Fatalf("cover=%q status=%q err=%q desc=%q", storedCover, status, enrichErr, desc)
	}
	gotPath, err := store.GetCoverPath(ctx, user, w.ID)
	if err != nil || gotPath != filepath.Join(store.coversDir, "cover.png") {
		t.Fatalf("GetCoverPath=%q err=%v", gotPath, err)
	}

	// Non-pending existing work remains a no-op.
	if committed, err := store.ApplyEnrichment(ctx, snap, &CandidateBook{Description: "Should ignore"}, "ignored.png", ""); committed || err != nil {
		t.Fatalf("non-pending apply err=%v", err)
	}
	if err := store.db.QueryRowContext(ctx, `SELECT cover_path, enrichment_status FROM works WHERE id = ?`, w.ID).
		Scan(&storedCover, &status); err != nil {
		t.Fatal(err)
	}
	if storedCover != "cover.png" || status != "failed" {
		t.Fatalf("non-pending mutated work: cover=%q status=%q", storedCover, status)
	}

	// Deleted work returns ErrNotFound without creating any row.
	if err := store.DeleteWork(ctx, user, w.ID); err != nil {
		t.Fatal(err)
	}
	if committed, err := store.ApplyEnrichment(ctx, snap, &CandidateBook{Description: "Ghost"}, "ghost.png", ""); committed || !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted work apply err=%v, want ErrNotFound", err)
	}
	if committed, err := store.ApplyEnrichment(ctx, PendingWork{ID: "unknown", Generation: 1}, nil, "", ""); committed || !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown work apply err=%v, want ErrNotFound", err)
	}
}

func TestQueueEnrichmentRecoveryAndNotFound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user := catalogFixture(t)
	if err := store.QueueEnrichment(ctx, user, "missing-work"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing work err=%v, want ErrNotFound", err)
	}
	w, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Retry Me"})
	if err != nil {
		t.Fatal(err)
	}
	initial := pendingSnapshot(t, store, w.ID)
	if committed, err := store.ApplyEnrichment(ctx, initial, nil, "", "timeout"); !committed || err != nil {
		t.Fatal(err)
	}
	if err := store.QueueEnrichment(ctx, user, w.ID); err != nil {
		t.Fatal(err)
	}
	var status, enrichErr string
	var gen int64
	if err := store.db.QueryRowContext(ctx, `SELECT enrichment_status, enrichment_error, enrichment_generation FROM works WHERE id = ?`, w.ID).
		Scan(&status, &enrichErr, &gen); err != nil {
		t.Fatal(err)
	}
	if status != "pending" || enrichErr != "" || gen != initial.Generation+1 {
		t.Fatalf("status=%q err=%q gen=%d want pending/''/%d", status, enrichErr, gen, initial.Generation+1)
	}
}

type enrichRow struct {
	status, err        string
	attempts, revisits int
	nextAt, generation int64
}

func readEnrichRow(t *testing.T, store *Store, id string) enrichRow {
	t.Helper()
	var r enrichRow
	if err := store.db.QueryRow(`SELECT enrichment_status, enrichment_error, enrichment_attempts, enrichment_revisits, enrichment_next_at, enrichment_generation
		FROM works WHERE id = ?`, id).Scan(&r.status, &r.err, &r.attempts, &r.revisits, &r.nextAt, &r.generation); err != nil {
		t.Fatal(err)
	}
	return r
}

func isDue(t *testing.T, store *Store, id string) bool {
	t.Helper()
	pending, err := store.ListPendingEnrichment(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pending {
		if p.ID == id {
			return true
		}
	}
	return false
}

// clockStore returns a store with an injected, advanceable clock.
func clockStore(t *testing.T) (*Store, string, func(time.Duration)) {
	t.Helper()
	store, user := catalogFixture(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }
	return store, user, func(d time.Duration) { now = now.Add(d) }
}

func TestEnrichmentFailureBackoffCapAndReset(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user, advance := clockStore(t)
	w, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Flaky", ISBN: "9780441172719"})
	if err != nil {
		t.Fatal(err)
	}
	for i, wait := range failureBackoff {
		p := pendingSnapshot(t, store, w.ID)
		if committed, err := store.ApplyEnrichment(ctx, p, nil, "", "upstream 503"); !committed || err != nil {
			t.Fatalf("failure %d: committed=%v err=%v", i+1, committed, err)
		}
		if r := readEnrichRow(t, store, w.ID); r.status != "failed" || r.err != "upstream 503" || r.attempts != i+1 {
			t.Fatalf("failure %d row=%+v", i+1, r)
		}
		advance(wait - time.Millisecond)
		if isDue(t, store, w.ID) || readEnrichRow(t, store, w.ID).status != "failed" {
			t.Fatalf("failure %d: due before backoff elapsed", i+1)
		}
		advance(time.Millisecond)
		if r := readEnrichRow(t, store, w.ID); !isDue(t, store, w.ID) || readEnrichRow(t, store, w.ID).status != "pending" {
			t.Fatalf("failure %d: not due after backoff, row=%+v", i+1, r)
		}
	}
	p := pendingSnapshot(t, store, w.ID)
	if committed, err := store.ApplyEnrichment(ctx, p, nil, "", "upstream 503"); !committed || err != nil {
		t.Fatal(committed, err)
	}
	advance(365 * 24 * time.Hour)
	if r := readEnrichRow(t, store, w.ID); isDue(t, store, w.ID) || r.status != "failed" || r.nextAt != 0 || r.attempts != len(failureBackoff)+1 {
		t.Fatalf("terminal failure still scheduled: %+v", r)
	}

	// Explicit enrich resets the exhausted caps and queues immediately.
	if err := store.QueueEnrichment(ctx, user, w.ID); err != nil {
		t.Fatal(err)
	}
	if r := readEnrichRow(t, store, w.ID); r.status != "pending" || r.err != "" || r.attempts != 0 || r.revisits != 0 || r.generation != p.Generation+1 {
		t.Fatalf("explicit enrich row=%+v", r)
	}
	p = pendingSnapshot(t, store, w.ID)
	if committed, err := store.ApplyEnrichment(ctx, p, nil, "", "upstream 503"); !committed || err != nil {
		t.Fatal(committed, err)
	}
	if r := readEnrichRow(t, store, w.ID); r.attempts != 1 || r.nextAt == 0 {
		t.Fatalf("reset work not retrying: %+v", r)
	}
}

func TestEnrichmentRecoversAndKeepsOverrides(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user, advance := clockStore(t)
	w, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Recovering"})
	if err != nil {
		t.Fatal(err)
	}
	mine := "Mine"
	if _, err := store.UpdateWork(ctx, user, w.ID, UpdateWorkInput{Description: &mine}); err != nil {
		t.Fatal(err)
	}
	p := pendingSnapshot(t, store, w.ID)
	if committed, err := store.ApplyEnrichment(ctx, p, nil, "", "timeout"); !committed || err != nil {
		t.Fatal(committed, err)
	}
	advance(failureBackoff[0])
	p = pendingSnapshot(t, store, w.ID)
	year := 1999
	cand := &CandidateBook{Description: "Upstream", FirstPublishedYear: &year, Genres: []string{"Fantasy"}}
	if committed, err := store.ApplyEnrichment(ctx, p, cand, "cover.png", ""); !committed || err != nil {
		t.Fatal(committed, err)
	}
	r := readEnrichRow(t, store, w.ID)
	if r.status != "complete" || r.err != "" || r.attempts != 0 || r.nextAt != 0 || r.revisits != 0 {
		t.Fatalf("recovered row=%+v", r)
	}
	got, err := store.GetWork(ctx, user, w.ID)
	if err != nil || got.Description != "Mine" || got.FirstPublishedYear == nil || *got.FirstPublishedYear != 1999 || !got.HasCover {
		t.Fatalf("recovered work=%+v err=%v", got, err)
	}
}

func TestEnrichmentSparseRevisits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user, advance := clockStore(t)
	w, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Sparse"})
	if err != nil {
		t.Fatal(err)
	}
	for i, wait := range sparseRevisits {
		p := pendingSnapshot(t, store, w.ID)
		if committed, err := store.ApplyEnrichment(ctx, p, nil, "", ""); !committed || err != nil {
			t.Fatal(committed, err)
		}
		if r := readEnrichRow(t, store, w.ID); r.status != "complete" || r.revisits != i+1 {
			t.Fatalf("revisit %d row=%+v", i+1, r)
		}
		advance(wait - time.Millisecond)
		if isDue(t, store, w.ID) {
			t.Fatalf("revisit %d due early", i+1)
		}
		advance(time.Millisecond)
		if !isDue(t, store, w.ID) {
			t.Fatalf("revisit %d not due", i+1)
		}
	}
	p := pendingSnapshot(t, store, w.ID)
	if committed, err := store.ApplyEnrichment(ctx, p, nil, "", ""); !committed || err != nil {
		t.Fatal(committed, err)
	}
	advance(365 * 24 * time.Hour)
	if r := readEnrichRow(t, store, w.ID); isDue(t, store, w.ID) || r.status != "complete" || r.nextAt != 0 {
		t.Fatalf("capped revisits still scheduled: %+v", r)
	}

	t.Run("stops once filled", func(t *testing.T) {
		w, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Filled"})
		if err != nil {
			t.Fatal(err)
		}
		p := pendingSnapshot(t, store, w.ID)
		if committed, err := store.ApplyEnrichment(ctx, p, nil, "filled.png", ""); !committed || err != nil {
			t.Fatal(committed, err)
		}
		advance(sparseRevisits[0])
		p = pendingSnapshot(t, store, w.ID)
		if committed, err := store.ApplyEnrichment(ctx, p, &CandidateBook{Description: "Now filled"}, "", ""); !committed || err != nil {
			t.Fatal(committed, err)
		}
		if r := readEnrichRow(t, store, w.ID); r.status != "complete" || r.nextAt != 0 {
			t.Fatalf("filled work still scheduled: %+v", r)
		}
	})

	t.Run("stops once description locked", func(t *testing.T) {
		w, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Locked"})
		if err != nil {
			t.Fatal(err)
		}
		p := pendingSnapshot(t, store, w.ID)
		if committed, err := store.ApplyEnrichment(ctx, p, nil, "locked.png", ""); !committed || err != nil {
			t.Fatal(committed, err)
		}
		empty := ""
		if _, err := store.UpdateWork(ctx, user, w.ID, UpdateWorkInput{Description: &empty}); err != nil {
			t.Fatal(err)
		}
		advance(sparseRevisits[0])
		p = pendingSnapshot(t, store, w.ID)
		if committed, err := store.ApplyEnrichment(ctx, p, &CandidateBook{Description: "Upstream"}, "", ""); !committed || err != nil {
			t.Fatal(committed, err)
		}
		got, err := store.GetWork(ctx, user, w.ID)
		if r := readEnrichRow(t, store, w.ID); err != nil || r.nextAt != 0 || got.Description != "" {
			t.Fatalf("locked work row=%+v description=%q err=%v", r, got.Description, err)
		}
	})
}

func TestEnrichmentLegacyRowsUnscheduled(t *testing.T) {
	t.Parallel()
	store, _, advance := clockStore(t)
	// Rows inserted without the schedule columns get the migration defaults.
	for _, row := range [][2]string{{"legacy-pending", "pending"}, {"legacy-complete", "complete"}, {"legacy-failed", "failed"}} {
		if _, err := store.db.Exec(`INSERT INTO works (id, title, sort_title, normalized_key, enrichment_status, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, 0, 0)`, row[0], row[0], row[0], row[0], row[1]); err != nil {
			t.Fatal(err)
		}
	}
	advance(365 * 24 * time.Hour)
	pending, err := store.ListPendingEnrichment(context.Background(), 100)
	if err != nil || len(pending) != 1 || pending[0].ID != "legacy-pending" {
		t.Fatalf("pending=%+v err=%v", pending, err)
	}
	for _, id := range []string{"legacy-complete", "legacy-failed"} {
		if r := readEnrichRow(t, store, id); r.nextAt != 0 || r.attempts != 0 || r.revisits != 0 || r.status == "pending" {
			t.Fatalf("%s row=%+v", id, r)
		}
	}
}

// TestEnrichmentTargetsRequeuedEdition proves enrichment looks up the ISBN that
// triggered each requeue (attach or PATCH of the oldest edition), keeps that
// target across retries and manual refresh, and rejects stale generations.
func TestEnrichmentTargetsRequeuedEdition(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user, advance := clockStore(t)
	attach := func(isbn string) {
		t.Helper()
		advance(time.Second)
		if _, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Primer", Authors: []string{"Ann Writer"}, ISBN: isbn}); err != nil {
			t.Fatal(err)
		}
	}
	lookup := func(id, want string) PendingWork {
		t.Helper()
		p := pendingSnapshot(t, store, id)
		if p.ISBN13 != want {
			t.Fatalf("lookup ISBN = %q, want %q", p.ISBN13, want)
		}
		return p
	}
	w, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Primer", Authors: []string{"Ann Writer"}, ISBN: "9780441172719"})
	if err != nil {
		t.Fatal(err)
	}
	if committed, err := store.ApplyEnrichment(ctx, lookup(w.ID, "9780441172719"), nil, "", ""); !committed || err != nil {
		t.Fatalf("initial apply committed=%v err=%v", committed, err)
	}

	// Successive attaches each retarget; the older generation's result is stale.
	attach("9780765326355")
	first := lookup(w.ID, "9780765326355")
	attach("9780553293357")
	second := lookup(w.ID, "9780553293357")
	if committed, err := store.ApplyEnrichment(ctx, first, nil, "", ""); committed || err != nil {
		t.Fatalf("stale apply committed=%v err=%v", committed, err)
	}

	// A failed lookup retries the same target, and manual refresh keeps it.
	if committed, err := store.ApplyEnrichment(ctx, second, nil, "", "upstream 503"); !committed || err != nil {
		t.Fatalf("failed apply committed=%v err=%v", committed, err)
	}
	advance(failureBackoff[0])
	lookup(w.ID, "9780553293357")
	if err := store.QueueEnrichment(ctx, user, w.ID); err != nil {
		t.Fatal(err)
	}
	lookup(w.ID, "9780553293357")

	// PATCH edits the oldest edition, which becomes the target.
	isbn := "9780316769488"
	if _, err := store.UpdateWork(ctx, user, w.ID, UpdateWorkInput{ISBN: &isbn}); err != nil {
		t.Fatal(err)
	}
	lookup(w.ID, "9780316769488")
	var editions int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM editions WHERE work_id = ?`, w.ID).Scan(&editions); err != nil || editions != 3 {
		t.Fatalf("editions = %d err=%v, want 3", editions, err)
	}
}

// TestEnrichmentFillsLookedUpEditionPages proves candidate page counts land on
// the edition that was looked up, never on the oldest edition, and that the
// no-ISBN fallback still fills the work's only edition.
func TestEnrichmentFillsLookedUpEditionPages(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user, advance := clockStore(t)
	pagesOf := func(workID, isbn13 string) any {
		t.Helper()
		var pages any
		if err := store.db.QueryRow(`SELECT page_count FROM editions WHERE work_id = ? AND isbn13 = ?`, workID, isbn13).Scan(&pages); err != nil {
			t.Fatal(err)
		}
		return pages
	}
	hard, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Primer", Authors: []string{"Ann Writer"}, ISBN: "9780441172719", Format: "hardcover"})
	if err != nil {
		t.Fatal(err)
	}
	if committed, err := store.ApplyEnrichment(ctx, pendingSnapshot(t, store, hard.ID), nil, "", "not found"); !committed || err != nil {
		t.Fatalf("initial miss committed=%v err=%v", committed, err)
	}
	advance(time.Second)
	if _, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Primer", Authors: []string{"Ann Writer"}, ISBN: "9780765326355", Format: "paperback"}); err != nil {
		t.Fatal(err)
	}
	pages := 412
	if committed, err := store.ApplyEnrichment(ctx, pendingSnapshot(t, store, hard.ID), &CandidateBook{PageCount: &pages}, "", ""); !committed || err != nil {
		t.Fatalf("paperback apply committed=%v err=%v", committed, err)
	}
	if got := pagesOf(hard.ID, "9780765326355"); got != int64(412) {
		t.Fatalf("paperback pages = %v, want 412", got)
	}
	if got := pagesOf(hard.ID, "9780441172719"); got != nil {
		t.Fatalf("hardcover pages = %v, want NULL", got)
	}

	bare, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Untitled Zine", Publisher: "Self"})
	if err != nil {
		t.Fatal(err)
	}
	p := pendingSnapshot(t, store, bare.ID)
	if p.EditionID == "" || p.ISBN13 != "" || p.ISBN10 != "" {
		t.Fatalf("no-ISBN snapshot = %+v", p)
	}
	if committed, err := store.ApplyEnrichment(ctx, p, &CandidateBook{PageCount: &pages}, "", ""); !committed || err != nil {
		t.Fatalf("no-ISBN apply committed=%v err=%v", committed, err)
	}
	if got := pagesOf(bare.ID, ""); got != int64(412) {
		t.Fatalf("no-ISBN edition pages = %v, want 412", got)
	}
}

func TestEnrichmentReplacesOnlyPlaceholderTitle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user := catalogFixture(t)

	// Placeholder title is replaced with candidate title, keeping sort/normalized keys and FTS consistent.
	ph, err := store.CreateWork(ctx, user, CreateWorkInput{Title: ISBNPlaceholderTitle("9780441172719"), ISBN: "9780441172719"})
	if err != nil {
		t.Fatal(err)
	}
	if committed, err := store.ApplyEnrichment(ctx, pendingSnapshot(t, store, ph.ID), &CandidateBook{
		Title:   "The Dune",
		Authors: []string{"Frank Herbert"},
	}, "", ""); !committed || err != nil {
		t.Fatalf("placeholder apply committed=%v err=%v", committed, err)
	}
	var sortTitle, normKey string
	if err := store.db.QueryRow(`SELECT sort_title, normalized_key FROM works WHERE id = ?`, ph.ID).Scan(&sortTitle, &normKey); err != nil {
		t.Fatal(err)
	}
	got, err := store.GetWork(ctx, user, ph.ID)
	if err != nil || got.Title != "The Dune" || sortTitle != "dune" || normKey != "dune::frank herbert" {
		t.Fatalf("title=%q sort=%q norm=%q err=%v", got.Title, sortTitle, normKey, err)
	}
	for _, tc := range []struct {
		query string
		want  int
	}{
		{"Dune", 1},
		{"9780441172719", 1},
		{"Herbert", 1},
		{"ISBN", 0},
	} {
		_, total, err := store.ListWorks(ctx, user, ListFilter{Query: tc.query})
		if err != nil || total != tc.want {
			t.Fatalf("FTS query %q hits=%d err=%v, want %d", tc.query, total, err, tc.want)
		}
	}

	// Placeholder title with empty candidate title is preserved.
	emptyCand, err := store.CreateWork(ctx, user, CreateWorkInput{Title: ISBNPlaceholderTitle("9780553293357"), ISBN: "9780553293357"})
	if err != nil {
		t.Fatal(err)
	}
	if committed, err := store.ApplyEnrichment(ctx, pendingSnapshot(t, store, emptyCand.ID), &CandidateBook{Title: "   "}, "", ""); !committed || err != nil {
		t.Fatalf("empty candidate apply committed=%v err=%v", committed, err)
	}
	if got, err := store.GetWork(ctx, user, emptyCand.ID); err != nil || got.Title != ISBNPlaceholderTitle("9780553293357") {
		t.Fatalf("empty candidate replaced placeholder: %q err=%v", got.Title, err)
	}

	// Explicitly locked placeholder title is never replaced.
	lockedTitle := ISBNPlaceholderTitle("9780316769488")
	locked, err := store.CreateWork(ctx, user, CreateWorkInput{Title: lockedTitle, ISBN: "9780316769488"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateWork(ctx, user, locked.ID, UpdateWorkInput{Title: &lockedTitle}); err != nil {
		t.Fatal(err)
	}
	if committed, err := store.ApplyEnrichment(ctx, pendingSnapshot(t, store, locked.ID), &CandidateBook{Title: "The Catcher in the Rye"}, "", ""); !committed || err != nil {
		t.Fatalf("locked apply committed=%v err=%v", committed, err)
	}
	if got, err := store.GetWork(ctx, user, locked.ID); err != nil || got.Title != lockedTitle {
		t.Fatalf("locked placeholder changed: %q err=%v", got.Title, err)
	}

	// Real titles (even starting with "ISBN ") are never replaced.
	for _, realTitle := range []string{"Foundation", "ISBN Handbook"} {
		w, err := store.CreateWork(ctx, user, CreateWorkInput{Title: realTitle})
		if err != nil {
			t.Fatal(err)
		}
		if committed, err := store.ApplyEnrichment(ctx, pendingSnapshot(t, store, w.ID), &CandidateBook{Title: "Wrong Upstream Title"}, "", ""); !committed || err != nil {
			t.Fatalf("real title apply committed=%v err=%v", committed, err)
		}
		if got, err := store.GetWork(ctx, user, w.ID); err != nil || got.Title != realTitle {
			t.Fatalf("real title %q changed to %q err=%v", realTitle, got.Title, err)
		}
	}

	// Placeholder replacement without authors still updates sort_title and normalized_key.
	noAuthor, err := store.CreateWork(ctx, user, CreateWorkInput{Title: ISBNPlaceholderTitle("9780547928227"), ISBN: "9780547928227"})
	if err != nil {
		t.Fatal(err)
	}
	if committed, err := store.ApplyEnrichment(ctx, pendingSnapshot(t, store, noAuthor.ID), &CandidateBook{Title: "The Hobbit"}, "", ""); !committed || err != nil {
		t.Fatalf("no-author apply committed=%v err=%v", committed, err)
	}
	if err := store.db.QueryRow(`SELECT sort_title, normalized_key FROM works WHERE id = ?`, noAuthor.ID).Scan(&sortTitle, &normKey); err != nil {
		t.Fatal(err)
	}
	if sortTitle != "hobbit" || normKey != "hobbit" {
		t.Fatalf("no-author keys sort=%q norm=%q, want hobbit/hobbit", sortTitle, normKey)
	}
}

func TestApplyEnrichmentRollsBackFailedCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user := catalogFixture(t)
	w, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Rollback"})
	if err != nil {
		t.Fatal(err)
	}
	snap := queuedSnapshot(t, store, w.ID)
	if _, err := store.db.ExecContext(ctx, "ALTER TABLE works_fts RENAME TO broken_works_fts"); err != nil {
		t.Fatal(err)
	}
	committed, err := store.ApplyEnrichment(ctx, snap, &CandidateBook{Description: "Lost"}, "", "")
	if committed || err == nil {
		t.Fatalf("committed=%v err=%v, want failure", committed, err)
	}
	var status, desc string
	var attempts int
	if err := store.db.QueryRowContext(ctx, `SELECT enrichment_status, description, enrichment_attempts FROM works WHERE id = ?`, w.ID).
		Scan(&status, &desc, &attempts); err != nil {
		t.Fatal(err)
	}
	if status != "pending" || desc != "" || attempts != 0 {
		t.Fatalf("rolled-back claim persisted: status=%q desc=%q attempts=%d", status, desc, attempts)
	}
}

func TestPendingWorkASIN(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user := catalogFixture(t)
	w, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Primer", ISBN: "9780441172719"})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []struct {
		id, asin string
		created  int64
	}{{"old-bad", "b00bad", 1}, {"new-good", " b00abc1234 ", 1 << 50}} {
		if _, err := store.db.Exec(`INSERT INTO editions (id, work_id, asin, created_at) VALUES (?, ?, ?, ?)`, e.id, w.ID, e.asin, e.created); err != nil {
			t.Fatal(err)
		}
	}
	if p := pendingSnapshot(t, store, w.ID); p.ASIN != "B00ABC1234" {
		t.Fatalf("ASIN = %q, want newer valid B00ABC1234", p.ASIN)
	}
	if _, err := store.db.Exec(`UPDATE editions SET asin = 'B0LOOKUP12' WHERE work_id = ? AND isbn13 != ''`, w.ID); err != nil {
		t.Fatal(err)
	}
	if p := pendingSnapshot(t, store, w.ID); p.ASIN != "B0LOOKUP12" {
		t.Fatalf("ASIN = %q, want lookup edition B0LOOKUP12", p.ASIN)
	}
}

func TestQueueHardcoverSeriesBackfill(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user := catalogFixture(t)
	complete := func(in CreateWorkInput, sql string) string {
		t.Helper()
		w, err := store.CreateWork(ctx, user, in)
		if err != nil {
			t.Fatal(err)
		}
		if committed, err := store.ApplyEnrichment(ctx, pendingSnapshot(t, store, w.ID), nil, "", ""); !committed || err != nil {
			t.Fatalf("complete committed=%v err=%v", committed, err)
		}
		if sql != "" {
			if _, err := store.db.Exec(sql, w.ID); err != nil {
				t.Fatal(err)
			}
		}
		return w.ID
	}
	eligible := complete(CreateWorkInput{Title: "Standalone"}, `UPDATE works SET enrichment_attempts = 1, enrichment_error = 'old', enrichment_revisits = 2, enrichment_next_at = 1 << 50 WHERE id = ?`)
	others := []string{
		complete(CreateWorkInput{Title: "Dune", SeriesName: "Dune"}, ""),
		complete(CreateWorkInput{Title: "Marked"}, `UPDATE works SET hardcover_series_checked = 1 WHERE id = ?`),
		complete(CreateWorkInput{Title: "Locked"}, `UPDATE works SET metadata_overrides_json = '["series"]' WHERE id = ?`),
		complete(CreateWorkInput{Title: "Manual"}, `UPDATE works SET enrichment_status = 'manual' WHERE id = ?`),
		complete(CreateWorkInput{Title: "Failed"}, `UPDATE works SET enrichment_status = 'failed' WHERE id = ?`),
		complete(CreateWorkInput{Title: "Pending"}, `UPDATE works SET enrichment_status = 'pending' WHERE id = ?`),
	}
	cleared := complete(CreateWorkInput{Title: "Cleared", SeriesName: "Gone"}, "")
	if _, err := store.UpdateWork(ctx, user, cleared, UpdateWorkInput{ClearSeries: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`UPDATE works SET enrichment_status = 'complete' WHERE id = ?`, cleared); err != nil {
		t.Fatal(err)
	}
	others = append(others, cleared)

	before := readEnrichRow(t, store, eligible)
	othersBefore := map[string]enrichRow{}
	for _, id := range others {
		othersBefore[id] = readEnrichRow(t, store, id)
	}
	if n, err := store.QueueHardcoverSeriesBackfill(ctx); n != 1 || err != nil {
		t.Fatalf("backfill n=%d err=%v, want 1", n, err)
	}
	want := enrichRow{status: "pending", revisits: 2, generation: before.generation + 1}
	if got := readEnrichRow(t, store, eligible); got != want {
		t.Fatalf("requeued row = %+v, want %+v", got, want)
	}
	for _, id := range others {
		if got := readEnrichRow(t, store, id); got != othersBefore[id] {
			t.Fatalf("ineligible work %s changed: %+v -> %+v", id, othersBefore[id], got)
		}
	}
	if n, err := store.QueueHardcoverSeriesBackfill(ctx); n != 0 || err != nil {
		t.Fatalf("second backfill n=%d err=%v, want 0", n, err)
	}
	if committed, err := store.ApplyEnrichment(ctx, pendingSnapshot(t, store, eligible), nil, "", ""); !committed || err != nil {
		t.Fatalf("requeued apply committed=%v err=%v", committed, err)
	}
	if n, err := store.QueueHardcoverSeriesBackfill(ctx); n != 0 || err != nil {
		t.Fatalf("backfill after completed run n=%d err=%v, want 0", n, err)
	}
}

func readTagIndexState(t *testing.T, store *Store, id string) (status string, updatedAt int64) {
	t.Helper()
	if err := store.db.QueryRow(`SELECT index_tags_status, index_tags_updated_at FROM works WHERE id = ?`, id).
		Scan(&status, &updatedAt); err != nil {
		t.Fatal(err)
	}
	return status, updatedAt
}

func assertFailedRetry(t *testing.T, store *Store, id, wantErr string, wantAttempts int, wantNextAt int64) {
	t.Helper()
	r := readEnrichRow(t, store, id)
	if r.status != "failed" || r.err != wantErr || r.attempts != wantAttempts || r.nextAt != wantNextAt {
		t.Fatalf("work %s enrich row = %+v, want failed/%q attempts=%d nextAt=%d", id, r, wantErr, wantAttempts, wantNextAt)
	}
}

func TestApplyEnrichmentPartialCandidateQueuesAndRefreshesTagIndexing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user, advance := clockStore(t)
	enableLLM(t, store, true)
	wantNextAt := store.now().Add(failureBackoff[0]).UnixMilli()

	// Placeholder ISBN work becomes auto-indexable when a partial candidate replaces its title despite a provider error.
	ph, err := store.CreateWork(ctx, user, CreateWorkInput{Title: ISBNPlaceholderTitle("9780441172719"), ISBN: "9780441172719"})
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := readTagIndexState(t, store, ph.ID); st != "" {
		t.Fatalf("placeholder initial index_tags_status = %q, want empty", st)
	}
	cand := &CandidateBook{Title: "Dune", Authors: []string{"Frank Herbert"}, Description: "Desert planet.", Genres: []string{"Adventure"}}
	if committed, err := store.ApplyEnrichment(ctx, pendingSnapshot(t, store, ph.ID), cand, "", "hardcover 503"); !committed || err != nil {
		t.Fatalf("partial placeholder apply committed=%v err=%v", committed, err)
	}
	assertFailedRetry(t, store, ph.ID, "hardcover 503", 1, wantNextAt)
	jobs, err := store.ListPendingWorkTagIndexing(ctx, 10, false)
	if err != nil || len(jobs) != 1 || jobs[0].WorkID != ph.ID {
		t.Fatalf("pending tag jobs = %+v err=%v, want %s", jobs, err, ph.ID)
	}
	if p := jobs[0].Prompt(); p.Title != "Dune" || p.Description != "Desert planet." || !reflect.DeepEqual(p.Authors, []string{"Frank Herbert"}) {
		t.Fatalf("enriched tag prompt = %+v", p)
	}
	if committed, err := store.ApplyWorkIndexTags(ctx, jobs[0], []string{"desert planet"}); !committed || err != nil {
		t.Fatalf("apply initial tags committed=%v err=%v", committed, err)
	}

	// An identical candidate on the scheduled retry leaves completed tags alone,
	// including when the candidate supplies the same normalized genres.
	_, revBefore := readTagIndexState(t, store, ph.ID)
	advance(failureBackoff[0])
	if committed, err := store.ApplyEnrichment(ctx, pendingSnapshot(t, store, ph.ID), cand, "", "hardcover 503"); !committed || err != nil {
		t.Fatalf("unchanged retry committed=%v err=%v", committed, err)
	}
	assertFailedRetry(t, store, ph.ID, "hardcover 503", 2, store.now().Add(failureBackoff[1]).UnixMilli())
	if st, rev := readTagIndexState(t, store, ph.ID); st != "complete" || rev != revBefore {
		t.Fatalf("unchanged candidate reset tags: status=%q rev=%d want complete/%d", st, rev, revBefore)
	}
	wantNextAt = store.now().Add(failureBackoff[0]).UnixMilli()

	// Partial candidate on an already-indexed work refreshes tag indexing and supersedes an in-flight job on a frozen clock.
	if err := store.QueueEnrichment(ctx, user, ph.ID); err != nil {
		t.Fatal(err)
	}
	if committed, err := store.ApplyEnrichment(ctx, pendingSnapshot(t, store, ph.ID), &CandidateBook{Genres: []string{"Science Fiction"}}, "", "hardcover timeout"); !committed || err != nil {
		t.Fatalf("refresh apply committed=%v err=%v", committed, err)
	}
	assertFailedRetry(t, store, ph.ID, "hardcover timeout", 1, wantNextAt)
	jobs, err = store.ListPendingWorkTagIndexing(ctx, 10, false)
	if err != nil || len(jobs) != 1 || jobs[0].WorkID != ph.ID || !reflect.DeepEqual(jobs[0].Genres, []string{"Science Fiction"}) {
		t.Fatalf("refreshed tag jobs = %+v err=%v", jobs, err)
	}
	staleJob := jobs[0]
	if err := store.QueueEnrichment(ctx, user, ph.ID); err != nil {
		t.Fatal(err)
	}
	if committed, err := store.ApplyEnrichment(ctx, pendingSnapshot(t, store, ph.ID), &CandidateBook{SeriesName: "Dune"}, "", "hardcover timeout"); !committed || err != nil {
		t.Fatalf("supersede apply committed=%v err=%v", committed, err)
	}
	if committed, err := store.ApplyWorkIndexTags(ctx, staleJob, []string{"stale tag"}); committed || err != nil {
		t.Fatalf("stale tag job committed=%v err=%v, want superseded", committed, err)
	}

	// Manual index_tags override is still respected on partial candidate failures.
	manual := []string{"hand picked"}
	if _, err := store.UpdateWork(ctx, user, ph.ID, UpdateWorkInput{IndexTags: &manual}); err != nil {
		t.Fatal(err)
	}
	if err := store.QueueEnrichment(ctx, user, ph.ID); err != nil {
		t.Fatal(err)
	}
	if committed, err := store.ApplyEnrichment(ctx, pendingSnapshot(t, store, ph.ID), &CandidateBook{Description: "Updated"}, "", "hardcover 503"); !committed || err != nil {
		t.Fatalf("locked partial apply committed=%v err=%v", committed, err)
	}
	if jobs, err := store.ListPendingWorkTagIndexing(ctx, 10, false); err != nil || len(jobs) != 0 {
		t.Fatalf("locked work queued: %+v err=%v", jobs, err)
	}
}

func TestApplyEnrichmentPartialCoverTagIndexingHandoff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user, _ := clockStore(t)
	wantNextAt := store.now().Add(failureBackoff[0]).UnixMilli()

	// Seed one already-indexed work (auto, not overridden) and one unindexed work.
	enableLLM(t, store, true)
	indexed, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Cover Keeps Existing"})
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := store.ListPendingWorkTagIndexing(ctx, 10, false)
	if err != nil || len(jobs) != 1 || jobs[0].WorkID != indexed.ID {
		t.Fatalf("setup jobs = %+v err=%v", jobs, err)
	}
	if committed, err := store.ApplyWorkIndexTags(ctx, jobs[0], []string{"existing"}); !committed || err != nil {
		t.Fatalf("seed tags committed=%v err=%v", committed, err)
	}
	_, revBefore := readTagIndexState(t, store, indexed.ID)

	enableLLM(t, store, false)
	unindexed, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Cover Queues"})
	if err != nil {
		t.Fatal(err)
	}
	enableLLM(t, store, true)

	// Cover-only partial failure queues the unindexed work and preserves failed retry outcome.
	if committed, err := store.ApplyEnrichment(ctx, pendingSnapshot(t, store, unindexed.ID), nil, "unindexed.png", "hardcover 503"); !committed || err != nil {
		t.Fatalf("cover-only unindexed apply committed=%v err=%v", committed, err)
	}
	assertFailedRetry(t, store, unindexed.ID, "hardcover 503", 1, wantNextAt)
	if st, _ := readTagIndexState(t, store, unindexed.ID); st != "pending" {
		t.Fatalf("unindexed cover-only status = %q, want pending", st)
	}

	// A newly persisted cover also refreshes an already-indexed work.
	if committed, err := store.ApplyEnrichment(ctx, pendingSnapshot(t, store, indexed.ID), nil, "indexed.png", "hardcover 503"); !committed || err != nil {
		t.Fatalf("cover-only indexed apply committed=%v err=%v", committed, err)
	}
	assertFailedRetry(t, store, indexed.ID, "hardcover 503", 1, wantNextAt)
	if st, rev := readTagIndexState(t, store, indexed.ID); st != "pending" || rev <= revBefore {
		t.Fatalf("indexed cover-only status=%q rev=%d, want pending and revision > %d", st, rev, revBefore)
	}
}

func TestApplyEnrichmentNoHandoffOnDataFreeStaleOrRolledBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user, _ := clockStore(t)
	wantNextAt := store.now().Add(failureBackoff[0]).UnixMilli()

	// Create works before enabling LLM so they start unindexed (status "").
	noData, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "No Data Failure"})
	if err != nil {
		t.Fatal(err)
	}
	staleWork, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Stale Target"})
	if err != nil {
		t.Fatal(err)
	}
	successWork, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Success Empty"})
	if err != nil {
		t.Fatal(err)
	}
	oldSnap := pendingSnapshot(t, store, staleWork.ID)
	if err := store.QueueEnrichment(ctx, user, staleWork.ID); err != nil {
		t.Fatal(err)
	}
	enableLLM(t, store, true)

	// Data-free failure preserves retry scheduling without queueing tag indexing.
	if committed, err := store.ApplyEnrichment(ctx, pendingSnapshot(t, store, noData.ID), nil, "", "upstream 503"); !committed || err != nil {
		t.Fatalf("no-data failure committed=%v err=%v", committed, err)
	}
	assertFailedRetry(t, store, noData.ID, "upstream 503", 1, wantNextAt)
	if st, _ := readTagIndexState(t, store, noData.ID); st != "" {
		t.Fatalf("no-data failure queued tag indexing: status=%q", st)
	}

	// Stale generation partial result does not commit or queue tag indexing.
	if committed, err := store.ApplyEnrichment(ctx, oldSnap, &CandidateBook{Description: "Stale"}, "stale.png", "hardcover 503"); committed || err != nil {
		t.Fatalf("stale partial apply committed=%v err=%v, want no-op", committed, err)
	}
	if st, _ := readTagIndexState(t, store, staleWork.ID); st != "" {
		t.Fatalf("stale partial apply queued tag indexing: status=%q", st)
	}

	// Data-free success still queues eligible unindexed work (existing success behavior).
	if committed, err := store.ApplyEnrichment(ctx, pendingSnapshot(t, store, successWork.ID), nil, "", ""); !committed || err != nil {
		t.Fatalf("data-free success committed=%v err=%v", committed, err)
	}
	if st, _ := readTagIndexState(t, store, successWork.ID); st != "pending" {
		t.Fatalf("data-free success tag status = %q, want pending", st)
	}

	// Rolled-back partial failure leaves enrichment pending and produces no tag handoff.
	rbWork, err := store.CreateWork(ctx, user, CreateWorkInput{Title: ISBNPlaceholderTitle("9780553293357"), ISBN: "9780553293357"})
	if err != nil {
		t.Fatal(err)
	}
	rbSnap := pendingSnapshot(t, store, rbWork.ID)
	if _, err := store.db.ExecContext(ctx, "ALTER TABLE works_fts RENAME TO broken_works_fts"); err != nil {
		t.Fatal(err)
	}
	if committed, err := store.ApplyEnrichment(ctx, rbSnap, &CandidateBook{Title: "Foundation", Description: "Lost"}, "", "hardcover 503"); committed || err == nil {
		t.Fatalf("rolled-back partial apply committed=%v err=%v, want error", committed, err)
	}
	if r := readEnrichRow(t, store, rbWork.ID); r.status != "pending" || r.attempts != 0 {
		t.Fatalf("rolled-back enrich row = %+v, want pending/0", r)
	}
	if st, _ := readTagIndexState(t, store, rbWork.ID); st != "" {
		t.Fatalf("rolled-back partial apply queued tag indexing: status=%q", st)
	}
}
