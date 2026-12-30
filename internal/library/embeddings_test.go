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
		jobs, err := store.ListWorkEmbeddingJobsAfter(ctx, "m", EmbeddingCursor{}, 0)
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
	if jobs, err := store.ListWorkEmbeddingJobsAfter(ctx, "other", EmbeddingCursor{}, 0); err != nil || len(jobs) != 1 {
		t.Fatalf("new model jobs = %d, %v", len(jobs), err)
	}
	if err := store.ResetWorkEmbeddingFailures(ctx); err != nil {
		t.Fatalf("reset = %v", err)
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
	got, err := store.ListWorkEmbeddingJobsAfter(ctx, "m", EmbeddingCursor{}, 2)
	if err != nil {
		t.Fatalf("limit=2 error: %v", err)
	}
	if len(got) != 2 || got[0].WorkID != ids[0] || got[1].WorkID != ids[1] {
		t.Fatalf("limit=2 jobs = %+v, want [%s %s]", got, ids[0], ids[1])
	}
	var ping int
	if err := store.db.QueryRowContext(ctx, `SELECT 1`).Scan(&ping); err != nil || ping != 1 {
		t.Fatalf("DB connection not usable after bounded ListWorkEmbeddingJobsAfter: %d, %v", ping, err)
	}

	// limit <= 0 still returns every due work oldest-first.
	for _, limit := range []int{0, -1} {
		all, err := store.ListWorkEmbeddingJobsAfter(ctx, "m", EmbeddingCursor{}, limit)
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
	// Advance even when the previous batch is still due. This also tests the
	// ID tie-breaker: the next two works share a created_at timestamp.
	if _, err := store.db.ExecContext(ctx, `UPDATE works SET created_at = (SELECT created_at FROM works WHERE id = ?) WHERE id = ?`, ids[2], ids[3]); err != nil {
		t.Fatal(err)
	}
	cursor := got[1].Cursor
	seen := map[string]bool{}
	for range ids[2:] {
		page, err := store.ListWorkEmbeddingJobsAfter(ctx, "m", cursor, 1)
		if err != nil || len(page) != 1 {
			t.Fatalf("page after %+v = %+v, %v", cursor, page, err)
		}
		seen[page[0].WorkID] = true
		cursor = page[0].Cursor
	}
	if !seen[ids[2]] || !seen[ids[3]] {
		t.Fatalf("cursor did not visit both tied works exactly once: %v", seen)
	}
	if page, err := store.ListWorkEmbeddingJobsAfter(ctx, "m", cursor, 1); err != nil || len(page) != 0 {
		t.Fatalf("final page = %+v, %v", page, err)
	}
}

func TestWorkEmbeddingRevisionRequeuesInFlightEdits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user, _ := clockStore(t)
	w, err := store.CreateWork(ctx, user, CreateWorkInput{Title: "Original"})
	if err != nil {
		t.Fatal(err)
	}
	pending := func(title string) []EmbeddingJob {
		t.Helper()
		jobs, err := store.ListWorkEmbeddingJobsAfter(ctx, "m", EmbeddingCursor{}, 1)
		if err != nil || len(jobs) != 1 || jobs[0].Text != "Title: "+title {
			t.Fatalf("pending %s: jobs = %+v, err = %v", title, jobs, err)
		}
		return jobs
	}
	edit := func(title string) {
		t.Helper()
		if _, err := store.db.ExecContext(ctx, `UPDATE works SET title = ? WHERE id = ?`, title, w.ID); err != nil {
			t.Fatal(err)
		}
	}
	jobs := pending("Original")
	edit("Edited during save")
	if err := store.SaveWorkEmbeddings(ctx, "m", jobs, [][]float32{{1}}); err != nil {
		t.Fatal(err)
	}
	jobs = pending("Edited during save")
	edit("Edited during failure")
	if err := store.FailWorkEmbeddings(ctx, "m", jobs, "input rejected"); err != nil {
		t.Fatal(err)
	}
	pending("Edited during failure") // changed content does not inherit the previous text's backoff
}

func TestIdleEmbeddingPassSkipsCatalogReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user, _ := clockStore(t)
	for _, title := range []string{"Completed", "Backed off"} {
		if _, err := store.CreateWork(ctx, user, CreateWorkInput{Title: title, Authors: []string{"Ada"}}); err != nil {
			t.Fatal(err)
		}
	}
	jobs, err := store.ListWorkEmbeddingJobsAfter(ctx, "m", EmbeddingCursor{}, 0)
	if err != nil || len(jobs) != 2 {
		t.Fatalf("initial jobs = %+v, %v", jobs, err)
	}
	if err := store.SaveWorkEmbeddings(ctx, "m", jobs[:1], [][]float32{{1}}); err != nil {
		t.Fatal(err)
	}
	if err := store.FailWorkEmbeddings(ctx, "m", jobs[1:], "input rejected"); err != nil {
		t.Fatal(err)
	}

	// Whitespace-only catalog changes should reconcile both revisions without
	// replacing the vector or resetting the failure's backoff.
	if _, err := store.db.ExecContext(ctx, `UPDATE authors SET name = '  Ada  '`); err != nil {
		t.Fatal(err)
	}
	if got, err := store.ListWorkEmbeddingJobsAfter(ctx, "m", EmbeddingCursor{}, 0); err != nil || len(got) != 0 {
		t.Fatalf("same rendered text queued jobs = %+v, %v", got, err)
	}
	// On the single SQLite connection, trap any evaluation of the author text
	// subquery: json_group_array rejects blob names. Idle passes must not read it.
	if _, err := store.db.ExecContext(ctx, `CREATE TEMP VIEW authors AS SELECT id, CAST(name AS BLOB) AS name FROM main.authors`); err != nil {
		t.Fatal(err)
	}
	if got, err := store.ListWorkEmbeddingJobsAfter(ctx, "m", EmbeddingCursor{}, 0); err != nil || len(got) != 0 {
		t.Fatalf("idle jobs = %+v, %v", got, err)
	}
	if _, err := store.ListWorkEmbeddingJobsAfter(ctx, "new-model", EmbeddingCursor{}, 0); err == nil {
		t.Fatal("expected author text read on model change")
	}
}

