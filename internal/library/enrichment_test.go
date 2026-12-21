package library

import (
	"context"
	"errors"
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
				if err := store.ApplyEnrichment(ctx, old, result.candidate, result.cover, result.failure); err != nil {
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
			if err := store.ApplyEnrichment(ctx, fresh, &CandidateBook{Description: "Fresh", Authors: []string{"Freshwriter"}}, "", ""); err != nil {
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
