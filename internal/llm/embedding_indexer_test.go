package llm

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
)

func TestEmbeddingIndexerCatalogOnlyHashSkipModelChangeAndBackoff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	var mu sync.Mutex
	var batches [][]string
	fail := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input []string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		batches = append(batches, body.Input)
		failNow := fail
		mu.Unlock()
		if failNow {
			http.Error(w, "overloaded", http.StatusServiceUnavailable)
			return
		}
		vecs := map[int][]float32{}
		for i, in := range body.Input {
			vecs[i] = []float32{1, float32(len(in))}
		}
		_, _ = w.Write(embeddingResponse(vecs))
	}))
	t.Cleanup(srv.Close)
	takeBatches := func() [][]string {
		mu.Lock()
		defer mu.Unlock()
		out := batches
		batches = nil
		return out
	}

	users := auth.NewStore(conn)
	admin, err := users.SetupAdmin(ctx, "a@test.test", "Admin", "password123")
	if err != nil {
		t.Fatal(err)
	}
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	w1, err := lib.CreateWork(ctx, admin.ID, library.CreateWorkInput{
		Title: "The Left Hand of Darkness", Authors: []string{"Ursula K. Le Guin"}, SeriesName: "Hainish Cycle",
		Description: "An envoy visits a winter planet.", Owned: true, Tags: []string{"private-user-tag"},
	})
	if err != nil {
		t.Fatal(err)
	}
	reflection := "my secret reflection"
	rating := 4.5
	if _, err := lib.UpsertUserState(ctx, admin.ID, w1.ID, library.UserStateInput{Reflection: &reflection, Rating: &rating}); err != nil {
		t.Fatal(err)
	}
	w2, err := lib.CreateWork(ctx, admin.ID, library.CreateWorkInput{Title: "Kindred", Authors: []string{"Octavia E. Butler"}, Owned: true})
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{w1.ID, w2.ID}

	settings, err := NewFamilyEmbeddingStore(conn, fixtureFamilyID, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	save := func(enabled bool, baseURL, model string, apiKey *string) {
		t.Helper()
		if _, err := settings.Save(ctx, EmbeddingUpdate{Enabled: enabled, BaseURL: baseURL, ModelID: model, APIKey: apiKey}); err != nil {
			t.Fatal(err)
		}
	}
	describe := func(id, desc string) {
		t.Helper()
		if _, err := lib.UpdateWork(ctx, admin.ID, id, library.UpdateWorkInput{Description: &desc}); err != nil {
			t.Fatal(err)
		}
	}
	x := NewEmbeddingIndexer(lib, settings)

	// Disabled: no provider calls.
	x.RunOnce(ctx)
	if b := takeBatches(); len(b) != 0 {
		t.Fatalf("disabled indexer called provider: %v", b)
	}

	save(true, srv.URL, "m1", nil)
	m1Space := EmbeddingSpaceID(srv.URL, "m1")
	x.RunOnce(ctx)
	b := takeBatches()
	if len(b) != 1 || len(b[0]) != 2 {
		t.Fatalf("first pass batches = %v", b)
	}
	text := b[0][0]
	for _, want := range []string{"Title: The Left Hand of Darkness", "Authors: Ursula K. Le Guin", "Series: Hainish Cycle", "Description: An envoy"} {
		if !strings.Contains(text, want) {
			t.Errorf("catalog text missing %q: %q", want, text)
		}
	}
	for _, private := range []string{reflection, "private-user-tag", "4.5"} {
		if strings.Contains(text, private) {
			t.Errorf("catalog text leaked personal data %q: %q", private, text)
		}
	}
	if vecs, err := lib.WorkEmbeddings(ctx, m1Space, ids); err != nil || len(vecs) != 2 {
		t.Fatalf("m1 vectors = %d, %v", len(vecs), err)
	}
	if vecs, err := lib.WorkEmbeddings(ctx, "m1", ids); err != nil || len(vecs) != 0 {
		t.Fatalf("bare model_id should not match space vectors: %d, %v", len(vecs), err)
	}

	// Unchanged catalog text (even with new personal state) is skipped.
	reflection2 := "changed reflection"
	if _, err := lib.UpsertUserState(ctx, admin.ID, w1.ID, library.UserStateInput{Reflection: &reflection2}); err != nil {
		t.Fatal(err)
	}
	x.RunOnce(ctx)
	if b := takeBatches(); len(b) != 0 {
		t.Fatalf("unchanged works re-embedded: %v", b)
	}

	// Catalog metadata change re-embeds only that work.
	describe(w1.ID, "A diplomat on Gethen.")
	x.RunOnce(ctx)
	if b := takeBatches(); len(b) != 1 || len(b[0]) != 1 || !strings.Contains(b[0][0], "A diplomat on Gethen.") {
		t.Fatalf("metadata change batches = %v", b)
	}

	// Model change re-embeds everything under the new space.
	save(true, srv.URL, "m2", nil)
	m2Space := EmbeddingSpaceID(srv.URL, "m2")
	x.RunOnce(ctx)
	if b := takeBatches(); len(b) != 1 || len(b[0]) != 2 {
		t.Fatalf("model change batches = %v", b)
	}
	if vecs, err := lib.WorkEmbeddings(ctx, m2Space, ids); err != nil || len(vecs) != 2 {
		t.Fatalf("m2 vectors = %d, %v", len(vecs), err)
	}

	// API key rotation alone does not re-embed unchanged works.
	newKey := "sk-rotated-key"
	save(true, srv.URL, "m2", &newKey)
	x.RunOnce(ctx)
	if b := takeBatches(); len(b) != 0 {
		t.Fatalf("api key change re-embedded works: %v", b)
	}

	// Changing only base_url (same model_id) re-embeds unchanged works under a new space ID.
	altURL := srv.URL + "/alt"
	altSpace := EmbeddingSpaceID(altURL, "m2")
	save(true, altURL, "m2", nil)
	x.RunOnce(ctx)
	if b := takeBatches(); len(b) != 1 || len(b[0]) != 2 {
		t.Fatalf("base_url change batches = %v", b)
	}
	if vecs, err := lib.WorkEmbeddings(ctx, m2Space, ids); err != nil || len(vecs) != 0 {
		t.Fatalf("old base_url space should have no current vectors: %d, %v", len(vecs), err)
	}
	if vecs, err := lib.WorkEmbeddings(ctx, altSpace, ids); err != nil || len(vecs) != 2 {
		t.Fatalf("new base_url space vectors = %d, %v", len(vecs), err)
	}

	// Legacy row holding a bare model_id becomes due and re-embeds automatically.
	if _, err := conn.Exec(`UPDATE work_embeddings SET model_id = ? WHERE work_id = ?`, "m2", w1.ID); err != nil {
		t.Fatal(err)
	}
	x.RunOnce(ctx)
	if b := takeBatches(); len(b) != 1 || len(b[0]) != 1 {
		t.Fatalf("legacy bare model_id row batches = %v", b)
	}
	if vecs, err := lib.WorkEmbeddings(ctx, altSpace, ids); err != nil || len(vecs) != 2 {
		t.Fatalf("re-embedded legacy vectors = %d, %v", len(vecs), err)
	}

	// A failed batch records a redacted error and backs off instead of retrying immediately.
	mu.Lock()
	fail = true
	mu.Unlock()
	describe(w2.ID, "Time travel to antebellum Maryland.")
	x.RunOnce(ctx)
	if b := takeBatches(); len(b) != 1 {
		t.Fatalf("failing batches = %v", b)
	}
	var msg string
	var attempts int
	var nextAt int64
	if err := conn.QueryRow(`SELECT error, attempts, next_at FROM work_embeddings WHERE work_id = ? AND vector IS NULL`, w2.ID).Scan(&msg, &attempts, &nextAt); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 || nextAt == 0 || !strings.Contains(msg, "HTTP 503") || strings.Contains(msg, "overloaded") {
		t.Fatalf("failure row = %q attempts=%d next=%d", msg, attempts, nextAt)
	}
	x.RunOnce(ctx)
	if b := takeBatches(); len(b) != 0 {
		t.Fatalf("backoff ignored: %v", b)
	}

	// Disabling stops indexing even with changed works.
	save(false, altURL, "m2", nil)
	describe(w1.ID, "Yet another synopsis.")
	x.RunOnce(ctx)
	if b := takeBatches(); len(b) != 0 {
		t.Fatalf("disabled indexer called provider: %v", b)
	}
}

