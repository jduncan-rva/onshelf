package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/llm"
)

func TestHouseholdLLMSettingsAPI(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	store, err := llm.NewStore(context.Background(), conn, dir)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(Config{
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
	store, err := llm.NewStore(ctx, conn, dir)
	if err != nil {
		t.Fatal(err)
	}
	authStore := auth.NewStore(conn)
	lib := library.NewStore(conn, filepath.Join(dir, "covers"))
	newServer := func(s *llm.Store) *Server {
		return NewServer(Config{Auth: authStore, Library: lib, LLM: s})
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

	// Open a store against the same DB with a mismatched llm.key.
	otherDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(otherDir, llm.KeyFileName), bytes.Repeat([]byte{9}, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	foreign, err := llm.NewStore(ctx, conn, otherDir)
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
