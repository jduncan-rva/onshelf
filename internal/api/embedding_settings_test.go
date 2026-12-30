package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/llm"
)

func TestHouseholdEmbeddingSettingsAPI(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	store, err := llm.NewEmbeddingStore(conn, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	newServer := func(es *llm.EmbeddingStore) *Server {
		return newTestServer(Config{Auth: auth.NewStore(conn), Library: lib, Embeddings: es})
	}
	srv := newServer(store)

	const secret = "sk-embedding-secret-never-echoed"
	var gotAuth string
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		switch {
		case r.URL.Path != "/v1/embeddings":
			http.NotFound(w, r)
		case gotAuth != "Bearer "+secret:
			http.Error(w, `{"error":"bad key `+gotAuth+`"}`, http.StatusUnauthorized)
		default:
			_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[0.1,0.2,0.3]}]}`))
		}
	}))
	t.Cleanup(mock.Close)

	do := func(s *Server, method, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		return rec
	}
	setup := do(srv, http.MethodPost, "/api/v1/auth/setup", `{"email":"admin@example.test","display_name":"Admin","password":"password123"}`, nil)
	if setup.Code != http.StatusCreated {
		t.Fatalf("setup: %d %s", setup.Code, setup.Body.String())
	}
	admin := setup.Result().Cookies()[0]
	if r := do(srv, http.MethodPost, "/api/v1/users", `{"email":"member@example.test","display_name":"Member","password":"password123","role":"member"}`, admin); r.Code != http.StatusCreated {
		t.Fatalf("create member: %d %s", r.Code, r.Body.String())
	}
	login := do(srv, http.MethodPost, "/api/v1/auth/login", `{"email":"member@example.test","password":"password123"}`, nil)
	if login.Code != http.StatusOK {
		t.Fatalf("login member: %d", login.Code)
	}
	member := login.Result().Cookies()[0]
	users, err := auth.NewStore(conn).ListUsers(ctx)
	if err != nil || len(users) == 0 {
		t.Fatal(err)
	}
	if _, err := lib.CreateWork(ctx, users[0].ID, library.CreateWorkInput{Title: "Piranesi", Authors: []string{"Susanna Clarke"}, Owned: true}); err != nil {
		t.Fatal(err)
	}

	noLeak := func(rec *httptest.ResponseRecorder) {
		t.Helper()
		if strings.Contains(rec.Body.String(), secret) || strings.Contains(rec.Body.String(), "encrypted") {
			t.Fatalf("response leaked key material: %s", rec.Body.String())
		}
	}
	put := func(body string) *httptest.ResponseRecorder {
		return do(srv, http.MethodPut, "/api/v1/household/embeddings", body, admin)
	}

	for _, rt := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/v1/household/embeddings", ""},
		{http.MethodPut, "/api/v1/household/embeddings", `{"enabled":false}`},
		{http.MethodPost, "/api/v1/household/embeddings/test", ""},
		{http.MethodPost, "/api/v1/household/embeddings/backfill", ""},
	} {
		if r := do(srv, rt.method, rt.path, rt.body, member); r.Code != http.StatusForbidden {
			t.Fatalf("member %s %s: %d", rt.method, rt.path, r.Code)
		}
		if r := do(srv, rt.method, rt.path, rt.body, nil); r.Code != http.StatusUnauthorized {
			t.Fatalf("anon %s %s: %d", rt.method, rt.path, r.Code)
		}
	}

	if r := do(srv, http.MethodGet, "/api/v1/household/embeddings", "", admin); r.Code != http.StatusOK ||
		strings.TrimSpace(r.Body.String()) != `{"enabled":false,"base_url":"","model_id":"","api_key_set":false}` {
		t.Fatalf("default GET: %d %s", r.Code, r.Body.String())
	}
	if r := do(srv, http.MethodPost, "/api/v1/household/embeddings/test", "", admin); r.Code != http.StatusConflict {
		t.Fatalf("test unconfigured: %d %s", r.Code, r.Body.String())
	}
	if r := do(srv, http.MethodPost, "/api/v1/household/embeddings/backfill", "", admin); r.Code != http.StatusConflict {
		t.Fatalf("backfill disabled: %d %s", r.Code, r.Body.String())
	}
	if r := put(`{"enabled":true,"base_url":"","model_id":"m"}`); r.Code != http.StatusBadRequest {
		t.Fatalf("invalid PUT: %d %s", r.Code, r.Body.String())
	}
	if r := put(`{"enabled":true,"api_key_set":true}`); r.Code != http.StatusBadRequest {
		t.Fatalf("unknown field PUT: %d %s", r.Code, r.Body.String())
	}

	r := put(`{"enabled":true,"base_url":"` + mock.URL + `/v1","model_id":"embed-m","api_key":"` + secret + `"}`)
	noLeak(r)
	var st llm.EmbeddingSettings
	if r.Code != http.StatusOK || json.Unmarshal(r.Body.Bytes(), &st) != nil || !st.APIKeySet || !st.Enabled || st.BaseURL != mock.URL+"/v1" {
		t.Fatalf("PUT with key: %d %s", r.Code, r.Body.String())
	}
	if r := do(srv, http.MethodGet, "/api/v1/household/embeddings", "", admin); !strings.Contains(r.Body.String(), `"api_key_set":true`) {
		t.Fatalf("GET after save: %s", r.Body.String())
	} else {
		noLeak(r)
	}

	r = do(srv, http.MethodPost, "/api/v1/household/embeddings/test", "", admin)
	noLeak(r)
	if r.Code != http.StatusOK || strings.TrimSpace(r.Body.String()) != `{"dimensions":3,"model_id":"embed-m","ok":true}` {
		t.Fatalf("test ok: %d %s", r.Code, r.Body.String())
	}

	// Backfill reports the works the indexer will embed (nil indexer only skips the wake).
	if r := do(srv, http.MethodPost, "/api/v1/household/embeddings/backfill", "", admin); r.Code != http.StatusAccepted || strings.TrimSpace(r.Body.String()) != `{"queued":1}` {
		t.Fatalf("backfill: %d %s", r.Code, r.Body.String())
	}
	if r := do(srv, http.MethodPost, "/api/v1/household/embeddings/backfill", `{"x":1}`, admin); r.Code != http.StatusBadRequest {
		t.Fatalf("backfill with body: %d", r.Code)
	}

	// Once embedded under the current space, backfill queues nothing, even after
	// rotating the API key; changing only base_url re-queues the work.
	spaceV1 := llm.EmbeddingSpaceID(mock.URL+"/v1", "embed-m")
	spaceV2 := llm.EmbeddingSpaceID(mock.URL+"/v2", "embed-m")
	jobs, err := lib.ListWorkEmbeddingJobsAfter(ctx, spaceV1, library.EmbeddingCursor{}, 0)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs: %d %v", len(jobs), err)
	}
	if err := lib.SaveWorkEmbeddings(ctx, spaceV1, jobs, [][]float32{{0.1, 0.2, 0.3}}); err != nil {
		t.Fatal(err)
	}
	if r := do(srv, http.MethodPost, "/api/v1/household/embeddings/backfill", "", admin); r.Code != http.StatusAccepted || strings.TrimSpace(r.Body.String()) != `{"queued":0}` {
		t.Fatalf("backfill up to date: %d %s", r.Code, r.Body.String())
	}
	if r := put(`{"enabled":true,"base_url":"` + mock.URL + `/v1","model_id":"embed-m","api_key":"sk-rotated"}`); r.Code != http.StatusOK || strings.Contains(r.Body.String(), spaceV1) {
		t.Fatalf("rotate key PUT: %d %s", r.Code, r.Body.String())
	}
	if r := do(srv, http.MethodPost, "/api/v1/household/embeddings/backfill", "", admin); r.Code != http.StatusAccepted || strings.TrimSpace(r.Body.String()) != `{"queued":0}` {
		t.Fatalf("backfill after key rotation: %d %s", r.Code, r.Body.String())
	}
	if r := put(`{"enabled":true,"base_url":"` + mock.URL + `/v2","model_id":"embed-m"}`); r.Code != http.StatusOK || strings.Contains(r.Body.String(), spaceV2) {
		t.Fatalf("change base_url PUT: %d %s", r.Code, r.Body.String())
	}
	if r := do(srv, http.MethodPost, "/api/v1/household/embeddings/backfill", "", admin); r.Code != http.StatusAccepted || strings.TrimSpace(r.Body.String()) != `{"queued":1}` {
		t.Fatalf("backfill after base_url change: %d %s", r.Code, r.Body.String())
	}
	if r := do(srv, http.MethodGet, "/api/v1/household/embeddings", "", admin); r.Code != http.StatusOK || strings.Contains(r.Body.String(), spaceV2) || !strings.Contains(r.Body.String(), `"model_id":"embed-m"`) {
		t.Fatalf("GET must expose plain model_id only: %d %s", r.Code, r.Body.String())
	}

	// A wrong key is rejected upstream; the diagnostic is redacted (no key, no upstream body).
	if r := put(`{"enabled":true,"base_url":"` + mock.URL + `/v1","model_id":"embed-m","api_key":"sk-wrong"}`); r.Code != http.StatusOK {
		t.Fatalf("replace PUT: %d", r.Code)
	}
	r = do(srv, http.MethodPost, "/api/v1/household/embeddings/test", "", admin)
	if r.Code != http.StatusBadGateway || !strings.Contains(r.Body.String(), `"code":"auth_rejected"`) || strings.Contains(r.Body.String(), "sk-wrong") || strings.Contains(r.Body.String(), "bad key") {
		t.Fatalf("auth rejected: %d %s", r.Code, r.Body.String())
	}

	// A key that no longer decrypts: GET stays redacted, test reports a 409 to re-save the key.
	foreign, err := llm.NewEmbeddingStore(conn, foreignMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	broken := newServer(foreign)
	if r := do(broken, http.MethodGet, "/api/v1/household/embeddings", "", admin); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"api_key_set":true`) {
		t.Fatalf("GET with undecryptable key: %d %s", r.Code, r.Body.String())
	}
	if r := do(broken, http.MethodPost, "/api/v1/household/embeddings/test", "", admin); r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), "save a new key") {
		t.Fatalf("test with undecryptable key: %d %s", r.Code, r.Body.String())
	}
}

