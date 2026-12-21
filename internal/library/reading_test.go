package library

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestAddReadRunEditionOwnership(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user := catalogFixture(t)

	workA, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Work A", ISBN: "9780441172719", Status: "tbr"})
	if err != nil {
		t.Fatal(err)
	}
	workB, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Work B", ISBN: "9780441013593"})
	if err != nil {
		t.Fatal(err)
	}
	edA := workA.Editions[0].ID
	edB := workB.Editions[0].ID

	if err := store.AddToUpNext(ctx, user, workA.ID, nil); err != nil {
		t.Fatal(err)
	}

	assertUnchanged := func() {
		t.Helper()
		d, err := store.GetWork(ctx, user, workA.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(d.ReadRuns) != 0 {
			t.Fatalf("expected 0 read runs, got %+v", d.ReadRuns)
		}
		if d.UserBook.Status != "tbr" {
			t.Fatalf("status mutated to %q, want tbr", d.UserBook.Status)
		}
		if d.UpNextPosition == nil || *d.UpNextPosition != 1 {
			t.Fatalf("workA evicted from Up Next: pos=%v", d.UpNextPosition)
		}
	}

	for _, badEd := range []string{edB, "missing-edition", "  missing-edition  "} {
		run, err := store.AddReadRun(ctx, user, workA.ID, ReadRunInput{EditionID: badEd, Status: "finished"})
		if !errors.Is(err, ErrInvalidInput) || run != nil {
			t.Fatalf("AddReadRun(%q) = (%+v, %v), want ErrInvalidInput", badEd, run, err)
		}
		assertUnchanged()
	}

	// Blank/whitespace edition succeeds and stays empty.
	blankRun, err := store.AddReadRun(ctx, user, workA.ID, ReadRunInput{
		EditionID: "   ", Status: "dnf", Source: "storygraph", SourceKey: "sg-blank",
	})
	if err != nil {
		t.Fatalf("AddReadRun(blank edition): %v", err)
	}
	if blankRun.EditionID != "" {
		t.Fatalf("blank edition stored as %q, want empty", blankRun.EditionID)
	}

	// Matching edition succeeds (with whitespace trimmed), updates status, and evicts Up Next.
	validRun, err := store.AddReadRun(ctx, user, workA.ID, ReadRunInput{
		EditionID: " " + edA + " ", Status: "finished", FinishedAt: "2026-02-01",
	})
	if err != nil {
		t.Fatalf("AddReadRun(valid edition): %v", err)
	}
	if validRun.EditionID != edA {
		t.Fatalf("valid edition = %q, want %q", validRun.EditionID, edA)
	}
	d, err := store.GetWork(ctx, user, workA.ID)
	if err != nil {
		t.Fatal(err)
	}
	if d.UserBook.Status != "read" || d.UpNextPosition != nil || len(d.ReadRuns) != 2 {
		t.Fatalf("post-valid state: status=%q pos=%v runs=%+v", d.UserBook.Status, d.UpNextPosition, d.ReadRuns)
	}
}

func TestUpdateReadRunPatchSemantics(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, alice, bob := audiobookFixture(t)

	work, err := store.CreateWork(ctx, alice, CreateWorkInput{Title: "Patch Work", ISBN: "9780441172719"})
	if err != nil {
		t.Fatal(err)
	}
	edID := work.Editions[0].ID
	pages := 320
	dur := 18000
	created, err := store.AddReadRun(ctx, alice, work.ID, ReadRunInput{
		EditionID:       edID,
		Format:          "audiobook",
		Status:          "finished",
		StartedAt:       "2026-01-01",
		FinishedAt:      "2026-01-10",
		PagesRead:       &pages,
		DurationSeconds: &dur,
		Source:          "manual",
		SourceKey:       "sk-1",
	})
	if err != nil {
		t.Fatal(err)
	}

	assertMatchesStored := func(got *ReadRun) {
		t.Helper()
		d, err := store.GetWork(ctx, alice, work.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(d.ReadRuns) != 1 {
			t.Fatalf("expected 1 run, got %d", len(d.ReadRuns))
		}
		if !reflect.DeepEqual(*got, d.ReadRuns[0]) {
			t.Fatalf("returned run %+v != stored run %+v", *got, d.ReadRuns[0])
		}
	}

	// Status-only PATCH preserves edition, format, dates, metrics, source, source_key.
	got, err := store.UpdateReadRun(ctx, alice, created.ID, ReadRunPatch{Status: "dnf"})
	if err != nil {
		t.Fatal(err)
	}
	want := *created
	want.Status = "dnf"
	if !reflect.DeepEqual(*got, want) {
		t.Fatalf("status-only PATCH = %+v, want %+v", *got, want)
	}
	assertMatchesStored(got)

	// Format-only PATCH normalizes format and preserves everything else.
	got, err = store.UpdateReadRun(ctx, alice, created.ID, ReadRunPatch{Format: "Hardcover"})
	if err != nil {
		t.Fatal(err)
	}
	want.Format = "hardcover"
	if !reflect.DeepEqual(*got, want) {
		t.Fatalf("format PATCH = %+v, want %+v", *got, want)
	}
	assertMatchesStored(got)

	// Zero values persist as non-nil 0 pointers.
	zero := 0
	got, err = store.UpdateReadRun(ctx, alice, created.ID, ReadRunPatch{
		PagesRead:       OptionalInt{Set: true, Value: &zero},
		DurationSeconds: OptionalInt{Set: true, Value: &zero},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.PagesRead == nil || *got.PagesRead != 0 || got.DurationSeconds == nil || *got.DurationSeconds != 0 {
		t.Fatalf("zero PATCH lost zero values: %+v", got)
	}
	assertMatchesStored(got)

	// Empty strings clear dates; explicit Set=true, Value=nil clears metrics.
	empty := ""
	spaces := "  "
	got, err = store.UpdateReadRun(ctx, alice, created.ID, ReadRunPatch{
		StartedAt:       &empty,
		FinishedAt:      &spaces,
		PagesRead:       OptionalInt{Set: true, Value: nil},
		DurationSeconds: OptionalInt{Set: true, Value: nil},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.StartedAt != "" || got.FinishedAt != "" || got.PagesRead != nil || got.DurationSeconds != nil {
		t.Fatalf("clear PATCH did not clear fields: %+v", got)
	}
	if got.EditionID != edID || got.Status != "dnf" || got.Format != "hardcover" || got.Source != "manual" || got.SourceKey != "sk-1" {
		t.Fatalf("clear PATCH altered preserved fields: %+v", got)
	}
	assertMatchesStored(got)

	// Empty PATCH preserves everything.
	before := *got
	got, err = store.UpdateReadRun(ctx, alice, created.ID, ReadRunPatch{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*got, before) {
		t.Fatalf("empty PATCH changed run: %+v -> %+v", before, *got)
	}

	// Unauthorized edit and invalid status fail without mutating stored run.
	if _, err := store.UpdateReadRun(ctx, bob, created.ID, ReadRunPatch{Status: "reading"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob UpdateReadRun = %v, want ErrNotFound", err)
	}
	if _, err := store.UpdateReadRun(ctx, alice, created.ID, ReadRunPatch{Status: "bogus"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid status UpdateReadRun = %v, want ErrInvalidInput", err)
	}
	assertMatchesStored(&before)
}
