package library

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestWorkLimitPreservesExistingWorks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, user, _ := audiobookFixture(t)
	s.SetMaxWorks(2)
	first := mustCreateWork(t, ctx, s, user, CreateWorkInput{Title: "First"})
	second := mustCreateWork(t, ctx, s, user, CreateWorkInput{Title: "Second"})
	for _, max := range []int{2, 1} {
		s.SetMaxWorks(max)
		if _, err := s.CreateWork(ctx, user, CreateWorkInput{Title: "Denied"}); !errors.Is(err, ErrWorkLimit) {
			t.Fatalf("create with limit %d: %v, want ErrWorkLimit", max, err)
		}
		matched := mustCreateWork(t, ctx, s, user, CreateWorkInput{Title: "Second"})
		if matched.ID != second.ID {
			t.Fatalf("matched work = %s, want %s", matched.ID, second.ID)
		}
		if _, err := s.GetWork(ctx, user, first.ID); err != nil {
			t.Fatalf("read existing work with limit %d: %v", max, err)
		}
	}
	if n := countQuery(t, s, "SELECT COUNT(*) FROM works"); n != 2 {
		t.Fatalf("work count = %d, want 2", n)
	}
}

func TestWorkLimitConcurrentCreates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, user, _ := audiobookFixture(t)
	const requests, max = 8, 3
	s.SetMaxWorks(max)
	start := make(chan struct{})
	results := make(chan error, requests)
	for i := range requests {
		go func() {
			<-start
			_, err := s.CreateWork(ctx, user, CreateWorkInput{Title: fmt.Sprintf("Work %d", i)})
			results <- err
		}()
	}
	close(start)
	admitted := 0
	for range requests {
		err := <-results
		switch {
		case err == nil:
			admitted++
		case !errors.Is(err, ErrWorkLimit):
			t.Errorf("concurrent create: %v", err)
		}
	}
	if n := countQuery(t, s, "SELECT COUNT(*) FROM works"); admitted != max || n != max {
		t.Fatalf("admitted %d, stored %d, want %d each", admitted, n, max)
	}
}

func TestWorkLimitAudiobookInventoryCommitsMatchesAndPrunes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, user, _ := audiobookFixture(t)
	const server = "https://abs.example"
	linkABSConnection(t, s, user, server, []byte("token"))
	stale := AudiobookInventoryItem{Title: "Stale", ItemURL: server + "/item/stale"}
	if _, err := s.ReconcileAudiobookInventory(ctx, user, server, []AudiobookInventoryItem{stale}); err != nil {
		t.Fatal(err)
	}
	existing := mustCreateWork(t, ctx, s, user, CreateWorkInput{Title: "Existing"})
	s.SetMaxWorks(2)
	items := []AudiobookInventoryItem{
		{Title: "Denied", ItemURL: server + "/item/denied"},
		{Title: "Existing", ItemURL: server + "/item/existing"},
	}
	changed, err := s.ReconcileAudiobookInventory(ctx, user, server, items)
	if !changed || !errors.Is(err, ErrWorkLimit) {
		t.Fatalf("reconcile: changed=%v err=%v, want committed changes and ErrWorkLimit", changed, err)
	}
	got, err := s.GetWork(ctx, user, existing.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Copies) != 1 || got.Copies[0].AudiobookshelfURL != items[1].ItemURL {
		t.Fatalf("matched work copies = %+v", got.Copies)
	}
	if n := countQuery(t, s, "SELECT COUNT(*) FROM copies"); n != 1 {
		t.Fatalf("copy count = %d, want only matched copy", n)
	}
	if n := countQuery(t, s, "SELECT COUNT(*) FROM works"); n != 2 {
		t.Fatalf("work count = %d, want 2", n)
	}
	if err := s.UpsertAudiobookRun(ctx, user, AudiobookRunInput{Title: "Denied", SourceKey: "denied", Status: "reading"}); !errors.Is(err, ErrWorkLimit) {
		t.Fatalf("upsert run for new work: %v, want ErrWorkLimit", err)
	}
	if err := s.UpsertAudiobookRun(ctx, user, AudiobookRunInput{Title: "Existing", SourceKey: "existing", Status: "reading"}); err != nil {
		t.Fatalf("upsert run for existing work: %v", err)
	}
}
