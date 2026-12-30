package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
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
	"github.com/jduncan-rva/onshelf/internal/metadata"
	"github.com/jduncan-rva/onshelf/internal/secretkey"
	"github.com/jduncan-rva/onshelf/internal/tenant"
)

func apiMasterKey(t *testing.T, seed byte) *secretkey.MasterKey {
	t.Helper()
	m, err := secretkey.NewMasterKey(bytes.Repeat([]byte{seed}, secretkey.Size))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// testMasterKey is the fixed master key shared by this package's fixtures.
func testMasterKey(t *testing.T) *secretkey.MasterKey { return apiMasterKey(t, 1) }

// foreignMasterKey is a distinct valid key that cannot open testMasterKey blobs.
func foreignMasterKey(t *testing.T) *secretkey.MasterKey { return apiMasterKey(t, 9) }

func TestHouseholdLLMSettingsAPI(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	store, err := llm.NewStore(conn, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	srv := newTestServer(Config{
		Auth:    auth.NewStore(conn),
		Library: library.NewStore(conn, filepath.Join(dir, "covers")),
		LLM:     store,
	})

	const secret = "sk-household-secret-never-echoed"
	var gotAuth string
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		switch {
		case r.URL.Path != "/v1/chat/completions":
			http.NotFound(w, r)
		case gotAuth != "Bearer "+secret:
			http.Error(w, `{"error":"bad key `+gotAuth+`"}`, http.StatusUnauthorized)
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": `{"ok":true}`}}}})
		}
	}))
	t.Cleanup(mock.Close)

	do := func(method, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}
	setup := do(http.MethodPost, "/api/v1/auth/setup", `{"email":"admin@example.test","display_name":"Admin","password":"password123"}`, nil)
	if setup.Code != http.StatusCreated {
		t.Fatalf("setup: %d %s", setup.Code, setup.Body.String())
	}
	admin := setup.Result().Cookies()[0]
	if r := do(http.MethodPost, "/api/v1/users", `{"email":"member@example.test","display_name":"Member","password":"password123","role":"member"}`, admin); r.Code != http.StatusCreated {
		t.Fatalf("create member: %d %s", r.Code, r.Body.String())
	}
	login := do(http.MethodPost, "/api/v1/auth/login", `{"email":"member@example.test","password":"password123"}`, nil)
	if login.Code != http.StatusOK {
		t.Fatalf("login member: %d", login.Code)
	}
	member := login.Result().Cookies()[0]

	put := func(body string) *httptest.ResponseRecorder {
		return do(http.MethodPut, "/api/v1/household/llm", body, admin)
	}
	noLeak := func(rec *httptest.ResponseRecorder) {
		t.Helper()
		if strings.Contains(rec.Body.String(), secret) || strings.Contains(rec.Body.String(), "encrypted") {
			t.Fatalf("response leaked key material: %s", rec.Body.String())
		}
	}

	// Members get 403 on every route; anonymous gets 401.
	for _, rt := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/v1/household/llm", ""},
		{http.MethodPut, "/api/v1/household/llm", `{"enabled":false}`},
		{http.MethodPost, "/api/v1/household/llm/test", ""},
	} {
		if r := do(rt.method, rt.path, rt.body, member); r.Code != http.StatusForbidden {
			t.Fatalf("member %s %s: %d", rt.method, rt.path, r.Code)
		}
		if r := do(rt.method, rt.path, rt.body, nil); r.Code != http.StatusUnauthorized {
			t.Fatalf("anon %s %s: %d", rt.method, rt.path, r.Code)
		}
	}

	if r := do(http.MethodGet, "/api/v1/household/llm", "", admin); r.Code != http.StatusOK ||
		strings.TrimSpace(r.Body.String()) != `{"enabled":false,"base_url":"","model_id":"","suppress_reasoning":false,"api_key_set":false}` {
		t.Fatalf("default GET: %d %s", r.Code, r.Body.String())
	}
	if r := do(http.MethodPost, "/api/v1/household/llm/test", "", admin); r.Code != http.StatusConflict {
		t.Fatalf("test unconfigured: %d %s", r.Code, r.Body.String())
	}
	if r := put(`{"enabled":true,"base_url":"","model_id":"m"}`); r.Code != http.StatusBadRequest {
		t.Fatalf("invalid PUT: %d %s", r.Code, r.Body.String())
	}
	if r := put(`{"enabled":true,"api_key_set":true}`); r.Code != http.StatusBadRequest {
		t.Fatalf("unknown field PUT: %d %s", r.Code, r.Body.String())
	}

	// Save with a key: response reports api_key_set only.
	r := put(`{"enabled":true,"base_url":"` + mock.URL + `/v1","model_id":"m","suppress_reasoning":true,"api_key":"` + secret + `"}`)
	noLeak(r)
	var st llm.Settings
	if r.Code != http.StatusOK || json.Unmarshal(r.Body.Bytes(), &st) != nil || !st.APIKeySet || !st.Enabled || st.BaseURL != mock.URL+"/v1" {
		t.Fatalf("PUT with key: %d %s", r.Code, r.Body.String())
	}
	r = do(http.MethodGet, "/api/v1/household/llm", "", admin)
	noLeak(r)
	if !strings.Contains(r.Body.String(), `"api_key_set":true`) {
		t.Fatalf("GET after save: %s", r.Body.String())
	}

	// Test connection uses the decrypted key.
	r = do(http.MethodPost, "/api/v1/household/llm/test", "", admin)
	noLeak(r)
	if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"response_format":"json_schema"`) {
		t.Fatalf("test ok: %d %s", r.Code, r.Body.String())
	}

	// Keep (omitted api_key), then replace with a wrong key → auth_rejected, redacted.
	if r := put(`{"enabled":true,"base_url":"` + mock.URL + `/v1","model_id":"m"}`); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"api_key_set":true`) {
		t.Fatalf("keep PUT: %d %s", r.Code, r.Body.String())
	}
	if r := do(http.MethodPost, "/api/v1/household/llm/test", "", admin); r.Code != http.StatusOK || gotAuth != "Bearer "+secret {
		t.Fatalf("kept key test: %d %s", r.Code, r.Body.String())
	}
	if r := put(`{"enabled":true,"base_url":"` + mock.URL + `/v1","model_id":"m","api_key":"sk-wrong"}`); r.Code != http.StatusOK {
		t.Fatalf("replace PUT: %d", r.Code)
	}
	r = do(http.MethodPost, "/api/v1/household/llm/test", "", admin)
	if r.Code != http.StatusBadGateway || !strings.Contains(r.Body.String(), `"code":"auth_rejected"`) || strings.Contains(r.Body.String(), "sk-wrong") {
		t.Fatalf("auth rejected: %d %s", r.Code, r.Body.String())
	}

	// Wrong path → unknown_model; clearing the key sends no Authorization header.
	if r := put(`{"enabled":true,"base_url":"` + mock.URL + `","model_id":"m","api_key":""}`); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"api_key_set":false`) {
		t.Fatalf("clear PUT: %d %s", r.Code, r.Body.String())
	}
	r = do(http.MethodPost, "/api/v1/household/llm/test", "", admin)
	if r.Code != http.StatusBadGateway || !strings.Contains(r.Body.String(), `"code":"unknown_model"`) || gotAuth != "" {
		t.Fatalf("unknown model after clear: %d %s auth=%q", r.Code, r.Body.String(), gotAuth)
	}
	if r := do(http.MethodPost, "/api/v1/household/llm/test", `{"x":1}`, admin); r.Code != http.StatusBadRequest {
		t.Fatalf("test with body: %d", r.Code)
	}
}

func TestHouseholdLLMDecryptRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	store, err := llm.NewStore(conn, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	authStore := auth.NewStore(conn)
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	newServer := func(s *llm.Store) *Server {
		return newTestServer(Config{Auth: authStore, Library: lib, LLM: s})
	}
	srv := newServer(store)

	const (
		origKey        = "sk-household-original-secret"
		replacementKey = "sk-household-replacement-secret"
	)
	var gotAuth string
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		if gotAuth != "Bearer "+origKey && gotAuth != "Bearer "+replacementKey {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": `{"ok":true}`}}}})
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

	saveBody := func(key string) string {
		return `{"enabled":true,"base_url":"` + mock.URL + `/v1","model_id":"m","api_key":"` + key + `"}`
	}
	if r := do(srv, http.MethodPut, "/api/v1/household/llm", saveBody(origKey), admin); r.Code != http.StatusOK {
		t.Fatalf("initial PUT: %d %s", r.Code, r.Body.String())
	}
	var cipherBlob []byte
	if err := conn.QueryRowContext(ctx, `SELECT encrypted_api_key FROM household_llm_settings WHERE id = 1`).Scan(&cipherBlob); err != nil {
		t.Fatal(err)
	}
	cipherB64 := base64.StdEncoding.EncodeToString(cipherBlob)

	noLeak := func(rec *httptest.ResponseRecorder) {
		t.Helper()
		body := rec.Body.String()
		for _, needle := range []string{origKey, replacementKey, "encrypted", cipherB64} {
			if needle != "" && strings.Contains(body, needle) {
				t.Fatalf("response leaked key material: %s", body)
			}
		}
	}

	// Open a store against the same DB with a mismatched master key.
	foreign, err := llm.NewStore(conn, foreignMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	broken := newServer(foreign)

	// GET remains 200 OK with api_key_set: true and no leaked key or ciphertext material.
	r := do(broken, http.MethodGet, "/api/v1/household/llm", "", admin)
	noLeak(r)
	if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"api_key_set":true`) {
		t.Fatalf("GET with undecryptable key: %d %s", r.Code, r.Body.String())
	}

	// POST test returns 409 Conflict with actionable recovery guidance and no leak.
	r = do(broken, http.MethodPost, "/api/v1/household/llm/test", "", admin)
	noLeak(r)
	if r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), "save a new key") {
		t.Fatalf("test with undecryptable key: %d %s", r.Code, r.Body.String())
	}

	// Saving a replacement key under the mismatched key file restores 200 OK test operation.
	r = do(broken, http.MethodPut, "/api/v1/household/llm", saveBody(replacementKey), admin)
	noLeak(r)
	if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"api_key_set":true`) {
		t.Fatalf("recovery PUT: %d %s", r.Code, r.Body.String())
	}

	gotAuth = ""
	r = do(broken, http.MethodPost, "/api/v1/household/llm/test", "", admin)
	noLeak(r)
	if r.Code != http.StatusOK || gotAuth != "Bearer "+replacementKey {
		t.Fatalf("recovery test: %d %s auth=%q", r.Code, r.Body.String(), gotAuth)
	}
}

// TestHouseholdProviderSettingsRequireInstanceAdminInTenant proves a family
// admin without the control-registry grant cannot save or test any provider,
// while the instance admin can.
func TestHouseholdProviderSettingsRequireInstanceAdminInTenant(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	control, err := db.OpenControl(filepath.Join(dir, "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = control.Close() })
	pool, err := tenant.NewPool(dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	key := testMasterKey(t)
	router, err := NewTenantRouter(TenantRouterConfig{
		Control: control,
		Pool:    pool,
		Family: func(_ context.Context, id string, lease *tenant.Lease) (Config, error) {
			l, err := llm.NewFamilyStore(lease.DB, id, key)
			if err != nil {
				return Config{}, err
			}
			e, err := llm.NewFamilyEmbeddingStore(lease.DB, id, key)
			if err != nil {
				return Config{}, err
			}
			r, err := llm.NewFamilyRerankerStore(lease.DB, id, key)
			if err != nil {
				return Config{}, err
			}
			return Config{Library: library.NewStore(lease.DB, lease.CoversDir), LLM: l, Embeddings: e, Reranker: r}, nil
		},
		Resolver: metadata.NewResolver(metadata.Config{Disabled: true}),
	})
	if err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewServer(router)
	t.Cleanup(hs.Close)
	f := &routerFixture{t: t, url: hs.URL, router: router, dataDir: dir, control: control, pool: pool, logs: &lockedBuffer{}}

	var hits atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		http.Error(w, "nope", http.StatusTeapot)
	}))
	t.Cleanup(mock.Close)

	owner := f.signIn("/api/v1/auth/setup", "alice@example.test", "alice-pass-123", "Alice")
	f.addFamily("Bob Family", "bob@example.test", "bob-pass-456")
	bob := f.signIn("/api/v1/auth/login", "bob@example.test", "bob-pass-456", "")

	for _, name := range []string{"llm", "embeddings", "reranker"} {
		path := "/api/v1/household/" + name
		put := map[string]any{"enabled": true, "base_url": mock.URL, "model_id": "m"}
		before := f.want(http.StatusOK, "GET", path, bob, nil)
		hits.Store(0)

		f.want(http.StatusForbidden, "PUT", path, bob, put)
		f.want(http.StatusForbidden, "POST", path+"/test", bob, nil)
		if after := f.want(http.StatusOK, "GET", path, bob, nil); !bytes.Equal(before, after) {
			t.Errorf("%s: settings changed: %s -> %s", name, before, after)
		}
		if n := hits.Load(); n != 0 {
			t.Fatalf("%s: provider received %d requests from a non-instance admin", name, n)
		}

		f.want(http.StatusOK, "PUT", path, owner, put)
		if res, body := f.do("POST", path+"/test", owner, nil); res.StatusCode == http.StatusForbidden {
			t.Errorf("%s: instance admin test = 403: %s", name, body)
		}
	}
}

func TestHouseholdLLMTestRejectsNonOKPayload(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	store, err := llm.NewStore(conn, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	srv := newTestServer(Config{
		Auth:    auth.NewStore(conn),
		Library: library.NewStore(conn, filepath.Join(dir, "covers")),
		LLM:     store,
	})
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": `{}`}}}})
	}))
	t.Cleanup(mock.Close)

	do := func(method, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}
	setup := do(http.MethodPost, "/api/v1/auth/setup", `{"email":"admin@example.test","display_name":"Admin","password":"password123"}`, nil)
	if setup.Code != http.StatusCreated {
		t.Fatalf("setup: %d %s", setup.Code, setup.Body.String())
	}
	admin := setup.Result().Cookies()[0]
	if r := do(http.MethodPut, "/api/v1/household/llm", `{"enabled":true,"base_url":"`+mock.URL+`/v1","model_id":"m"}`, admin); r.Code != http.StatusOK {
		t.Fatalf("save: %d %s", r.Code, r.Body.String())
	}
	r := do(http.MethodPost, "/api/v1/household/llm/test", "", admin)
	if r.Code != http.StatusBadGateway || !strings.Contains(r.Body.String(), `"code":"bad_response"`) {
		t.Fatalf("test with {} = %d %s, want 502 bad_response", r.Code, r.Body.String())
	}
}
