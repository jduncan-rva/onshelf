package api

import (
	"bytes"
	"encoding/base64"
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

func TestHouseholdRerankerSettingsAPI(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	store, err := llm.NewRerankerStore(t.Context(), conn, dir)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(Config{Auth: auth.NewStore(conn), Library: library.NewStore(conn, filepath.Join(dir, "covers")), Reranker: store})

	const secret = "sk-reranker-secret-never-echoed"
	mode := "ok"
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path != "/v1/rerank":
			http.NotFound(w, r)
		case r.Header.Get("Authorization") != "Bearer "+secret:
			http.Error(w, "bad key "+r.Header.Get("Authorization"), http.StatusUnauthorized)
		case mode == "dup":
			_, _ = w.Write([]byte(`{"results":[{"index":0,"relevance_score":1},{"index":0,"relevance_score":2}]}`))
		default:
			_, _ = w.Write([]byte(`{"results":[{"index":1,"relevance_score":0.9},{"index":0,"relevance_score":0.1}]}`))
		}
	}))
	t.Cleanup(mock.Close)

	do := func(method, path, body string, c *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if c != nil {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}
	setup := do(http.MethodPost, "/api/v1/auth/setup", `{"email":"admin@example.test","display_name":"Admin","password":"password123"}`, nil)
	if setup.Code != http.StatusCreated {
		t.Fatalf("setup: %d", setup.Code)
	}
	admin := setup.Result().Cookies()[0]
	do(http.MethodPost, "/api/v1/users", `{"email":"member@example.test","display_name":"Member","password":"password123","role":"member"}`, admin)
	member := do(http.MethodPost, "/api/v1/auth/login", `{"email":"member@example.test","password":"password123"}`, nil).Result().Cookies()[0]

	const base = "/api/v1/household/reranker"
	for _, rt := range []struct{ method, path, body string }{
		{http.MethodGet, base, ""}, {http.MethodPut, base, `{"enabled":false}`}, {http.MethodPost, base + "/test", ""},
	} {
		if r := do(rt.method, rt.path, rt.body, member); r.Code != http.StatusForbidden {
			t.Fatalf("member %s %s: %d", rt.method, rt.path, r.Code)
		}
		if r := do(rt.method, rt.path, rt.body, nil); r.Code != http.StatusUnauthorized {
			t.Fatalf("anon %s %s: %d", rt.method, rt.path, r.Code)
		}
	}
	if r := do(http.MethodGet, base, "", admin); strings.TrimSpace(r.Body.String()) != `{"enabled":false,"base_url":"","model_id":"","api_key_set":false}` {
		t.Fatalf("default: %s", r.Body.String())
	}
	if r := do(http.MethodPost, base+"/test", "", admin); r.Code != http.StatusConflict {
		t.Fatalf("test unsaved: %d", r.Code)
	}

	r := do(http.MethodPut, base, `{"enabled":true,"base_url":"`+mock.URL+`/v1","model_id":"qwen3-reranker","api_key":"`+secret+`"}`, admin)
	if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"api_key_set":true`) || strings.Contains(r.Body.String(), secret) {
		t.Fatalf("put: %d %s", r.Code, r.Body.String())
	}
	r = do(http.MethodPost, base+"/test", "", admin)
	if r.Code != http.StatusOK || strings.TrimSpace(r.Body.String()) != `{"model_id":"qwen3-reranker","ok":true,"results":2}` {
		t.Fatalf("test ok: %d %s", r.Code, r.Body.String())
	}
	mode = "dup"
	if r = do(http.MethodPost, base+"/test", "", admin); r.Code != http.StatusBadGateway || !strings.Contains(r.Body.String(), `"code":"bad_response"`) {
		t.Fatalf("dup: %d %s", r.Code, r.Body.String())
	}
	// Keep (omit), then clear: the mock rejects the call without the key.
	if r = do(http.MethodPut, base, `{"enabled":true,"base_url":"`+mock.URL+`/v1","model_id":"qwen3-reranker"}`, admin); !strings.Contains(r.Body.String(), `"api_key_set":true`) {
		t.Fatalf("keep: %s", r.Body.String())
	}
	if r = do(http.MethodPut, base, `{"enabled":true,"base_url":"`+mock.URL+`/v1","model_id":"qwen3-reranker","api_key":""}`, admin); !strings.Contains(r.Body.String(), `"api_key_set":false`) {
		t.Fatalf("clear: %s", r.Body.String())
	}
	r = do(http.MethodPost, base+"/test", "", admin)
	if r.Code != http.StatusBadGateway || !strings.Contains(r.Body.String(), `"code":"auth_rejected"`) || strings.Contains(r.Body.String(), "bad key") {
		t.Fatalf("auth rejected: %d %s", r.Code, r.Body.String())
	}
	if r = do(http.MethodPut, base, `{"enabled":true,"base_url":"","model_id":"m"}`, admin); r.Code != http.StatusBadRequest {
		t.Fatalf("invalid: %d", r.Code)
	}
}

func TestHouseholdRerankerSettingsDecryptRecovery(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	store, err := llm.NewRerankerStore(t.Context(), conn, dir)
	if err != nil {
		t.Fatal(err)
	}
	newServer := func(rs *llm.RerankerStore) *Server {
		return NewServer(Config{Auth: auth.NewStore(conn), Library: library.NewStore(conn, filepath.Join(dir, "covers")), Reranker: rs})
	}
	srv := newServer(store)

	const oldSecret = "sk-reranker-old-secret"
	const newSecret = "sk-reranker-new-secret"
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/rerank" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+newSecret {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"results":[{"index":1,"relevance_score":0.9},{"index":0,"relevance_score":0.1}]}`))
	}))
	t.Cleanup(mock.Close)

	do := func(s *Server, method, path, body string, c *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if c != nil {
			req.AddCookie(c)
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

	const base = "/api/v1/household/reranker"
	if r := do(srv, http.MethodPut, base, `{"enabled":true,"base_url":"`+mock.URL+`/v1","model_id":"qwen3-reranker","api_key":"`+oldSecret+`"}`, admin); r.Code != http.StatusOK {
		t.Fatalf("seed PUT: %d %s", r.Code, r.Body.String())
	}
	var ciphertext []byte
	if err := conn.QueryRowContext(t.Context(), `SELECT encrypted_api_key FROM household_reranker_settings WHERE id = 1`).Scan(&ciphertext); err != nil {
		t.Fatal(err)
	}
	b64Cipher := base64.StdEncoding.EncodeToString(ciphertext)

	otherDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(otherDir, llm.RerankerKeyFileName), bytes.Repeat([]byte{9}, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	foreign, err := llm.NewRerankerStore(t.Context(), conn, otherDir)
	if err != nil {
		t.Fatal(err)
	}
	broken := newServer(foreign)

	noLeak := func(rec *httptest.ResponseRecorder) {
		t.Helper()
		body := rec.Body.String()
		if strings.Contains(body, oldSecret) || strings.Contains(body, newSecret) || strings.Contains(body, "encrypted") || (b64Cipher != "" && strings.Contains(body, b64Cipher)) {
			t.Fatalf("response leaked key or ciphertext material: %s", body)
		}
	}

	r := do(broken, http.MethodGet, base, "", admin)
	noLeak(r)
	if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"api_key_set":true`) {
		t.Fatalf("GET with undecryptable key: %d %s", r.Code, r.Body.String())
	}
	r = do(broken, http.MethodPost, base+"/test", "", admin)
	noLeak(r)
	if r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), "save a new key") {
		t.Fatalf("test with undecryptable key: %d %s", r.Code, r.Body.String())
	}

	// Replacing the key via PUT restores normal operation.
	r = do(broken, http.MethodPut, base, `{"enabled":true,"base_url":"`+mock.URL+`/v1","model_id":"qwen3-reranker","api_key":"`+newSecret+`"}`, admin)
	noLeak(r)
	if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"api_key_set":true`) {
		t.Fatalf("recovery PUT: %d %s", r.Code, r.Body.String())
	}
	r = do(broken, http.MethodPost, base+"/test", "", admin)
	noLeak(r)
	if r.Code != http.StatusOK || strings.TrimSpace(r.Body.String()) != `{"model_id":"qwen3-reranker","ok":true,"results":2}` {
		t.Fatalf("test after recovery: %d %s", r.Code, r.Body.String())
	}
}
