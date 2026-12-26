package library

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"testing"
	"time"
)

func TestNormalizeEmbeddingRejectsInvalidVectors(t *testing.T) {
	t.Parallel()
	v, err := NormalizeEmbedding([]float32{3, 4})
	if err != nil || math.Abs(float64(v[0])-0.6) > 1e-6 || math.Abs(float64(v[1])-0.8) > 1e-6 {
		t.Fatalf("normalize = %v, %v", v, err)
	}
	nan := float32(math.NaN())
	for name, bad := range map[string][]float32{
		"empty": {}, "zero": {0, 0}, "nan": {1, nan}, "too long": make([]float32, MaxEmbeddingDims+1),
	} {
		if _, err := NormalizeEmbedding(bad); !errors.Is(err, ErrInvalidEmbedding) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestWorkEmbeddingRetryBackoffGiveUpAndReset(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user, advance := clockStore(t)
	w, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Dune", Authors: []string{"Frank Herbert"}})
	if err != nil {
		t.Fatal(err)
	}
	// ISBN placeholder works wait for enrichment instead of embedding junk text.
	if _, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "ISBN 9780441172719"}); err != nil {
		t.Fatal(err)
	}
	pending := func() []EmbeddingJob {
		t.Helper()
		jobs, err := store.ListWorkEmbeddingJobs(ctx, "m", 0)
		if err != nil {
			t.Fatal(err)
		}
		return jobs
	}
	jobs := pending()
	if len(jobs) != 1 || jobs[0].WorkID != w.ID || jobs[0].Text != "Title: Dune\nAuthors: Frank Herbert" {
		t.Fatalf("jobs = %+v", jobs)
	}
	for i, wait := range failureBackoff {
		if err := store.FailWorkEmbeddings(ctx, "m", jobs, "embedding server request failed (HTTP 503)"); err != nil {
			t.Fatal(err)
		}
		advance(wait - time.Millisecond)
		if len(pending()) != 0 {
			t.Fatalf("failure %d: due before backoff elapsed", i+1)
		}
		advance(time.Millisecond)
		if len(pending()) != 1 {
			t.Fatalf("failure %d: not due after backoff", i+1)
		}
	}
	if err := store.FailWorkEmbeddings(ctx, "m", jobs, "still failing"); err != nil {
		t.Fatal(err)
	}
	advance(365 * 24 * time.Hour)
	if len(pending()) != 0 {
		t.Fatal("given-up work was retried")
	}
	// A model change still re-embeds a given-up work; a backfill reset retries it.
	if jobs, err := store.ListWorkEmbeddingJobs(ctx, "other", 0); err != nil || len(jobs) != 1 {
		t.Fatalf("new model jobs = %d, %v", len(jobs), err)
	}
	if n, err := store.ResetWorkEmbeddingFailures(ctx); err != nil || n != 1 {
		t.Fatalf("reset = %d, %v", n, err)
	}
	jobs = pending()
	if len(jobs) != 1 {
		t.Fatal("reset work not pending")
	}
	if err := store.SaveWorkEmbeddings(ctx, "m", jobs, [][]float32{{0, 2}}); err != nil {
		t.Fatal(err)
	}
	vecs, err := store.WorkEmbeddings(ctx, "m", []string{w.ID, "missing"})
	if err != nil || len(vecs) != 1 || vecs[w.ID][0] != 0 || vecs[w.ID][1] != 1 {
		t.Fatalf("vectors = %v, %v", vecs, err)
	}
	if other, err := store.WorkEmbeddings(ctx, "other", []string{w.ID}); err != nil || len(other) != 0 {
		t.Fatalf("other-model vectors = %v, %v", other, err)
	}
	if len(pending()) != 0 {
		t.Fatal("embedded work still pending")
	}
	// Deleting the work cascades its embedding.
	if err := store.DeleteWork(ctx, user, w.ID); err != nil {
		t.Fatal(err)
	}
	if vecs, err := store.WorkEmbeddings(ctx, "m", []string{w.ID}); err != nil || len(vecs) != 0 {
		t.Fatalf("vectors after delete = %v, %v", vecs, err)
	}
}

func TestEmbeddingEachRowStopsEarlyAndReleasesCursor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _, _ := clockStore(t)

	var visited []int
	err := store.eachRow(ctx, `
		WITH nums(n) AS (VALUES (1), (2), (3), (4), (5))
		SELECT n FROM nums ORDER BY n
	`, nil, func(r *sql.Rows) error {
		var n int
		if err := r.Scan(&n); err != nil {
			return err
		}
		visited = append(visited, n)
		if len(visited) == 2 {
			return errStopRows
		}
		return nil
	})
	if err != nil {
		t.Fatalf("eachRow early stop returned error: %v", err)
	}
	if len(visited) != 2 || visited[0] != 1 || visited[1] != 2 {
		t.Fatalf("visited = %v, want [1 2]", visited)
	}

	// Single SQLite connection is immediately usable after early stop.
	var ok int
	if err := store.db.QueryRowContext(ctx, `SELECT 1`).Scan(&ok); err != nil || ok != 1 {
		t.Fatalf("post-stop query = %d, %v", ok, err)
	}

	sentinel := errors.New("boom")
	err = store.eachRow(ctx, `SELECT 1`, nil, func(*sql.Rows) error {
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("eachRow error = %v, want %v", err, sentinel)
	}
}

func TestListWorkEmbeddingJobsBoundedLimitAndOrdering(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user, advance := clockStore(t)

	titles := []string{"First", "Second", "Third", "Fourth"}
	ids := make([]string, len(titles))
	for i, title := range titles {
		if i > 0 {
			advance(time.Second)
		}
		w, err := store.CreateWork(ctx, user, CreateWorkInput{Title: title})
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = w.ID
	}
	// Placeholder work should be skipped without counting toward limit.
	if _, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "ISBN 9780441172719"}); err != nil {
		t.Fatal(err)
	}

	// Bounded call returns oldest-first jobs and releases the single DB connection.
	got, err := store.ListWorkEmbeddingJobs(ctx, "m", 2)
	if err != nil {
		t.Fatalf("limit=2 error: %v", err)
	}
	if len(got) != 2 || got[0].WorkID != ids[0] || got[1].WorkID != ids[1] {
		t.Fatalf("limit=2 jobs = %+v, want [%s %s]", got, ids[0], ids[1])
	}
	var ping int
	if err := store.db.QueryRowContext(ctx, `SELECT 1`).Scan(&ping); err != nil || ping != 1 {
		t.Fatalf("DB connection not usable after bounded ListWorkEmbeddingJobs: %d, %v", ping, err)
	}

	// limit <= 0 still returns every due work oldest-first.
	for _, limit := range []int{0, -1} {
		all, err := store.ListWorkEmbeddingJobs(ctx, "m", limit)
		if err != nil {
			t.Fatalf("limit=%d error: %v", limit, err)
		}
		if len(all) != len(ids) {
			t.Fatalf("limit=%d got %d jobs, want %d", limit, len(all), len(ids))
		}
		for i, id := range ids {
			if all[i].WorkID != id {
				t.Fatalf("limit=%d job[%d] = %s, want %s", limit, i, all[i].WorkID, id)
			}
		}
	}
}