type indexerFixture struct {
	conn     *sql.DB
	lib      *library.Store
	settings *EmbeddingStore
	x        *EmbeddingIndexer
	baseURL  string
	spaceID  string
	ids      []string // work ids in indexer processing order
}

// newIndexerFixture creates n fresh due works titled "Work 000"... and an
// enabled indexer pointed at handler. Cleanups close the server, then DB,
// so nothing outlives the database.
func newIndexerFixture(t *testing.T, n int, handler http.HandlerFunc) *indexerFixture {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	admin, err := auth.NewStore(conn).SetupAdmin(ctx, "a@test.test", "Admin", "password123")
	if err != nil {
		t.Fatal(err)
	}
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	for i := range n {
		if _, err := lib.CreateWork(ctx, admin.ID, library.CreateWorkInput{Title: fmt.Sprintf("Work %03d", i), Authors: []string{"Author"}}); err != nil {
			t.Fatal(err)
		}
	}
	settings, err := NewFamilyEmbeddingStore(conn, fixtureFamilyID, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := settings.Save(ctx, EmbeddingUpdate{Enabled: true, BaseURL: srv.URL, ModelID: "m"}); err != nil {
		t.Fatal(err)
	}
	spaceID := EmbeddingSpaceID(srv.URL, "m")
	f := &indexerFixture{
		conn: conn, lib: lib, settings: settings, x: NewEmbeddingIndexer(lib, settings),
		baseURL: srv.URL, spaceID: spaceID,
	}
	jobs, err := lib.ListWorkEmbeddingJobsAfter(ctx, spaceID, library.EmbeddingCursor{}, 0)
	if err != nil || len(jobs) != n {
		t.Fatalf("due jobs = %d, %v; want %d", len(jobs), err, n)
	}
	for _, j := range jobs {
		f.ids = append(f.ids, j.WorkID)
	}
	return f
}

// rowCount returns the number of work_embeddings rows matching where.
func (f *indexerFixture) rowCount(t *testing.T, where string) int {
	t.Helper()
	var n int
	if err := f.conn.QueryRow(`SELECT COUNT(*) FROM work_embeddings WHERE ` + where).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// recordingProvider records each request's inputs and fails request number
// failAt (1-based; 0 = never) with 503.
func recordingProvider(failAt int) (http.HandlerFunc, func() [][]string) {
	var mu sync.Mutex
	var batches [][]string
	h := func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input []string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		batches = append(batches, body.Input)
		n := len(batches)
		mu.Unlock()
		if n == failAt {
			http.Error(w, "overloaded", http.StatusServiceUnavailable)
			return
		}
		vecs := map[int][]float32{}
		for i, in := range body.Input {
			vecs[i] = []float32{1, float32(len(in))}
		}
		_, _ = w.Write(embeddingResponse(vecs))
	}
	return h, func() [][]string {
		mu.Lock()
		defer mu.Unlock()
		return append([][]string(nil), batches...)
	}
}

// wantBatchTitles asserts the recorded requests are consecutive embeddingBatch
// slices of the "Work NNN" catalog texts in [from, to).
func wantBatchTitles(t *testing.T, got [][]string, from, to int) {
	t.Helper()
	var want [][]string
	for lo := from; lo < to; lo += embeddingBatch {
		var b []string
		for i := lo; i < min(lo+embeddingBatch, to); i++ {
			b = append(b, fmt.Sprintf("Title: Work %03d", i))
		}
		want = append(want, b)
	}
	if len(got) != len(want) {
		t.Fatalf("requests = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if len(got[i]) != len(want[i]) {
			t.Fatalf("request %d has %d inputs, want %d", i, len(got[i]), len(want[i]))
		}
		for j, title := range want[i] {
			if !strings.HasPrefix(got[i][j], title) {
				t.Fatalf("request %d input %d = %q, want prefix %q", i, j, got[i][j], title)
			}
		}
	}
}

func TestEmbeddingIndexerDrainsAllDueBatchesInOneWake(t *testing.T) {
	t.Parallel()
	const n = 2*embeddingBatch + 5
	h, requests := recordingProvider(0)
	f := newIndexerFixture(t, n, h)

	f.x.RunOnce(context.Background())

	wantBatchTitles(t, requests(), 0, n)
	if got := f.rowCount(t, `vector IS NOT NULL AND error = '' AND attempts = 0`); got != n {
		t.Fatalf("persisted vectors = %d, want %d", got, n)
	}
	vecs, err := f.lib.WorkEmbeddings(context.Background(), f.spaceID, f.ids)
	if err != nil || len(vecs) != n {
		t.Fatalf("WorkEmbeddings = %d, %v; want %d", len(vecs), err, n)
	}
}

func TestEmbeddingIndexerStopsWakeAtFirstFailedBatch(t *testing.T) {
	t.Parallel()
	const n = 3*embeddingBatch + 4
	h, requests := recordingProvider(2)
	f := newIndexerFixture(t, n, h)
	ctx := context.Background()

	f.x.RunOnce(ctx)

	// Batch 1 saved, batch 2 failed, batches 3 and 4 never sent.
	wantBatchTitles(t, requests(), 0, 2*embeddingBatch)
	if got := f.rowCount(t, `vector IS NOT NULL`); got != embeddingBatch {
		t.Fatalf("persisted vectors = %d, want %d", got, embeddingBatch)
	}
	if got := f.rowCount(t, `vector IS NULL AND attempts = 1 AND next_at > 0 AND error LIKE '%HTTP 503%'`); got != embeddingBatch {
		t.Fatalf("failed rows = %d, want %d", got, embeddingBatch)
	}
	if got := f.rowCount(t, `1=1`); got != 2*embeddingBatch {
		t.Fatalf("total rows = %d, want %d", got, 2*embeddingBatch)
	}
	vecs, err := f.lib.WorkEmbeddings(ctx, f.spaceID, f.ids[:embeddingBatch])
	if err != nil || len(vecs) != embeddingBatch {
		t.Fatalf("first-batch vectors = %d, %v", len(vecs), err)
	}
	// The failed batch is backed off; only the unsent jobs remain due.
	jobs, err := f.lib.ListWorkEmbeddingJobsAfter(ctx, f.spaceID, library.EmbeddingCursor{}, 0)
	if err != nil || len(jobs) != n-2*embeddingBatch {
		t.Fatalf("due jobs = %d, %v; want %d", len(jobs), err, n-2*embeddingBatch)
	}
	for i, j := range jobs {
		if j.WorkID != f.ids[2*embeddingBatch+i] {
			t.Fatalf("due job %d = %s, want %s", i, j.WorkID, f.ids[2*embeddingBatch+i])
		}
	}
}

func TestEmbeddingIndexerRunOnceCancellation(t *testing.T) {
	t.Parallel()
	entered := make(chan struct{}, 1)
	canceled := make(chan struct{}, 1)
	release := make(chan struct{})
	f := newIndexerFixture(t, 1, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		entered <- struct{}{}
		select {
		case <-r.Context().Done():
			canceled <- struct{}{}
		case <-release:
		}
	})
	t.Cleanup(func() { close(release) })

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f.x.RunOnce(ctx)
	select {
	case <-entered:
		t.Fatal("pre-canceled RunOnce called provider")
	default:
	}

	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { f.x.RunOnce(ctx); close(done) }()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("RunOnce did not call provider")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("RunOnce did not return after cancellation")
	}
	select {
	case <-canceled:
	case <-time.After(10 * time.Second):
		t.Fatal("provider never observed request cancellation")
	}
	if got := f.rowCount(t, `1=1`); got != 0 {
		t.Fatalf("embedding rows after cancellation = %d, want none", got)
	}
	jobs, err := f.lib.ListWorkEmbeddingJobsAfter(context.Background(), f.spaceID, library.EmbeddingCursor{}, 0)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("due jobs after cancellation = %d, %v; want 1", len(jobs), err)
	}
}