func TestHouseholdEmbeddingBackfillQueuedCount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	store, err := llm.NewEmbeddingStore(conn, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	authStore := auth.NewStore(conn)
	srv := newTestServer(Config{Auth: authStore, Library: lib, Embeddings: store})

	var wakes atomic.Int32
	do := func(method, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		req = req.WithContext(WithWorkerWake(req.Context(), func() { wakes.Add(1) }))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	setup := do(http.MethodPost, "/api/v1/auth/setup", `{"email":"admin@example.test","display_name":"Admin","password":"password123"}`, nil)
	if setup.Code != http.StatusCreated {
		t.Fatalf("setup: %d %s", setup.Code, setup.Body.String())
	}
	admin := setup.Result().Cookies()[0]
	users, err := authStore.ListUsers(ctx)
	if err != nil || len(users) == 0 {
		t.Fatal(err)
	}
	userID := users[0].ID

	const baseURL = "https://embed.example.test/v1"
	const modelID = "embed-m"
	if r := do(http.MethodPut, "/api/v1/household/embeddings", fmt.Sprintf(`{"enabled":true,"base_url":%q,"model_id":%q}`, baseURL, modelID), admin); r.Code != http.StatusOK {
		t.Fatalf("PUT settings: %d %s", r.Code, r.Body.String())
	}
	wakes.Store(0)
	space := llm.EmbeddingSpaceID(baseURL, modelID)

	create := func(title string, authors ...string) string {
		t.Helper()
		w, err := lib.CreateWork(ctx, userID, library.CreateWorkInput{Title: title, Authors: authors, Owned: true})
		if err != nil {
			t.Fatal(err)
		}
		return w.ID
	}
	save := func(model, workID string) {
		t.Helper()
		jobs, err := lib.ListWorkEmbeddingJobsAfter(ctx, model, library.EmbeddingCursor{}, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, j := range jobs {
			if j.WorkID == workID {
				if err := lib.SaveWorkEmbeddings(ctx, model, []library.EmbeddingJob{j}, [][]float32{{0.1, 0.2}}); err != nil {
					t.Fatal(err)
				}
				return
			}
		}
		t.Fatalf("work %s not pending for %s", workID, model)
	}

	// More eligible works than one indexer batch (16): 17 missing + 1 other-space + 1 changed + 1 failed (reset) = 20.
	const missingCount = 17
	for i := range missingCount {
		_ = create(fmt.Sprintf("Missing %d", i))
	}
	otherSpace := create("Other Space")
	save(llm.EmbeddingSpaceID(baseURL, "other-m"), otherSpace)
	changed := create("Changed Before")
	save(space, changed)
	if _, err := conn.ExecContext(ctx, `UPDATE works SET title = 'Changed After' WHERE id = ?`, changed); err != nil {
		t.Fatal(err)
	}
	failed := create("Failed Work")
	jobs, err := lib.ListWorkEmbeddingJobsAfter(ctx, space, library.EmbeddingCursor{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range jobs {
		if j.WorkID == failed {
			if err := lib.FailWorkEmbeddings(ctx, space, []library.EmbeddingJob{j}, "provider down"); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Excluded works: placeholder ISBN, up-to-date vector, and whitespace-only edit.
	_ = create("ISBN 9780441172719")
	current := create("Current", "Ada")
	save(space, current)
	unchanged := create("Unchanged", "Grace")
	save(space, unchanged)
	if _, err := conn.ExecContext(ctx, `UPDATE authors SET name = '  Grace  ' WHERE id IN (SELECT author_id FROM work_authors WHERE work_id = ?)`, unchanged); err != nil {
		t.Fatal(err)
	}

	r := do(http.MethodPost, "/api/v1/household/embeddings/backfill", "", admin)
	const wantQueued = missingCount + 3
	if r.Code != http.StatusAccepted || strings.TrimSpace(r.Body.String()) != fmt.Sprintf(`{"queued":%d}`, wantQueued) {
		t.Fatalf("backfill: %d %s (want queued=%d)", r.Code, r.Body.String(), wantQueued)
	}
	if wakes.Load() != 1 {
		t.Fatalf("backfill wake count = %d, want 1", wakes.Load())
	}
	var failureRows int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_embeddings WHERE vector IS NULL`).Scan(&failureRows); err != nil || failureRows != 0 {
		t.Fatalf("failure rows after backfill = %d, %v", failureRows, err)
	}
}