func TestCountWorkEmbeddingJobsMatchesPendingWithoutRevisionSync(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, user, advance := clockStore(t)

	create := func(title string, authors ...string) string {
		t.Helper()
		w, err := store.CreateWork(ctx, user, CreateWorkInput{Title: title, Authors: authors})
		if err != nil {
			t.Fatal(err)
		}
		return w.ID
	}
	save := func(model, workID string) {
		t.Helper()
		jobs, err := store.ListWorkEmbeddingJobsAfter(ctx, model, EmbeddingCursor{}, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, j := range jobs {
			if j.WorkID == workID {
				if err := store.SaveWorkEmbeddings(ctx, model, []EmbeddingJob{j}, [][]float32{{1, 0}}); err != nil {
					t.Fatal(err)
				}
				return
			}
		}
		t.Fatalf("work %s not found in pending jobs for %s", workID, model)
	}
	fail := func(workID string, times int) {
		t.Helper()
		for range times {
			jobs, err := store.ListWorkEmbeddingJobsAfter(ctx, "m", EmbeddingCursor{}, 0)
			if err != nil {
				t.Fatal(err)
			}
			var target []EmbeddingJob
			for _, j := range jobs {
				if j.WorkID == workID {
					target = append(target, j)
				}
			}
			if len(target) != 1 {
				t.Fatalf("work %s not pending before failure", workID)
			}
			if err := store.FailWorkEmbeddings(ctx, "m", target, "boom"); err != nil {
				t.Fatal(err)
			}
			if times > 1 {
				advance(failureBackoff[len(failureBackoff)-1])
			}
		}
	}

	// Eligible works (4):
	_ = create("Missing")
	otherSpace := create("Other Space")
	save("other", otherSpace)
	changed := create("Changed Before")
	save("m", changed)
	givenUp := create("Given Up")
	fail(givenUp, len(failureBackoff)+1)
	dueRetry := create("Due Retry")
	fail(dueRetry, 1)
	advance(failureBackoff[0])

	// Excluded works:
	backedOff := create("Backed Off")
	fail(backedOff, 1)
	if _, err := store.db.ExecContext(ctx, `UPDATE works SET title = 'Changed After' WHERE id = ?`, changed); err != nil {
		t.Fatal(err)
	}
	current := create("Current", "Ada")
	save("m", current)
	unchanged := create("Unchanged", "Grace")
	save("m", unchanged)
	if _, err := store.db.ExecContext(ctx, `UPDATE authors SET name = '  Grace  ' WHERE id IN (SELECT author_id FROM work_authors WHERE work_id = ?)`, unchanged); err != nil {
		t.Fatal(err)
	}
	_ = create("ISBN 9780441172719")
	blank := create("Placeholder")
	if _, err := store.db.ExecContext(ctx, `UPDATE works SET title = '   ' WHERE id = ?`, blank); err != nil {
		t.Fatal(err)
	}

	var workRev, embRevBefore int
	if err := store.db.QueryRowContext(ctx, `SELECT w.embedding_rev, e.embedding_rev FROM works w JOIN work_embeddings e ON e.work_id = w.id WHERE w.id = ?`, unchanged).Scan(&workRev, &embRevBefore); err != nil {
		t.Fatal(err)
	}
	if embRevBefore >= workRev {
		t.Fatalf("expected stale embedding_rev before count: emb=%d work=%d", embRevBefore, workRev)
	}

	got, err := store.CountWorkEmbeddingJobs(ctx, "m")
	if err != nil {
		t.Fatalf("CountWorkEmbeddingJobs: %v", err)
	}
	if got != 4 {
		t.Fatalf("CountWorkEmbeddingJobs = %d, want 4", got)
	}

	// Count must not mutate work_embeddings.embedding_rev.
	var embRevAfterCount int
	if err := store.db.QueryRowContext(ctx, `SELECT embedding_rev FROM work_embeddings WHERE work_id = ?`, unchanged).Scan(&embRevAfterCount); err != nil {
		t.Fatal(err)
	}
	if embRevAfterCount != embRevBefore {
		t.Fatalf("CountWorkEmbeddingJobs mutated embedding_rev: got %d, want %d", embRevAfterCount, embRevBefore)
	}

	// Matches ListWorkEmbeddingJobsAfter exactly, which still syncs the unchanged revision.
	jobs, err := store.ListWorkEmbeddingJobsAfter(ctx, "m", EmbeddingCursor{}, 0)
	if err != nil {
		t.Fatalf("ListWorkEmbeddingJobsAfter: %v", err)
	}
	if got != len(jobs) {
		t.Fatalf("CountWorkEmbeddingJobs = %d, len(ListWorkEmbeddingJobsAfter) = %d", got, len(jobs))
	}
	var embRevAfterList int
	if err := store.db.QueryRowContext(ctx, `SELECT embedding_rev FROM work_embeddings WHERE work_id = ?`, unchanged).Scan(&embRevAfterList); err != nil {
		t.Fatal(err)
	}
	if embRevAfterList != workRev {
		t.Fatalf("ListWorkEmbeddingJobsAfter did not sync embedding_rev: got %d, want %d", embRevAfterList, workRev)
	}
}