// rejectingProvider answers 400 "maximum context length" to any request that
// contains a text with one of the poison markers, and otherwise succeeds.
func rejectingProvider(poison ...string) http.HandlerFunc {
	ok, _ := recordingProvider(0)
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		for _, p := range poison {
			if strings.Contains(string(raw), p) {
				http.Error(w, `{"error":"This model's maximum context length is 8192 tokens"}`, http.StatusBadRequest)
				return
			}
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		ok(w, r)
	}
}

func TestEmbeddingIndexerIsolatesRejectedInputAndKeepsDraining(t *testing.T) {
	t.Parallel()
	const n = 2*embeddingBatch + 5
	h := rejectingProvider("Work 005", "Work 020")
	f := newIndexerFixture(t, n, h)

	f.x.RunOnce(context.Background())

	if got := f.rowCount(t, `vector IS NOT NULL`); got != n-2 {
		t.Fatalf("saved = %d, want %d", got, n-2)
	}
	if got := f.rowCount(t, `vector IS NULL AND attempts = 1 AND next_at > 0 AND error LIKE '%HTTP 400%'`); got != 2 {
		t.Fatalf("failed rows = %d, want 2 (only the rejected works)", got)
	}
	for _, i := range []int{5, 20} {
		var attempts int
		if err := f.conn.QueryRow(`SELECT attempts FROM work_embeddings WHERE work_id = ? AND vector IS NULL`, f.ids[i]).Scan(&attempts); err != nil || attempts != 1 {
			t.Fatalf("work %d attempts = %d, %v", i, attempts, err)
		}
	}
}

