package library

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

type goodreadsRunRow struct {
	ID         string
	Status     string
	FinishedAt string
	Source     string
	SourceKey  string
	CreatedAt  int64
}

func listGoodreadsRunRows(t *testing.T, store *Store, userID, workID string) []goodreadsRunRow {
	t.Helper()
	rows, err := store.db.QueryContext(context.Background(), `
		SELECT id, status, finished_at, source, source_key, created_at
		FROM read_runs WHERE user_id = ? AND work_id = ? ORDER BY id
	`, userID, workID)
	if err != nil {
		t.Fatalf("query read runs: %v", err)
	}
	defer func() { _ = rows.Close() }()

	var out []goodreadsRunRow
	for rows.Next() {
		var r goodreadsRunRow
		if err := rows.Scan(&r.ID, &r.Status, &r.FinishedAt, &r.Source, &r.SourceKey, &r.CreatedAt); err != nil {
			t.Fatalf("scan read run: %v", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate read runs: %v", err)
	}
	return out
}

func TestReconcileGoodreadsRunsEmptyRequestIsNoop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, userID, c, _ := copiesFixture(t)
	workID := c.WorkID

	if _, err := store.ReconcileGoodreadsRuns(ctx, userID, workID, []ReadRunInput{{SourceKey: "gr-1", FinishedAt: "2026-01-05"}}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	before := listGoodreadsRunRows(t, store, userID, workID)
	if len(before) != 1 {
		t.Fatalf("seed rows = %d, want 1", len(before))
	}

	n, err := store.ReconcileGoodreadsRuns(ctx, userID, workID, nil)
	if err != nil {
		t.Fatalf("reconcile empty: %v", err)
	}
	if n != 0 {
		t.Fatalf("inserted = %d, want 0", n)
	}
	if after := listGoodreadsRunRows(t, store, userID, workID); !reflect.DeepEqual(before, after) {
		t.Fatalf("rows changed on empty request:\nbefore=%+v\nafter=%+v", before, after)
	}
}

func TestReconcileGoodreadsRunsDefaultsBlankStatusToFinished(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, userID, c, _ := copiesFixture(t)
	workID := c.WorkID

	n, err := store.ReconcileGoodreadsRuns(ctx, userID, workID, []ReadRunInput{
		{Status: "   ", SourceKey: "gr-blank", FinishedAt: "2026-03-01"},
	})
	if err != nil {
		t.Fatalf("reconcile blank status: %v", err)
	}
	if n != 1 {
		t.Fatalf("inserted = %d, want 1", n)
	}
	rows := listGoodreadsRunRows(t, store, userID, workID)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	got := rows[0]
	if got.Status != "finished" || got.FinishedAt != "2026-03-01" || got.Source != "goodreads" || got.SourceKey != "gr-blank" {
		t.Fatalf("row = %+v, want finished goodreads run keyed gr-blank dated 2026-03-01", got)
	}
}

func TestReconcileGoodreadsRunsRejectsInvalidSnapshotsBeforeMutation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   []ReadRunInput
	}{
		{
			name: "reading status",
			in: []ReadRunInput{
				{SourceKey: "gr-3"},
				{SourceKey: "gr-4", Status: "reading"},
			},
		},
		{
			name: "dnf status",
			in: []ReadRunInput{
				{SourceKey: "gr-3"},
				{SourceKey: "gr-4", Status: "dnf"},
			},
		},
		{
			name: "blank source key",
			in: []ReadRunInput{
				{SourceKey: "gr-3"},
				{SourceKey: "   "},
			},
		},
		{
			name: "multiple dated runs",
			in: []ReadRunInput{
				{SourceKey: "gr-1", FinishedAt: "2026-02-01"},
				{SourceKey: "gr-3", FinishedAt: "2026-03-01"},
				{SourceKey: "gr-4", FinishedAt: "2026-04-01"},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			store, userID, c, _ := copiesFixture(t)
			workID := c.WorkID

			if _, err := store.ReconcileGoodreadsRuns(ctx, userID, workID, []ReadRunInput{
				{SourceKey: "gr-1", FinishedAt: "2026-01-05"},
				{SourceKey: "gr-2"},
			}); err != nil {
				t.Fatalf("seed: %v", err)
			}
			before := listGoodreadsRunRows(t, store, userID, workID)
			if len(before) != 2 {
				t.Fatalf("seed rows = %d, want 2", len(before))
			}

			n, err := store.ReconcileGoodreadsRuns(ctx, userID, workID, tc.in)
			if !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("err = %v, want ErrInvalidInput", err)
			}
			if n != 0 {
				t.Fatalf("inserted = %d, want 0", n)
			}
			if after := listGoodreadsRunRows(t, store, userID, workID); !reflect.DeepEqual(before, after) {
				t.Fatalf("rows changed on rejected snapshot:\nbefore=%+v\nafter=%+v", before, after)
			}
		})
	}
}
