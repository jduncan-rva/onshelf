package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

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

	settings, err := NewEmbeddingStore(ctx, conn, dir)
	if err != nil {
		t.Fatal(err)
	}
	save := func(enabled bool, model string) {
		t.Helper()
		if _, err := settings.Save(ctx, EmbeddingUpdate{Enabled: enabled, BaseURL: srv.URL, ModelID: model}); err != nil {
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
	x.ProcessPending()
	if b := takeBatches(); len(b) != 0 {
		t.Fatalf("disabled indexer called provider: %v", b)
	}

	save(true, "m1")
	x.ProcessPending()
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
	if vecs, err := lib.WorkEmbeddings(ctx, "m1", ids); err != nil || len(vecs) != 2 {
		t.Fatalf("m1 vectors = %d, %v", len(vecs), err)
	}

	// Unchanged catalog text (even with new personal state) is skipped.
	reflection2 := "changed reflection"
	if _, err := lib.UpsertUserState(ctx, admin.ID, w1.ID, library.UserStateInput{Reflection: &reflection2}); err != nil {
		t.Fatal(err)
	}
	x.ProcessPending()
	if b := takeBatches(); len(b) != 0 {
		t.Fatalf("unchanged works re-embedded: %v", b)
	}

	// Catalog metadata change re-embeds only that work.
	describe(w1.ID, "A diplomat on Gethen.")
	x.ProcessPending()
	if b := takeBatches(); len(b) != 1 || len(b[0]) != 1 || !strings.Contains(b[0][0], "A diplomat on Gethen.") {
		t.Fatalf("metadata change batches = %v", b)
	}

	// Model change re-embeds everything under the new model.
	save(true, "m2")
	x.ProcessPending()
	if b := takeBatches(); len(b) != 1 || len(b[0]) != 2 {
		t.Fatalf("model change batches = %v", b)
	}
	if vecs, err := lib.WorkEmbeddings(ctx, "m2", ids); err != nil || len(vecs) != 2 {
		t.Fatalf("m2 vectors = %d, %v", len(vecs), err)
	}

	// A failed batch records a redacted error and backs off instead of retrying immediately.
	mu.Lock()
	fail = true
	mu.Unlock()
	describe(w2.ID, "Time travel to antebellum Maryland.")
	x.ProcessPending()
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
	x.ProcessPending()
	if b := takeBatches(); len(b) != 0 {
		t.Fatalf("backoff ignored: %v", b)
	}

	// Disabling stops indexing even with changed works.
	save(false, "m2")
	describe(w1.ID, "Yet another synopsis.")
	x.ProcessPending()
	if b := takeBatches(); len(b) != 0 {
		t.Fatalf("disabled indexer called provider: %v", b)
	}
}
