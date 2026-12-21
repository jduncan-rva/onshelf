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
	if err := store.QueueEnrichment(context.Background(), id); err != nil {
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
			} else if err := store.QueueEnrichment(ctx, w.ID); err != nil {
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
				if _, err := store.GetCoverPath(ctx, w.ID); !errors.Is(err, ErrNotFound) {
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
			if _, err := store.GetCoverPath(ctx, w.ID); !errors.Is(err, ErrNotFound) {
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
				if _, err := store.GetCoverPath(ctx, w.ID); err == nil || errors.Is(err, ErrNotFound) {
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
	coversDir := store.CoversDir()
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

	if _, err := store.GetCoverPath(ctx, "missing-work"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing work err=%v", err)
	}
	for _, stored := range []string{"ok.png", "nested/ok.png", "../covers/ok.png"} {
		setCover(stored)
		got, err := store.GetCoverPath(ctx, w.ID)
		if err != nil || got != validCover {
			t.Fatalf("stored=%q got=%q want=%q err=%v", stored, got, validCover, err)
		}
	}
	for _, stored := range []string{
		"", ".", "..", "/", "///", "a/..", "a/.",
		"missing.png", "../outside.png", "subdir", "escape.png", "escape-dir",
	} {
		setCover(stored)
		if got, err := store.GetCoverPath(ctx, w.ID); !errors.Is(err, ErrNotFound) {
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
	if _, err := badStore.GetCoverPath(ctx, w.ID); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("stat error got=%v, want non-ErrNotFound error", err)
	}
}

func TestApplyEnrichmentCoverAndDeletedTarget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user := catalogFixture(t)
	if err := os.MkdirAll(store.CoversDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.CoversDir(), "cover.png"), []byte("img"), 0o644); err != nil {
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
	gotPath, err := store.GetCoverPath(ctx, w.ID)
	if err != nil || gotPath != filepath.Join(store.CoversDir(), "cover.png") {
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
	if err := store.QueueEnrichment(ctx, "missing-work"); !errors.Is(err, ErrNotFound) {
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
	if err := store.QueueEnrichment(ctx, w.ID); err != nil {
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
