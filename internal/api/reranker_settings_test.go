package api

import (
	"bytes"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"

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
	store, err := llm.NewFamilyRerankerStore(conn, fixtureFamilyID, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	authStore := auth.NewStore(conn)
	srv := newTestServer(t, Config{Auth: authStore, Library: library.NewStore(conn, filepath.Join(dir, "covers")), Reranker: store})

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
	adminUser, err := authStore.CreateUser(t.Context(), "admin@example.test", "Admin", "password123", "admin")
	if err != nil {
		t.Fatal(err)
	}
	srv.grantInstanceAdmin(t, adminUser.ID)
	memberUser, err := authStore.CreateUser(t.Context(), "member@example.test", "Member", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	admin := sessionCookieFor(t, authStore, adminUser.ID)
	member := sessionCookieFor(t, authStore, memberUser.ID)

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
	store, err := llm.NewFamilyRerankerStore(conn, fixtureFamilyID, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	authStore := auth.NewStore(conn)
	newServer := func(rs *llm.RerankerStore) *testServer {
		return newTestServer(t, Config{Auth: authStore, Library: library.NewStore(conn, filepath.Join(dir, "covers")), Reranker: rs})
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

	do := func(s *testServer, method, path, body string, c *http.Cookie) *httptest.ResponseRecorder {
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

	adminUser, err := authStore.CreateUser(t.Context(), "admin@example.test", "Admin", "password123", "admin")
	if err != nil {
		t.Fatal(err)
	}
	srv.grantInstanceAdmin(t, adminUser.ID)
	admin := sessionCookieFor(t, authStore, adminUser.ID)

	const base = "/api/v1/household/reranker"
	if r := do(srv, http.MethodPut, base, `{"enabled":true,"base_url":"`+mock.URL+`/v1","model_id":"qwen3-reranker","api_key":"`+oldSecret+`"}`, admin); r.Code != http.StatusOK {
		t.Fatalf("seed PUT: %d %s", r.Code, r.Body.String())
	}
	var ciphertext []byte
	if err := conn.QueryRowContext(t.Context(), `SELECT encrypted_api_key FROM household_reranker_settings WHERE id = 1`).Scan(&ciphertext); err != nil {
		t.Fatal(err)
	}
	b64Cipher := base64.StdEncoding.EncodeToString(ciphertext)

	foreign, err := llm.NewFamilyRerankerStore(conn, fixtureFamilyID, foreignMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	broken := newServer(foreign)
	broken.grantInstanceAdmin(t, adminUser.ID)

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

func TestHouseholdRerankerTestBodyGuard(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	store, err := llm.NewFamilyRerankerStore(conn, fixtureFamilyID, testMasterKey(t))
	if err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"results":[{"index":1,"relevance_score":0.9},{"index":0,"relevance_score":0.1}]}`))
	}))
	t.Cleanup(mock.Close)
	if _, err := store.Save(t.Context(), llm.RerankerUpdate{Enabled: true, BaseURL: mock.URL + "/v1", ModelID: "qwen3-reranker"}); err != nil {
		t.Fatal(err)
	}
	authStore := auth.NewStore(conn)
	srv := newTestServer(t, Config{Auth: authStore, Library: library.NewStore(conn, filepath.Join(dir, "covers")), Reranker: store})
	adminUser, err := authStore.CreateUser(t.Context(), "admin@example.test", "Admin", "password123", "admin")
	if err != nil {
		t.Fatal(err)
	}
	srv.grantInstanceAdmin(t, adminUser.ID)
	admin := sessionCookieFor(t, authStore, adminUser.ID)

	post := func(body io.Reader) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/household/reranker/test", body)
		req.AddCookie(admin)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// Empty and whitespace-only bodies are accepted and reach the provider.
	// The Unicode no-break space is split across one-byte reads so the check
	// must not depend on read chunking.
	if r := post(nil); r.Code != http.StatusOK {
		t.Fatalf("empty body: %d %s", r.Code, r.Body.String())
	}
	if r := post(strings.NewReader(" \n\t ")); r.Code != http.StatusOK {
		t.Fatalf("whitespace body: %d %s", r.Code, r.Body.String())
	}
	if r := post(iotest.OneByteReader(strings.NewReader(strings.Repeat(" ", 4095) + "\u00a0"))); r.Code != http.StatusOK {
		t.Fatalf("split unicode whitespace body: %d %s", r.Code, r.Body.String())
	}
	if got := hits.Load(); got != 3 {
		t.Fatalf("provider hits after accepted bodies = %d, want 3", got)
	}

	// Content after a >1 KiB whitespace prefix and a body read error are both
	// rejected without contacting the provider.
	if r := post(strings.NewReader(strings.Repeat(" ", 2048) + "{}")); r.Code != http.StatusBadRequest {
		t.Fatalf("padded body: %d %s", r.Code, r.Body.String())
	}
	if r := post(errBody{}); r.Code != http.StatusBadRequest {
		t.Fatalf("body read error: %d %s", r.Code, r.Body.String())
	}
	if got := hits.Load(); got != 3 {
		t.Fatalf("rejected bodies reached provider: hits = %d, want 3", got)
	}
}