func TestEmbeddingIndexerStopsWhenEveryInputIsRejected(t *testing.T) {
	t.Parallel()
	h := rejectingProvider("Title:")
	f := newIndexerFixture(t, 2*embeddingBatch, h)

	f.x.RunOnce(context.Background())

	if got := f.rowCount(t, `vector IS NOT NULL`); got != 0 {
		t.Fatalf("saved = %d, want 0", got)
	}
	// Bisection recorded the first batch only; the second was never attempted.
	if got := f.rowCount(t, `attempts = 1`); got != embeddingBatch {
		t.Fatalf("failed rows = %d, want %d", got, embeddingBatch)
	}
}

func TestEmbeddingIndexerUnknownModelBacksOffWholeBatchWithoutBisecting(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	calls := 0
	f := newIndexerFixture(t, embeddingBatch+3, func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		http.Error(w, `{"error":"model 'context-embed' not found"}`, http.StatusBadRequest)
	})

	f.x.RunOnce(context.Background())

	if calls != 1 {
		t.Fatalf("requests = %d, want 1", calls)
	}
	if got := f.rowCount(t, `attempts = 1`); got != embeddingBatch {
		t.Fatalf("failed rows = %d, want %d", got, embeddingBatch)
	}
}

func TestEmbeddingIndexerCursorSkipsWorkMadeDueBehindIt(t *testing.T) {
	t.Parallel()
	const n = 3 * embeddingBatch
	rec, requests := recordingProvider(0)
	var f *indexerFixture
	var once sync.Once
	f = newIndexerFixture(t, n, func(w http.ResponseWriter, r *http.Request) {
		// While the second batch is in flight, work 0 (behind the cursor) is edited.
		if len(requests()) == 1 {
			once.Do(func() {
				if _, err := f.conn.Exec(`UPDATE works SET title = 'Edited' WHERE id = ?`, f.ids[0]); err != nil {
					t.Error(err)
				}
			})
		}
		rec(w, r)
	})

	f.x.RunOnce(context.Background())
	wantBatchTitles(t, requests(), 0, n) // ordered, each work once; the edited work 0 is not revisited

	f.x.RunOnce(context.Background())
	got := requests()
	if len(got) != n/embeddingBatch+1 || len(got[len(got)-1]) != 1 || !strings.HasPrefix(got[len(got)-1][0], "Title: Edited") {
		t.Fatalf("next wake requests = %v, want one extra request for the edited work", got[n/embeddingBatch:])
	}
}

func TestEmbeddingIndexerOutageAfterPartialSplit(t *testing.T) {
	t.Parallel()
	const (
		half    = embeddingBatch / 2
		quarter = half / 2
		n       = embeddingBatch + 5
	)
	// Poison sits in the right half's second quarter ([12..15]) so the outage on
	// request 4 hits [8..11] after [0..7] has already been committed.
	reject := rejectingProvider(fmt.Sprintf("Work %03d", half+quarter+2))
	var mu sync.Mutex
	var got [][]string
	f := newIndexerFixture(t, n, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Input []string `json:"input"`
		}
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		got = append(got, body.Input)
		reqNum := len(got)
		mu.Unlock()
		if reqNum >= 4 {
			http.Error(w, "overloaded", http.StatusServiceUnavailable)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		reject(w, r)
	})
	ctx := context.Background()
	beforeMs := time.Now().UnixMilli()

	f.x.RunOnce(ctx)

	mu.Lock()
	requests := append([][]string(nil), got...)
	mu.Unlock()
	wantRanges := [][2]int{{0, embeddingBatch}, {0, half}, {half, embeddingBatch}, {half, half + quarter}}
	assertRequestRanges(t, requests, wantRanges)

	// Sub-batch [0..half) committed before the outage stays stored and usable.
	if saved := f.rowCount(t, `vector IS NOT NULL AND error = '' AND attempts = 0`); saved != half {
		t.Fatalf("persisted vectors = %d, want %d", saved, half)
	}
	if total := f.rowCount(t, `1=1`); total != half+quarter {
		t.Fatalf("total rows = %d, want %d", total, half+quarter)
	}
	vecs, err := f.lib.WorkEmbeddings(ctx, f.spaceID, f.ids[:half])
	if err != nil || len(vecs) != half {
		t.Fatalf("saved WorkEmbeddings = %d, %v; want %d", len(vecs), err, half)
	}
	for i, id := range f.ids[:half] {
		v := vecs[id]
		if len(v) != 2 || v[0] <= 0 || v[1] <= 0 {
			t.Fatalf("saved vector for work %d (%s) = %v, want normalized 2-dim vector", i, id, v)
		}
		if normSq := v[0]*v[0] + v[1]*v[1]; normSq < 0.99 || normSq > 1.01 {
			t.Fatalf("saved vector for work %d (%s) norm^2 = %f, want ~1", i, id, normSq)
		}
	}

	// Only the attempted failing sub-batch [half..half+quarter) gets retry backoff.
	for i := half; i < half+quarter; i++ {
		var msg string
		var attempts int
		var nextAt int64
		if err := f.conn.QueryRow(`SELECT error, attempts, next_at FROM work_embeddings WHERE work_id = ? AND vector IS NULL`, f.ids[i]).Scan(&msg, &attempts, &nextAt); err != nil {
			t.Fatalf("work %d failure row: %v", i, err)
		}
		if attempts != 1 || nextAt <= beforeMs || !strings.Contains(msg, "HTTP 503") || strings.Contains(msg, "overloaded") {
			t.Fatalf("work %d failure row = %q attempts=%d next_at=%d (before=%d)", i, msg, attempts, nextAt, beforeMs)
		}
	}

	// Unattempted sibling [half+quarter..embeddingBatch) and later batch [embeddingBatch..n) stay due.
	due, err := f.lib.ListWorkEmbeddingJobsAfter(ctx, f.spaceID, library.EmbeddingCursor{}, 0)
	if err != nil || len(due) != n-(half+quarter) {
		t.Fatalf("due jobs = %d, %v; want %d", len(due), err, n-(half+quarter))
	}
	for i, j := range due {
		if j.WorkID != f.ids[half+quarter+i] {
			t.Fatalf("due job %d = %s, want %s", i, j.WorkID, f.ids[half+quarter+i])
		}
	}
}

func assertRequestRanges(t *testing.T, got [][]string, want [][2]int) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("requests = %d, want %d", len(got), len(want))
	}
	for i, r := range want {
		if len(got[i]) != r[1]-r[0] {
			t.Fatalf("request %d has %d inputs, want %d", i, len(got[i]), r[1]-r[0])
		}
		for j, text := range got[i] {
			prefix := fmt.Sprintf("Title: Work %03d", r[0]+j)
			if !strings.HasPrefix(text, prefix) {
				t.Fatalf("request %d input %d = %q, want prefix %q", i, j, text, prefix)
			}
		}
	}
}

type embedCall struct {
	model  string
	auth   string
	inputs []string
}

func spyProvider(onCall func(callNum int, c embedCall) (int, string)) (http.HandlerFunc, func() []embedCall) {
	var mu sync.Mutex
	var calls []embedCall
	h := func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model string   `json:"model"`
			Input []string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		c := embedCall{model: req.Model, auth: r.Header.Get("Authorization"), inputs: req.Input}
		mu.Lock()
		calls = append(calls, c)
		n := len(calls)
		mu.Unlock()
		if onCall != nil {
			if status, body := onCall(n, c); status != 0 {
				http.Error(w, body, status)
				return
			}
		}
		vecs := map[int][]float32{}
		for i, in := range req.Input {
			vecs[i] = []float32{1, float32(len(in))}
		}
		_, _ = w.Write(embeddingResponse(vecs))
	}
	return h, func() []embedCall {
		mu.Lock()
		defer mu.Unlock()
		return append([]embedCall(nil), calls...)
	}
}

// hookAfterSaved runs onReached once as soon as at least threshold vectors are
// persisted, returning the authority verdict from that point forward.
func hookAfterSaved(f *indexerFixture, threshold int, onReached func(context.Context) (bool, error)) {
	var (
		mu      sync.Mutex
		fired   bool
		allowed = true
		authErr error
	)
	f.settings.SetProviderAuthority(func(ctx context.Context) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		if fired {
			return allowed, authErr
		}
		var n int
		if err := f.conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_embeddings WHERE vector IS NOT NULL`).Scan(&n); err != nil {
			return false, err
		}
		if n >= threshold {
			fired = true
			allowed, authErr = onReached(ctx)
		}
		return allowed, authErr
	})
}

func assertAllEmbeddedInSpace(t *testing.T, f *indexerFixture, spaceID string) {
	t.Helper()
	vecs, err := f.lib.WorkEmbeddings(context.Background(), spaceID, f.ids)
	if err != nil || len(vecs) != len(f.ids) {
		t.Fatalf("WorkEmbeddings(%s) = %d, %v; want %d", spaceID, len(vecs), err, len(f.ids))
	}
	if got := f.rowCount(t, `vector IS NOT NULL AND error = '' AND attempts = 0`); got != len(f.ids) {
		t.Fatalf("persisted vectors = %d, want %d", got, len(f.ids))
	}
}

func TestEmbeddingIndexerRevalidatesInFlightSuccess(t *testing.T) {
	t.Parallel()
	const n = 2*embeddingBatch + 3
	cases := []struct {
		name      string
		mutate    func(t *testing.T, f *indexerFixture, newBaseURL string, authAllowed *atomic.Bool, authFail *atomic.Bool) (wantSpace, wantModel, wantAuth string)
		useNewSrv bool
	}{
		{
			name: "disabled",
			mutate: func(t *testing.T, f *indexerFixture, _ string, _, _ *atomic.Bool) (string, string, string) {
				if _, err := f.settings.Save(context.Background(), EmbeddingUpdate{Enabled: false, BaseURL: f.baseURL, ModelID: "m"}); err != nil {
					t.Error(err)
				}
				return "", "", ""
			},
		},
		{
			name: "unconfigured",
			mutate: func(t *testing.T, f *indexerFixture, _ string, _, _ *atomic.Bool) (string, string, string) {
				if _, err := f.conn.Exec(`DELETE FROM household_embedding_settings`); err != nil {
					t.Error(err)
				}
				return "", "", ""
			},
		},
		{
			name: "authority_revoked",
			mutate: func(_ *testing.T, _ *indexerFixture, _ string, authAllowed, _ *atomic.Bool) (string, string, string) {
				authAllowed.Store(false)
				return "", "", ""
			},
		},
		{
			name: "authority_error",
			mutate: func(_ *testing.T, _ *indexerFixture, _ string, _, authFail *atomic.Bool) (string, string, string) {
				authFail.Store(true)
				return "", "", ""
			},
		},
		{
			name:      "base_url_changed",
			useNewSrv: true,
			mutate: func(t *testing.T, f *indexerFixture, newBaseURL string, _, _ *atomic.Bool) (string, string, string) {
				if _, err := f.settings.Save(context.Background(), EmbeddingUpdate{Enabled: true, BaseURL: newBaseURL, ModelID: "m"}); err != nil {
					t.Error(err)
				}
				return EmbeddingSpaceID(newBaseURL, "m"), "m", ""
			},
		},
		{
			name: "model_changed",
			mutate: func(t *testing.T, f *indexerFixture, _ string, _, _ *atomic.Bool) (string, string, string) {
				if _, err := f.settings.Save(context.Background(), EmbeddingUpdate{Enabled: true, BaseURL: f.baseURL, ModelID: "m2"}); err != nil {
					t.Error(err)
				}
				return EmbeddingSpaceID(f.baseURL, "m2"), "m2", ""
			},
		},
		{
			name: "api_key_rotated",
			mutate: func(t *testing.T, f *indexerFixture, _ string, _, _ *atomic.Bool) (string, string, string) {
				key := "sk-rotated-mid-pass"
				if _, err := f.settings.Save(context.Background(), EmbeddingUpdate{Enabled: true, BaseURL: f.baseURL, ModelID: "m", APIKey: &key}); err != nil {
					t.Error(err)
				}
				return f.spaceID, "m", "Bearer " + key
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			newHandler, newCalls := spyProvider(nil)
			newSrv := httptest.NewServer(newHandler)
			t.Cleanup(newSrv.Close)

			var (
				f           *indexerFixture
				authAllowed atomic.Bool
				authFail    atomic.Bool
				wantSpace   string
				wantModel   string
				wantAuth    string
			)
			authAllowed.Store(true)
			oldHandler, oldCalls := spyProvider(func(callNum int, _ embedCall) (int, string) {
				if callNum == 1 {
					wantSpace, wantModel, wantAuth = tc.mutate(t, f, newSrv.URL, &authAllowed, &authFail)
				}
				return 0, ""
			})
			f = newIndexerFixture(t, n, oldHandler)
			f.settings.SetProviderAuthority(func(context.Context) (bool, error) {
				if authFail.Load() {
					return false, errors.New("authority store unavailable")
				}
				return authAllowed.Load(), nil
			})

			ctx := context.Background()
			f.x.RunOnce(ctx)

			if got := len(oldCalls()); got != 1 {
				t.Fatalf("old endpoint calls after first RunOnce = %d, want 1", got)
			}
			if got := f.rowCount(t, `1=1`); got != 0 {
				t.Fatalf("rows written after in-flight settings change = %d, want 0", got)
			}

			// Next RunOnce must either stay idle or embed everything under the new config.
			f.x.RunOnce(ctx)
			if wantSpace == "" {
				if got := len(oldCalls()); got != 1 {
					t.Fatalf("old endpoint calls after second RunOnce = %d, want 1", got)
				}
				if got := f.rowCount(t, `1=1`); got != 0 {
					t.Fatalf("rows after second RunOnce = %d, want 0", got)
				}
				return
			}
			assertAllEmbeddedInSpace(t, f, wantSpace)
			var followUp []embedCall
			if tc.useNewSrv {
				if got := len(oldCalls()); got != 1 {
					t.Fatalf("old endpoint called again after base_url switch: %d calls", got)
				}
				followUp = newCalls()
			} else {
				followUp = oldCalls()[1:]
			}
			if len(followUp) == 0 {
				t.Fatal("expected follow-up RunOnce to call the active provider")
			}
			for i, c := range followUp {
				if c.model != wantModel || c.auth != wantAuth {
					t.Fatalf("follow-up call %d = (model=%q, auth=%q), want (%q, %q)", i, c.model, c.auth, wantModel, wantAuth)
				}
			}
		})
	}
}

func TestEmbeddingIndexerRevalidatesBetweenBatches(t *testing.T) {
	t.Parallel()
	const n = 2*embeddingBatch + 3
	cases := []struct {
		name      string
		useNewSrv bool
		mutate    func(ctx context.Context, f *indexerFixture, newBaseURL string) (allowed bool, newSpace string, err error)
	}{
		{
			name: "disabled",
			mutate: func(ctx context.Context, f *indexerFixture, _ string) (bool, string, error) {
				_, err := f.settings.Save(ctx, EmbeddingUpdate{Enabled: false, BaseURL: f.baseURL, ModelID: "m"})
				return true, "", err
			},
		},
		{
			name: "authority_revoked",
			mutate: func(context.Context, *indexerFixture, string) (bool, string, error) {
				return false, "", nil
			},
		},
		{
			name:      "base_url_changed",
			useNewSrv: true,
			mutate: func(ctx context.Context, f *indexerFixture, newBaseURL string) (bool, string, error) {
				_, err := f.settings.Save(ctx, EmbeddingUpdate{Enabled: true, BaseURL: newBaseURL, ModelID: "m"})
				return true, EmbeddingSpaceID(newBaseURL, "m"), err
			},
		},
		{
			name: "model_changed",
			mutate: func(ctx context.Context, f *indexerFixture, _ string) (bool, string, error) {
				_, err := f.settings.Save(ctx, EmbeddingUpdate{Enabled: true, BaseURL: f.baseURL, ModelID: "m2"})
				return true, EmbeddingSpaceID(f.baseURL, "m2"), err
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			newHandler, newCalls := spyProvider(nil)
			newSrv := httptest.NewServer(newHandler)
			t.Cleanup(newSrv.Close)

			oldHandler, oldCalls := spyProvider(nil)
			f := newIndexerFixture(t, n, oldHandler)
			var wantSpace string
			hookAfterSaved(f, embeddingBatch, func(ctx context.Context) (bool, error) {
				allowed, space, err := tc.mutate(ctx, f, newSrv.URL)
				wantSpace = space
				return allowed, err
			})

			ctx := context.Background()
			f.x.RunOnce(ctx)

			if got := len(oldCalls()); got != 1 {
				t.Fatalf("old endpoint calls after first RunOnce = %d, want 1", got)
			}
			if got := f.rowCount(t, `vector IS NOT NULL`); got != embeddingBatch {
				t.Fatalf("persisted rows after first batch = %d, want %d", got, embeddingBatch)
			}
			if got := f.rowCount(t, `vector IS NULL`); got != 0 {
				t.Fatalf("failure rows = %d, want 0", got)
			}

			f.x.RunOnce(ctx)
			if wantSpace == "" {
				if got := len(oldCalls()); got != 1 {
					t.Fatalf("old endpoint called after stop: %d calls", got)
				}
				return
			}
			assertAllEmbeddedInSpace(t, f, wantSpace)
			if oldVecs, err := f.lib.WorkEmbeddings(ctx, f.spaceID, f.ids); err != nil || len(oldVecs) != 0 {
				t.Fatalf("old space vectors remaining = %d, %v; want 0", len(oldVecs), err)
			}
			if tc.useNewSrv {
				if got := len(oldCalls()); got != 1 {
					t.Fatalf("old endpoint called after base_url change: %d calls", got)
				}
				if len(newCalls()) == 0 {
					t.Fatal("expected new endpoint to embed all works on next RunOnce")
				}
			}
		})
	}
}

func TestEmbeddingIndexerDiscardsInFlightResultAndPreservesNewSpaceRow(t *testing.T) {
	t.Parallel()
	const n = embeddingBatch + 2
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{name: "in_flight_success", status: 0},
		{name: "in_flight_failure", status: http.StatusServiceUnavailable, body: "overloaded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			newHandler, newCalls := spyProvider(nil)
			newSrv := httptest.NewServer(newHandler)
			t.Cleanup(newSrv.Close)
			newSpace := EmbeddingSpaceID(newSrv.URL, "m")

			var f *indexerFixture
			oldHandler, oldCalls := spyProvider(func(callNum int, _ embedCall) (int, string) {
				if callNum == 1 {
					if _, err := f.settings.Save(ctx, EmbeddingUpdate{Enabled: true, BaseURL: newSrv.URL, ModelID: "m"}); err != nil {
						t.Error(err)
					}
					jobs, err := f.lib.ListWorkEmbeddingJobsAfter(ctx, newSpace, library.EmbeddingCursor{}, 1)
					if err != nil || len(jobs) != 1 {
						t.Errorf("list new-space job = %d, %v", len(jobs), err)
					} else if err := f.lib.SaveWorkEmbeddings(ctx, newSpace, jobs, [][]float32{{0, 1}}); err != nil {
						t.Error(err)
					}
				}
				return tc.status, tc.body
			})
			f = newIndexerFixture(t, n, oldHandler)

			f.x.RunOnce(ctx)

			if got := len(oldCalls()); got != 1 {
				t.Fatalf("old endpoint calls = %d, want 1", got)
			}
			if got := f.rowCount(t, `vector IS NULL`); got != 0 {
				t.Fatalf("failure rows written for stale space = %d, want 0", got)
			}
			if oldVecs, err := f.lib.WorkEmbeddings(ctx, f.spaceID, f.ids); err != nil || len(oldVecs) != 0 {
				t.Fatalf("stale space vectors written = %d, %v; want 0", len(oldVecs), err)
			}
			// The concurrent new-space row for work 0 must remain intact.
			preserved, err := f.lib.WorkEmbeddings(ctx, newSpace, f.ids[:1])
			if err != nil || len(preserved) != 1 || preserved[f.ids[0]][1] < 0.99 {
				t.Fatalf("new-space row was overwritten: %v, %v", preserved, err)
			}

			// Next RunOnce embeds only the remaining n-1 works on the new endpoint.
			f.x.RunOnce(ctx)
			if got := len(oldCalls()); got != 1 {
				t.Fatalf("old endpoint called on next RunOnce: %d calls", got)
			}
			assertAllEmbeddedInSpace(t, f, newSpace)
			totalNewInputs := 0
			for _, c := range newCalls() {
				totalNewInputs += len(c.inputs)
			}
			if totalNewInputs != n-1 {
				t.Fatalf("new endpoint embedded %d works, want %d (preserving work 0)", totalNewInputs, n-1)
			}
		})
	}
}

func TestEmbeddingIndexerRevalidatesDuringBisect(t *testing.T) {
	t.Parallel()
	const (
		half = embeddingBatch / 2
		n    = embeddingBatch + 2
	)
	const rejectBody = `{"error":"This model's maximum context length is 8192 tokens"}`

	t.Run("changed_during_initial_reject", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		newHandler, newCalls := spyProvider(nil)
		newSrv := httptest.NewServer(newHandler)
		t.Cleanup(newSrv.Close)
		newSpace := EmbeddingSpaceID(newSrv.URL, "m")

		var f *indexerFixture
		oldHandler, oldCalls := spyProvider(func(callNum int, _ embedCall) (int, string) {
			if callNum == 1 {
				if _, err := f.settings.Save(ctx, EmbeddingUpdate{Enabled: true, BaseURL: newSrv.URL, ModelID: "m"}); err != nil {
					t.Error(err)
				}
				return http.StatusBadRequest, rejectBody
			}
			return 0, ""
		})
		f = newIndexerFixture(t, n, oldHandler)

		f.x.RunOnce(ctx)

		if got := len(oldCalls()); got != 1 {
			t.Fatalf("old endpoint calls = %d, want 1 (no bisect sub-calls)", got)
		}
		if got := f.rowCount(t, `1=1`); got != 0 {
			t.Fatalf("rows written = %d, want 0", got)
		}
		f.x.RunOnce(ctx)
		if got := len(oldCalls()); got != 1 {
			t.Fatalf("old endpoint called after switch: %d", got)
		}
		if len(newCalls()) == 0 {
			t.Fatal("expected new endpoint to embed all works")
		}
		assertAllEmbeddedInSpace(t, f, newSpace)
	})

	t.Run("changed_between_bisect_halves", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		poison := fmt.Sprintf("Work %03d", half+2)
		oldHandler, oldCalls := spyProvider(func(_ int, c embedCall) (int, string) {
			if c.model == "m" && strings.Contains(strings.Join(c.inputs, "\n"), poison) {
				return http.StatusBadRequest, rejectBody
			}
			return 0, ""
		})
		f := newIndexerFixture(t, n, oldHandler)
		m2Space := EmbeddingSpaceID(f.baseURL, "m2")
		hookAfterSaved(f, half, func(ctx context.Context) (bool, error) {
			_, err := f.settings.Save(ctx, EmbeddingUpdate{Enabled: true, BaseURL: f.baseURL, ModelID: "m2"})
			return true, err
		})

		f.x.RunOnce(ctx)

		// Only [0..16) (400) and [0..8) (200) ran; right half [8..16) never sent.
		if got := len(oldCalls()); got != 2 {
			t.Fatalf("calls during interrupted bisect = %d, want 2", got)
		}
		if got := f.rowCount(t, `vector IS NULL`); got != 0 {
			t.Fatalf("failure rows = %d, want 0", got)
		}
		if got := f.rowCount(t, `vector IS NOT NULL`); got != half {
			t.Fatalf("saved rows before model switch = %d, want %d", got, half)
		}

		f.x.RunOnce(ctx)
		assertAllEmbeddedInSpace(t, f, m2Space)
		for _, c := range oldCalls()[2:] {
			if c.model != "m2" {
				t.Fatalf("post-switch call used old model %q", c.model)
			}
		}
	})

	t.Run("changed_during_single_work_reject", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		var f *indexerFixture
		oldHandler, oldCalls := spyProvider(func(_ int, c embedCall) (int, string) {
			if !strings.Contains(strings.Join(c.inputs, "\n"), "Work 001") {
				return 0, ""
			}
			if len(c.inputs) == 1 {
				if _, err := f.settings.Save(ctx, EmbeddingUpdate{Enabled: false, BaseURL: f.baseURL, ModelID: "m"}); err != nil {
					t.Error(err)
				}
			}
			return http.StatusBadRequest, rejectBody
		})
		f = newIndexerFixture(t, 4, oldHandler)

		f.x.RunOnce(ctx)

		// [0..4) -> 400, [0..2) -> 400, [0..1) -> 200, [1..2) -> 400+disable; sibling [2..4) never called.
		if got := len(oldCalls()); got != 4 {
			t.Fatalf("calls = %d, want 4", got)
		}
		if got := f.rowCount(t, `vector IS NULL`); got != 0 {
			t.Fatalf("failure rows after disable = %d, want 0", got)
		}
		if got := f.rowCount(t, `vector IS NOT NULL`); got != 1 {
			t.Fatalf("saved rows = %d, want 1", got)
		}
	})
}
