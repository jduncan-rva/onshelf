package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/audiobookshelf"
	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/metadata"
)

const (
	testAliceSecret     = "abs_secret_alice_token_never_echo"
	testRawUpstreamLeak = "UPSTREAM_RAW_ERROR_SECRET_PAYLOAD"
	// testAliceReplacementToken is accepted by the mock upstream after Alice re-saves her token.
	testAliceReplacementToken = "abs_secret_alice_replacement_never_echo"
	// testBobABSToken is Bob's Audiobookshelf token; the mock accepts it alongside Alice's.
	testBobABSToken = "abs_secret_bob_token_never_echo"
)

type apiTestHarness struct {
	t   *testing.T
	srv *testServer
	db  *sql.DB
	// aliceID and bobID identify the two fixture users created by setupEnabledAPIHarness.
	aliceID string
	bobID   string
}

func (h *apiTestHarness) doRaw(method, path, rawBody, bearer string) *httptest.ResponseRecorder {
	var buf bytes.Buffer
	if rawBody != "" {
		buf.WriteString(rawBody)
	}
	req := httptest.NewRequest(method, path, &buf)
	if rawBody != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	h.srv.ServeHTTP(rec, req)
	return rec
}

func (h *apiTestHarness) doJSON(method, path string, body any, bearer string) *httptest.ResponseRecorder {
	if body == nil {
		return h.doRaw(method, path, "", bearer)
	}
	raw, _ := json.Marshal(body)
	return h.doRaw(method, path, string(raw), bearer)
}

// assertNoLeak fails if the response body echoes a known secret or any of the extra needles (e.g. ciphertext).
func (h *apiTestHarness) assertNoLeak(rec *httptest.ResponseRecorder, extra ...string) {
	h.t.Helper()
	body := rec.Body.String()
	needles := append([]string{testAliceSecret, testAliceReplacementToken, testBobABSToken, testRawUpstreamLeak}, extra...)
	for _, n := range needles {
		if strings.Contains(body, n) {
			h.t.Fatalf("response leaked secret content (status=%d): %s", rec.Code, body)
		}
	}
}

// connRow is the stored Audiobookshelf connection state for one user, read directly from SQL.
type connRow struct {
	ServerURL  string
	Blob       []byte
	LastSyncAt sql.NullString
	LastError  string
}

func (h *apiTestHarness) connRow(userID string) connRow {
	h.t.Helper()
	var r connRow
	err := h.db.QueryRow(`SELECT server_url, encrypted_token, last_sync_at, last_error
		FROM audiobookshelf_connections WHERE user_id = ?`, userID).Scan(&r.ServerURL, &r.Blob, &r.LastSyncAt, &r.LastError)
	if err != nil {
		h.t.Fatalf("read connection row for %s: %v", userID, err)
	}
	return r
}

func (h *apiTestHarness) countAudiobookRuns(userID string) int {
	h.t.Helper()
	var n int
	if err := h.db.QueryRow(`SELECT COUNT(1) FROM read_runs WHERE user_id = ? AND source = 'audiobookshelf'`, userID).Scan(&n); err != nil {
		h.t.Fatalf("count audiobook runs for %s: %v", userID, err)
	}
	return n
}

func createUserAndToken(t *testing.T, authStore *auth.Store, email, name, role string, first bool) (*auth.User, string) {
	t.Helper()
	var u *auth.User
	var err error
	if first {
		u, err = authStore.SetupAdmin(t.Context(), email, name, "password123")
	} else {
		u, err = authStore.CreateUser(t.Context(), email, name, "password123", role)
	}
	if err != nil {
		t.Fatalf("create user %s: %v", email, err)
	}
	_, tok, err := authStore.CreateAPIKey(t.Context(), u.ID, "test")
	if err != nil {
		t.Fatalf("create api key %s: %v", email, err)
	}
	return u, tok
}

func TestAudiobookshelfDisabledAllowlist(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	authStore := auth.NewStore(conn)
	libStore := library.NewStore(conn, filepath.Join(dir, "covers"))
	_, token := createUserAndToken(t, authStore, "alice@example.test", "Alice", "admin", true)
	mock := startMockAPIABS(t)

	// Link credentials while the allowlist still permits the mock server.
	enabled, err := audiobookshelf.NewService(audiobookshelf.Config{
		DB: conn, Library: libStore, MasterKey: testMasterKey(t), AllowedURLsEnv: mock.srv.URL + "/",
	})
	if err != nil {
		t.Fatalf("new enabled service: %v", err)
	}
	linkH := &apiTestHarness{t: t, srv: newTestServer(t, Config{
		Auth: authStore, Library: libStore, Resolver: metadata.NewResolver(metadata.Config{Disabled: true}), Audiobookshelf: enabled,
	})}
	if r := linkH.doJSON("PUT", "/api/v1/audiobookshelf", map[string]string{
		"server_url": mock.srv.URL + "/", "token": testAliceSecret,
	}, token); r.Code != http.StatusOK {
		t.Fatalf("link PUT = %d: %s", r.Code, r.Body.String())
	}

	// Same database, allowlist cleared.
	disabled, err := audiobookshelf.NewService(audiobookshelf.Config{
		DB: conn, Library: libStore, MasterKey: testMasterKey(t), AllowedURLsEnv: "",
	})
	if err != nil {
		t.Fatalf("new disabled service: %v", err)
	}
	h := &apiTestHarness{t: t, srv: newTestServer(t, Config{
		Auth: authStore, Library: libStore, Resolver: metadata.NewResolver(metadata.Config{Disabled: true}), Audiobookshelf: disabled,
	})}

	if r := h.doJSON("GET", "/api/v1/audiobookshelf", nil, ""); r.Code != http.StatusUnauthorized {
		t.Fatalf("unauth GET = %d, want 401", r.Code)
	}
	getRec := h.doJSON("GET", "/api/v1/audiobookshelf", nil, token)
	if getRec.Code != http.StatusOK {
		t.Fatalf("disabled GET = %d: %s", getRec.Code, getRec.Body.String())
	}
	h.assertNoLeak(getRec)
	var st audiobookshelf.Status
	if err := json.Unmarshal(getRec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if !st.Linked || st.AllowedServerURLs == nil || len(st.AllowedServerURLs) != 0 {
		t.Fatalf("disabled GET status = %+v, want linked with empty non-nil allowed_server_urls", st)
	}

	if r := h.doJSON("PUT", "/api/v1/audiobookshelf", map[string]string{"server_url": mock.srv.URL, "token": ""}, token); r.Code != http.StatusBadRequest {
		t.Fatalf("empty token PUT = %d, want 400", r.Code)
	}
	if r := h.doJSON("PUT", "/api/v1/audiobookshelf", map[string]string{"server_url": mock.srv.URL, "token": "tok"}, token); r.Code != http.StatusServiceUnavailable {
		t.Fatalf("disabled PUT = %d, want 503", r.Code)
	}
	if r := h.doJSON("POST", "/api/v1/audiobookshelf/test", nil, token); r.Code != http.StatusServiceUnavailable {
		t.Fatalf("disabled POST /test = %d, want 503", r.Code)
	}
	if r := h.doJSON("POST", "/api/v1/audiobookshelf/sync", nil, token); r.Code != http.StatusServiceUnavailable {
		t.Fatalf("disabled POST /sync = %d, want 503", r.Code)
	}

	if r := h.doJSON("DELETE", "/api/v1/audiobookshelf", nil, token); r.Code != http.StatusNoContent {
		t.Fatalf("disabled DELETE = %d, want 204: %s", r.Code, r.Body.String())
	}
	afterDelete := h.doJSON("GET", "/api/v1/audiobookshelf", nil, token)
	var afterSt audiobookshelf.Status
	_ = json.Unmarshal(afterDelete.Body.Bytes(), &afterSt)
	if afterDelete.Code != http.StatusOK || afterSt.Linked {
		t.Fatalf("GET after disabled DELETE = %d %+v, want 200 unlinked", afterDelete.Code, afterSt)
	}
}

type mockAPIABS struct {
	srv         *httptest.Server
	mode        atomic.Int32 // 0=ok, 1=401, 2=500, 3=block, 4=inventory
	syncEntered chan struct{}
	releaseSync chan struct{}
}

func startMockAPIABS(t *testing.T) *mockAPIABS {
	t.Helper()
	m := &mockAPIABS{
		syncEntered: make(chan struct{}, 2),
		releaseSync: make(chan struct{}),
	}
	m.srv = httptest.NewServer(http.HandlerFunc(m.handle))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *mockAPIABS) handle(w http.ResponseWriter, r *http.Request) {
	switch m.mode.Load() {
	case 1:
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(testRawUpstreamLeak))
		return
	case 2:
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(testRawUpstreamLeak))
		return
	case 3:
		select {
		case m.syncEntered <- struct{}{}:
		default:
		}
		<-m.releaseSync
	}
	if !isAcceptedABSToken(r.Header.Get("Authorization")) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(testRawUpstreamLeak))
		return
	}
	m.serveOK(w, r.URL.Path)
}

func isAcceptedABSToken(authHeader string) bool {
	switch authHeader {
	case "Bearer " + testAliceSecret, "Bearer " + testAliceReplacementToken, "Bearer " + testBobABSToken:
		return true
	}
	return false
}

func (m *mockAPIABS) serveOK(w http.ResponseWriter, path string) {
	switch path {
	case "/api/libraries":
		if m.mode.Load() == 4 {
			_, _ = w.Write([]byte(`{"libraries":[{"id":"books","mediaType":"book"}]}`))
		} else {
			_, _ = w.Write([]byte(`{"libraries":[]}`))
		}
	case "/api/libraries/books/items":
		_, _ = w.Write([]byte(`{"page":0,"limit":100,"total":1,"results":[{"id":"li_1","mediaType":"book","media":{"metadata":{"title":"Earthsea","authorName":"Ursula K. Le Guin","isbn":"9780547773742"},"numAudioFiles":1}}]}`))
	case "/api/me":
		_, _ = w.Write([]byte(`{"id":"abs_u_alice","mediaProgress":[{"id":"mp1","libraryItemId":"li_1","progress":1,"currentTime":32000,"isFinished":true,"startedAt":1735689600000,"finishedAt":1735776000000}]}`))
	case "/api/items/li_1":
		_, _ = w.Write([]byte(`{"id":"li_1","mediaType":"book","media":{"metadata":{"title":"Earthsea","authors":[{"name":"Ursula K. Le Guin"}],"isbn":"9780547773742"},"duration":32000.4,"audioFiles":[{"ino":"1"}]}}`))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func setupEnabledAPIHarness(t *testing.T) (*apiTestHarness, *mockAPIABS, string, string) {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	authStore := auth.NewStore(conn)
	libStore := library.NewStore(conn, filepath.Join(dir, "covers"))
	alice, aliceKey := createUserAndToken(t, authStore, "alice@example.test", "Alice", "member", true)
	bob, bobKey := createUserAndToken(t, authStore, "bob@example.test", "Bob", "member", false)

	mock := startMockAPIABS(t)
	svc, err := audiobookshelf.NewService(audiobookshelf.Config{
		DB: conn, Library: libStore, MasterKey: testMasterKey(t), AllowedURLsEnv: mock.srv.URL + "/",
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	h := &apiTestHarness{t: t, db: conn, aliceID: alice.ID, bobID: bob.ID, srv: newTestServer(t, Config{
		Auth: authStore, Library: libStore, Resolver: metadata.NewResolver(metadata.Config{Disabled: true}), Audiobookshelf: svc,
	})}
	return h, mock, aliceKey, bobKey
}

func TestAudiobookshelfAPIAuthValidationAndMemberIsolation(t *testing.T) {
	t.Parallel()
	h, mock, aliceKey, bobKey := setupEnabledAPIHarness(t)

	for _, ep := range []struct{ m, p string }{
		{"GET", "/api/v1/audiobookshelf"},
		{"PUT", "/api/v1/audiobookshelf"},
		{"DELETE", "/api/v1/audiobookshelf"},
		{"POST", "/api/v1/audiobookshelf/test"},
		{"POST", "/api/v1/audiobookshelf/sync"},
	} {
		if r := h.doJSON(ep.m, ep.p, nil, ""); r.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s unauth = %d, want 401", ep.m, ep.p, r.Code)
		}
	}

	if r := h.doJSON("POST", "/api/v1/audiobookshelf/test", nil, aliceKey); r.Code != http.StatusNotFound {
		t.Fatalf("unlinked test = %d, want 404", r.Code)
	}
	if r := h.doJSON("POST", "/api/v1/audiobookshelf/sync", nil, aliceKey); r.Code != http.StatusNotFound {
		t.Fatalf("unlinked sync = %d, want 404", r.Code)
	}

	for _, payload := range []string{
		`{"server_url":"` + mock.srv.URL + `","token":""}`,
		`{"server_url":"https://evil.example.test","token":"` + testAliceSecret + `"}`,
		`{"server_url":"https://` + testAliceSecret + `@evil.example.test","token":"` + testAliceSecret + `"}`,
		`{"server_url":"` + mock.srv.URL + `?leak=` + testAliceSecret + `","token":"` + testAliceSecret + `"}`,
		`{"server_url":"` + mock.srv.URL + `","token":"` + testAliceSecret + `","extra":true}`,
		`{"server_url":"` + mock.srv.URL + `","token":"` + testAliceSecret + `"`,
	} {
		r := h.doRaw("PUT", "/api/v1/audiobookshelf", payload, aliceKey)
		if r.Code != http.StatusBadRequest {
			t.Fatalf("bad PUT = %d, want 400", r.Code)
		}
		h.assertNoLeak(r)
	}

	putRec := h.doJSON("PUT", "/api/v1/audiobookshelf", map[string]string{
		"server_url": mock.srv.URL + "/",
		"token":      testAliceSecret,
	}, aliceKey)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT = %d: %s", putRec.Code, putRec.Body.String())
	}
	h.assertNoLeak(putRec)

	assertBobIsolatedFromAlice(t, h, aliceKey, bobKey)
}

func assertBobIsolatedFromAlice(t *testing.T, h *apiTestHarness, aliceKey, bobKey string) {
	t.Helper()
	bobGet := h.doJSON("GET", "/api/v1/audiobookshelf", nil, bobKey)
	var bobSt audiobookshelf.Status
	_ = json.Unmarshal(bobGet.Body.Bytes(), &bobSt)
	if bobGet.Code != http.StatusOK || bobSt.Linked || bobSt.ServerURL != "" {
		t.Fatalf("bob saw alice's connector: %+v", bobSt)
	}
	if r := h.doJSON("POST", "/api/v1/audiobookshelf/test", nil, bobKey); r.Code != http.StatusNotFound {
		t.Fatalf("bob test = %d, want 404", r.Code)
	}
	if r := h.doJSON("DELETE", "/api/v1/audiobookshelf", nil, bobKey); r.Code != http.StatusNoContent {
		t.Fatalf("bob delete = %d, want 204", r.Code)
	}
	aliceGet := h.doJSON("GET", "/api/v1/audiobookshelf", nil, aliceKey)
	var aliceSt audiobookshelf.Status
	_ = json.Unmarshal(aliceGet.Body.Bytes(), &aliceSt)
	if !aliceSt.Linked {
		t.Fatal("bob's DELETE unlinked alice")
	}
}

func TestAudiobookshelfAPITestSyncFailureAndDelete(t *testing.T) {
	t.Parallel()
	h, mock, aliceKey, bobKey := setupEnabledAPIHarness(t)

	if r := h.doJSON("PUT", "/api/v1/audiobookshelf", map[string]string{
		"server_url": mock.srv.URL, "token": testAliceSecret,
	}, aliceKey); r.Code != http.StatusOK {
		t.Fatalf("PUT = %d", r.Code)
	}

	if r := h.doRaw("POST", "/api/v1/audiobookshelf/test", `{"token":"`+testAliceSecret+`"}`, aliceKey); r.Code != http.StatusBadRequest {
		t.Fatalf("test with body = %d, want 400", r.Code)
	} else {
		h.assertNoLeak(r)
	}

	// Probe succeeds with 204 and imports nothing.
	if r := h.doJSON("POST", "/api/v1/audiobookshelf/test", nil, aliceKey); r.Code != http.StatusNoContent || r.Body.Len() != 0 {
		t.Fatalf("POST /test = %d, want 204", r.Code)
	}
	if w := h.doJSON("GET", "/api/v1/works", nil, aliceKey); !strings.Contains(w.Body.String(), `"total":0`) {
		t.Fatalf("expected 0 works after /test, got %s", w.Body.String())
	}

	// Upstream 401 on /test returns 502 with redacted error.
	mock.mode.Store(1)
	failTest := h.doJSON("POST", "/api/v1/audiobookshelf/test", nil, aliceKey)
	if failTest.Code != http.StatusBadGateway {
		t.Fatalf("failing /test = %d, want 502", failTest.Code)
	}
	h.assertNoLeak(failTest)

	// Sync succeeds with 200 redacted status.
	mock.mode.Store(0)
	syncRec := h.doJSON("POST", "/api/v1/audiobookshelf/sync", nil, aliceKey)
	if syncRec.Code != http.StatusOK {
		t.Fatalf("POST /sync = %d: %s", syncRec.Code, syncRec.Body.String())
	}
	h.assertNoLeak(syncRec)
	var st audiobookshelf.Status
	_ = json.Unmarshal(syncRec.Body.Bytes(), &st)
	if st.LastSyncAt == nil || st.LastError != "" {
		t.Fatalf("unexpected sync status: %+v", st)
	}
	if _, err := time.Parse(time.RFC3339, *st.LastSyncAt); err != nil {
		t.Fatalf("last_sync_at not RFC3339: %v", err)
	}
	if bobRead := h.doJSON("GET", "/api/v1/works?filter=read", nil, bobKey); !strings.Contains(bobRead.Body.String(), `"total":0`) {
		t.Fatalf("bob saw alice's read status: %s", bobRead.Body.String())
	}

	assertBusyAndUpstream502(t, h, mock, aliceKey)

	// DELETE unlinks credentials while retaining imported work and read run.
	if r := h.doJSON("DELETE", "/api/v1/audiobookshelf", nil, aliceKey); r.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d, want 204", r.Code)
	}
	if r := h.doJSON("GET", "/api/v1/works?filter=read", nil, aliceKey); !strings.Contains(r.Body.String(), `"total":1`) {
		t.Fatalf("expected imported audiobook retained after DELETE, got %s", r.Body.String())
	}
}

func assertBusyAndUpstream502(t *testing.T, h *apiTestHarness, mock *mockAPIABS, aliceKey string) {
	t.Helper()
	mock.mode.Store(3)
	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		firstDone <- h.doJSON("POST", "/api/v1/audiobookshelf/sync", nil, aliceKey)
	}()
	<-mock.syncEntered
	if r := h.doJSON("POST", "/api/v1/audiobookshelf/sync", nil, aliceKey); r.Code != http.StatusConflict {
		close(mock.releaseSync)
		t.Fatalf("overlapping POST /sync = %d, want 409", r.Code)
	}
	close(mock.releaseSync)
	if r := <-firstDone; r.Code != http.StatusOK {
		t.Fatalf("first sync = %d, want 200", r.Code)
	}

	mock.mode.Store(2)
	failSync := h.doJSON("POST", "/api/v1/audiobookshelf/sync", nil, aliceKey)
	if failSync.Code != http.StatusBadGateway {
		t.Fatalf("failing /sync = %d, want 502", failSync.Code)
	}
	h.assertNoLeak(failSync)

	stRec := h.doJSON("GET", "/api/v1/audiobookshelf", nil, aliceKey)
	h.assertNoLeak(stRec)
	var st audiobookshelf.Status
	_ = json.Unmarshal(stRec.Body.Bytes(), &st)
	if st.LastSyncAt == nil || !strings.Contains(st.LastError, "HTTP 500") {
		t.Fatalf("expected retained last_sync_at and HTTP 500 last_error, got %+v", st)
	}
}

func TestAudiobookshelfAPICorruptedCredentialRecovery(t *testing.T) {
	t.Parallel()
	h, mock, aliceKey, bobKey := setupEnabledAPIHarness(t)

	for _, who := range []struct{ key, token string }{{aliceKey, testAliceSecret}, {bobKey, testBobABSToken}} {
		if r := h.doJSON("PUT", "/api/v1/audiobookshelf", map[string]string{
			"server_url": mock.srv.URL, "token": who.token,
		}, who.key); r.Code != http.StatusOK {
			t.Fatalf("PUT = %d: %s", r.Code, r.Body.String())
		}
	}
	if r := h.doJSON("POST", "/api/v1/audiobookshelf/sync", nil, aliceKey); r.Code != http.StatusOK {
		t.Fatalf("alice initial sync = %d: %s", r.Code, r.Body.String())
	}
	if n := h.countAudiobookRuns(h.aliceID); n != 1 {
		t.Fatalf("alice audiobook runs before corruption = %d, want 1", n)
	}

	// Corrupt only Alice's stored ciphertext; keep the original blob to prove it is never echoed.
	aliceBefore := h.connRow(h.aliceID)
	aliceBlobHex := hex.EncodeToString(aliceBefore.Blob)
	aliceBlobB64 := base64.StdEncoding.EncodeToString(aliceBefore.Blob)
	bobBefore := h.connRow(h.bobID)
	if _, err := h.db.Exec(`UPDATE audiobookshelf_connections SET encrypted_token = X'010203' WHERE user_id = ?`, h.aliceID); err != nil {
		t.Fatalf("corrupt alice ciphertext: %v", err)
	}

	for _, ep := range []string{"/api/v1/audiobookshelf/test", "/api/v1/audiobookshelf/sync"} {
		r := h.doJSON("POST", ep, nil, aliceKey)
		if r.Code != http.StatusBadGateway {
			t.Fatalf("corrupt alice POST %s = %d, want 502: %s", ep, r.Code, r.Body.String())
		}
		if !strings.Contains(r.Body.String(), "save a new token") {
			t.Fatalf("corrupt alice POST %s missing re-save guidance: %s", ep, r.Body.String())
		}
		h.assertNoLeak(r, aliceBlobHex, aliceBlobB64)
	}
	if got := h.connRow(h.bobID); string(got.Blob) != string(bobBefore.Blob) || got.ServerURL != bobBefore.ServerURL || got.LastError != bobBefore.LastError {
		t.Fatalf("bob credential state changed during alice failures: before=%+v after=%+v", bobBefore, got)
	}

	// Alice re-saves a valid token: the old corrupted row is replaced and sync status is reset.
	putRec := h.doJSON("PUT", "/api/v1/audiobookshelf", map[string]string{
		"server_url": mock.srv.URL, "token": testAliceReplacementToken,
	}, aliceKey)
	if putRec.Code != http.StatusOK {
		t.Fatalf("replacement PUT = %d: %s", putRec.Code, putRec.Body.String())
	}
	h.assertNoLeak(putRec, aliceBlobHex, aliceBlobB64)
	var putSt audiobookshelf.Status
	_ = json.Unmarshal(putRec.Body.Bytes(), &putSt)
	if !putSt.Linked || putSt.LastSyncAt != nil || putSt.LastError != "" {
		t.Fatalf("replacement PUT should reset sync status, got %+v", putSt)
	}

	if r := h.doJSON("POST", "/api/v1/audiobookshelf/test", nil, aliceKey); r.Code != http.StatusNoContent {
		t.Fatalf("alice test after re-save = %d: %s", r.Code, r.Body.String())
	}
	syncRec := h.doJSON("POST", "/api/v1/audiobookshelf/sync", nil, aliceKey)
	if syncRec.Code != http.StatusOK {
		t.Fatalf("alice sync after re-save = %d: %s", syncRec.Code, syncRec.Body.String())
	}
	h.assertNoLeak(syncRec, testAliceReplacementToken)
	var syncSt audiobookshelf.Status
	_ = json.Unmarshal(syncRec.Body.Bytes(), &syncSt)
	if syncSt.LastSyncAt == nil || syncSt.LastError != "" {
		t.Fatalf("alice sync status after re-save = %+v", syncSt)
	}
	if n := h.countAudiobookRuns(h.aliceID); n != 1 {
		t.Fatalf("alice audiobook runs after re-save = %d, want 1 (history retained, no duplicates)", n)
	}
	if n := h.countAudiobookRuns(h.bobID); n != 0 {
		t.Fatalf("bob audiobook runs before his own sync = %d, want 0", n)
	}
	if r := h.doJSON("GET", "/api/v1/works?filter=read", nil, aliceKey); !strings.Contains(r.Body.String(), `"total":1`) {
		t.Fatalf("alice read works after re-save = %s", r.Body.String())
	}

	// Bob's connector stays functional and its stored credential is never rewritten by Alice's recovery.
	if got := h.connRow(h.bobID); string(got.Blob) != string(bobBefore.Blob) || got.ServerURL != bobBefore.ServerURL {
		t.Fatalf("bob credential rewritten by alice recovery: before=%+v after=%+v", bobBefore, got)
	}
	if r := h.doJSON("POST", "/api/v1/audiobookshelf/test", nil, bobKey); r.Code != http.StatusNoContent {
		t.Fatalf("bob test = %d: %s", r.Code, r.Body.String())
	}
	if r := h.doJSON("POST", "/api/v1/audiobookshelf/sync", nil, bobKey); r.Code != http.StatusOK {
		t.Fatalf("bob sync = %d: %s", r.Code, r.Body.String())
	}
	if n := h.countAudiobookRuns(h.bobID); n != 1 {
		t.Fatalf("bob audiobook runs after his sync = %d, want 1", n)
	}
	if n := h.countAudiobookRuns(h.aliceID); n != 1 {
		t.Fatalf("alice audiobook runs changed by bob's sync = %d, want 1", n)
	}
}

func TestAudiobookshelfWriteErrDeadlineExceeded(t *testing.T) {
	t.Parallel()
	for name, err := range map[string]error{
		"direct":  context.DeadlineExceeded,
		"wrapped": fmt.Errorf("fetch item: %w", context.DeadlineExceeded),
	} {
		rec := httptest.NewRecorder()
		writeAudiobookshelfErr(rec, err)
		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "audiobookshelf request timed out") {
			t.Fatalf("%s DeadlineExceeded = %d: %s, want 502 timeout", name, rec.Code, rec.Body.String())
		}
	}
}

type mockPreemptAPIABS struct {
	srv         *httptest.Server
	blockOld    atomic.Bool
	blockNew    atomic.Bool
	oldEntered  chan struct{}
	newEntered  chan struct{}
	oldCanceled chan struct{}
	newCanceled chan struct{}
}

func startMockPreemptAPIABS(t *testing.T) *mockPreemptAPIABS {
	t.Helper()
	m := &mockPreemptAPIABS{
		oldEntered:  make(chan struct{}, 8),
		newEntered:  make(chan struct{}, 8),
		oldCanceled: make(chan struct{}, 8),
		newCanceled: make(chan struct{}, 8),
	}
	m.srv = httptest.NewServer(http.HandlerFunc(m.handle))
	t.Cleanup(m.srv.Close)
	return m
}

func signalAPIGate(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (m *mockPreemptAPIABS) handle(w http.ResponseWriter, r *http.Request) {
	switch r.Header.Get("Authorization") {
	case "Bearer " + testAliceSecret:
		if m.blockOld.Load() {
			signalAPIGate(m.oldEntered)
			<-r.Context().Done()
			signalAPIGate(m.oldCanceled)
			return
		}
		m.serveItem(w, r.URL.Path, "li_1", "Earthsea")
	case "Bearer " + testAliceReplacementToken:
		if m.blockNew.Load() {
			signalAPIGate(m.newEntered)
			<-r.Context().Done()
			signalAPIGate(m.newCanceled)
			return
		}
		m.serveItem(w, r.URL.Path, "li_2", "The Left Hand of Darkness")
	default:
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(testRawUpstreamLeak))
	}
}

func (m *mockPreemptAPIABS) serveItem(w http.ResponseWriter, path, itemID, title string) {
	switch path {
	case "/api/libraries":
		_, _ = w.Write([]byte(`{"libraries":[]}`))
	case "/api/me":
		_, _ = fmt.Fprintf(w, `{"id":"abs_u_alice","mediaProgress":[{"id":"mp_%s","libraryItemId":"%s","progress":1,"currentTime":32000,"isFinished":true,"startedAt":1735689600000,"finishedAt":1735776000000}]}`, itemID, itemID)
	case "/api/items/" + itemID:
		_, _ = fmt.Fprintf(w, `{"id":"%s","mediaType":"book","media":{"metadata":{"title":"%s","authors":[{"name":"Ursula K. Le Guin"}]},"duration":32000.4,"audioFiles":[{"ino":"1"}]}}`, itemID, title)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestAudiobookshelfAPIPreemptBackgroundPollOnPutAndDelete(t *testing.T) {
	t.Parallel()
	h, mock, svc, aliceKey := setupPreemptAPIHarness(t)

	if r := h.doJSON("PUT", "/api/v1/audiobookshelf", map[string]string{
		"server_url": mock.srv.URL, "token": testAliceSecret,
	}, aliceKey); r.Code != http.StatusOK {
		t.Fatalf("initial PUT = %d: %s", r.Code, r.Body.String())
	}
	oldBlob := h.connRow(h.aliceID).Blob
	leaks := []string{hex.EncodeToString(oldBlob), base64.StdEncoding.EncodeToString(oldBlob)}

	svc.RunOnce(context.Background())
	waitForAPISynced(t, h, aliceKey)
	if n := h.countAudiobookRuns(h.aliceID); n != 1 {
		t.Fatalf("initial audiobook runs = %d, want 1", n)
	}

	assertAPIPutPreemptsPoll(t, h, svc, mock, aliceKey, oldBlob, leaks)
	assertAPIDeletePreemptsPoll(t, h, svc, mock, aliceKey, leaks)
}

func setupPreemptAPIHarness(t *testing.T) (*apiTestHarness, *mockPreemptAPIABS, *audiobookshelf.Service, string) {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	authStore := auth.NewStore(conn)
	libStore := library.NewStore(conn, filepath.Join(dir, "covers"))
	alice, aliceKey := createUserAndToken(t, authStore, "alice@example.test", "Alice", "admin", true)

	mock := startMockPreemptAPIABS(t)
	svc, err := audiobookshelf.NewService(audiobookshelf.Config{
		DB: conn, Library: libStore, MasterKey: testMasterKey(t), AllowedURLsEnv: mock.srv.URL,
		SyncTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	h := &apiTestHarness{t: t, db: conn, aliceID: alice.ID, srv: newTestServer(t, Config{
		Auth: authStore, Library: libStore, Resolver: metadata.NewResolver(metadata.Config{Disabled: true}), Audiobookshelf: svc,
	})}
	return h, mock, svc, aliceKey
}

func waitForAPIGate(t *testing.T, ch <-chan struct{}, desc string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s", desc)
	}
}

func assertAPIPutPreemptsPoll(t *testing.T, h *apiTestHarness, svc *audiobookshelf.Service, mock *mockPreemptAPIABS, aliceKey string, oldBlob []byte, leaks []string) {
	t.Helper()
	mock.blockOld.Store(true)
	mock.blockNew.Store(true)
	startPass(t, svc)
	waitForAPIGate(t, mock.oldEntered, "blocked old-token poll request")

	putRec := doJSONPromptly(t, h, "PUT", "/api/v1/audiobookshelf", map[string]string{
		"server_url": mock.srv.URL, "token": testAliceReplacementToken,
	}, aliceKey)
	if putRec.Code != http.StatusOK {
		t.Fatalf("rotate PUT = %d: %s", putRec.Code, putRec.Body.String())
	}
	h.assertNoLeak(putRec, leaks...)
	var putSt audiobookshelf.Status
	_ = json.Unmarshal(putRec.Body.Bytes(), &putSt)
	if !putSt.Linked || putSt.LastSyncAt != nil || putSt.LastError != "" {
		t.Fatalf("rotate PUT status = %+v, want clean reset linked status", putSt)
	}
	waitForAPIGate(t, mock.oldCanceled, "blocked old-token poll request cancellation")
	row := h.connRow(h.aliceID)
	if row.LastSyncAt.Valid || row.LastError != "" || string(row.Blob) == string(oldBlob) {
		t.Fatalf("unexpected DB row after rotate PUT: %+v", row)
	}
}

func assertAPIDeletePreemptsPoll(t *testing.T, h *apiTestHarness, svc *audiobookshelf.Service, mock *mockPreemptAPIABS, aliceKey string, leaks []string) {
	t.Helper()
	startPass(t, svc)
	waitForAPIGate(t, mock.newEntered, "blocked new-token poll request")

	delRec := doJSONPromptly(t, h, "DELETE", "/api/v1/audiobookshelf", nil, aliceKey)
	if delRec.Code != http.StatusNoContent {
		t.Fatalf("DELETE during poll = %d: %s", delRec.Code, delRec.Body.String())
	}
	h.assertNoLeak(delRec, leaks...)
	waitForAPIGate(t, mock.newCanceled, "blocked new-token poll request cancellation")
	time.Sleep(100 * time.Millisecond)

	getRec := h.doJSON("GET", "/api/v1/audiobookshelf", nil, aliceKey)
	h.assertNoLeak(getRec, leaks...)
	var stAfter audiobookshelf.Status
	_ = json.Unmarshal(getRec.Body.Bytes(), &stAfter)
	if getRec.Code != http.StatusOK || stAfter.Linked || stAfter.ServerURL != "" || stAfter.LastSyncAt != nil || stAfter.LastError != "" {
		t.Fatalf("GET after DELETE = %d %+v, want clean unlinked state", getRec.Code, stAfter)
	}
	assertRetainedAfterAPIDelete(t, h, aliceKey)
}

func assertRetainedAfterAPIDelete(t *testing.T, h *apiTestHarness, aliceKey string) {
	t.Helper()
	var connCount int
	if err := h.db.QueryRow(`SELECT COUNT(1) FROM audiobookshelf_connections WHERE user_id = ?`, h.aliceID).Scan(&connCount); err != nil || connCount != 0 {
		t.Fatalf("connection row count after DELETE = %d (err=%v), want 0", connCount, err)
	}
	if n := h.countAudiobookRuns(h.aliceID); n != 1 {
		t.Fatalf("audiobook runs after DELETE = %d, want 1 retained run", n)
	}
	if r := h.doJSON("GET", "/api/v1/works?filter=read", nil, aliceKey); !strings.Contains(r.Body.String(), `"total":1`) {
		t.Fatalf("expected retained imported work after DELETE, got %s", r.Body.String())
	}
}

func waitForAPISynced(t *testing.T, h *apiTestHarness, bearer string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		r := h.doJSON("GET", "/api/v1/audiobookshelf", nil, bearer)
		var st audiobookshelf.Status
		_ = json.Unmarshal(r.Body.Bytes(), &st)
		if r.Code == http.StatusOK && st.LastSyncAt != nil && st.LastError == "" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for API background sync: %d %+v", r.Code, st)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func doJSONPromptly(t *testing.T, h *apiTestHarness, method, path string, body any, bearer string) *httptest.ResponseRecorder {
	t.Helper()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- h.doJSON(method, path, body, bearer)
	}()
	select {
	case rec := <-done:
		return rec
	case <-time.After(2 * time.Second):
		t.Fatalf("%s %s did not preempt blocked background poll promptly", method, path)
		return nil
	}
}

func TestAudiobookshelfAPIManagedInventoryCopy(t *testing.T) {
	t.Parallel()
	h, mock, aliceKey, bobKey := setupEnabledAPIHarness(t)
	mock.mode.Store(4)
	r := h.doJSON("PUT", "/api/v1/audiobookshelf", map[string]string{
		"server_url": mock.srv.URL, "token": testAliceSecret,
	}, aliceKey)
	if r.Code != http.StatusOK {
		t.Fatalf("link: %d %s", r.Code, r.Body.String())
	}
	r = h.doJSON("POST", "/api/v1/audiobookshelf/sync", nil, aliceKey)
	if r.Code != http.StatusOK {
		t.Fatalf("sync: %d %s", r.Code, r.Body.String())
	}
	var workID string
	if err := h.db.QueryRow("SELECT id FROM works WHERE title = 'Earthsea'").Scan(&workID); err != nil {
		t.Fatal(err)
	}
	r = h.doJSON("GET", "/api/v1/works/"+workID, nil, bobKey)
	if r.Code != http.StatusNotFound {
		t.Fatalf("other reader detail %d %s", r.Code, r.Body.String())
	}
	r = h.doJSON("GET", "/api/v1/works/"+workID, nil, aliceKey)
	var work library.WorkDetail
	if err := json.Unmarshal(r.Body.Bytes(), &work); r.Code != http.StatusOK || err != nil || len(work.Copies) != 1 {
		t.Fatalf("household detail: %d %s (%v)", r.Code, r.Body.String(), err)
	}
	copy := work.Copies[0]
	link := mock.srv.URL + "/item/li_1"
	if copy.AudiobookshelfURL != link || work.AudiobookshelfURL != link || len(work.OwnedFormats) != 1 || work.OwnedFormats[0] != "audiobook" || len(work.ReadRuns) != 1 {
		t.Fatalf("household managed copy, summary ownership, or private runs: %+v", work)
	}
	for _, tc := range []struct {
		path string
		want int
	}{
		{"/api/v1/works?format=audiobook", 1},
		{"/api/v1/works?format=physical", 0},
	} {
		listRec := h.doJSON("GET", tc.path, nil, aliceKey)
		var out searchOut
		if listRec.Code != http.StatusOK || json.Unmarshal(listRec.Body.Bytes(), &out) != nil || out.Total != tc.want {
			t.Fatalf("GET %s = %d %s, want total=%d", tc.path, listRec.Code, listRec.Body.String(), tc.want)
		}
		if tc.want == 1 && (out.Works[0].AudiobookshelfURL != link || len(out.Works[0].OwnedFormats) != 1 || out.Works[0].OwnedFormats[0] != "audiobook") {
			t.Fatalf("list summary ownership mismatch: %+v", out.Works[0])
		}
	}
	chkRec := h.doJSON("GET", "/api/v1/check?q=9780547773742", nil, bobKey)
	var chk library.CheckResult
	if chkRec.Code != http.StatusOK || json.Unmarshal(chkRec.Body.Bytes(), &chk) != nil || chk.Verdict != "not_in_library" || chk.Work == nil || chk.Work.AudiobookshelfURL != "" || len(chk.Work.Copies) != 0 || len(chk.HouseholdActivity) != 1 {
		t.Fatalf("bob check managed audiobook: %d %s", chkRec.Code, chkRec.Body.String())
	}
	r = h.doJSON("GET", "/api/v1/export/json", nil, bobKey)
	if r.Code != http.StatusOK || strings.Contains(r.Body.String(), link) {
		t.Fatalf("backup: %d %s", r.Code, r.Body.String())
	}
	h.assertNoLeak(r)
	for _, method := range []string{"PATCH", "DELETE"} {
		r = h.doJSON(method, "/api/v1/copies/"+copy.ID, map[string]any{"format": "audiobook", "quantity": 2}, aliceKey)
		if r.Code != http.StatusConflict {
			t.Fatalf("%s managed copy: %d %s", method, r.Code, r.Body.String())
		}
	}
	// Copy inputs must reject client-supplied audiobookshelf_url provenance.
	for _, req := range []struct{ method, path string }{
		{"POST", "/api/v1/works/" + workID + "/copies"},
		{"PATCH", "/api/v1/copies/" + copy.ID},
	} {
		bad := h.doJSON(req.method, req.path, map[string]any{"format": "audiobook", "audiobookshelf_url": "https://evil.example/item/x"}, aliceKey)
		if bad.Code != http.StatusBadRequest {
			t.Fatalf("%s %s with audiobookshelf_url = %d %s, want 400", req.method, req.path, bad.Code, bad.Body.String())
		}
	}
}

func TestAudiobookshelfAPISimultaneousFailureMapping(t *testing.T) {
	t.Parallel()
	const (
		rawProgLeak = "API_RAW_PROGRESS_SECRET"
		rawInvLeak  = "API_RAW_INVENTORY_SECRET"
		sqlProgLeak = "API_SQL_PROGRESS_SECRET"
		sqlInvLeak  = "API_SQL_INVENTORY_SECRET"
	)

	cases := []struct {
		name       string
		progStatus int
		invStatus  int
		progLocal  bool
		invLocal   bool
		wantCode   int
		wantSubstr []string
	}{
		{
			name:       "both_upstream",
			progStatus: http.StatusNotFound,
			invStatus:  http.StatusInternalServerError,
			wantCode:   http.StatusBadGateway,
			wantSubstr: []string{"progress sync:", "HTTP 404", "inventory sync:", "HTTP 500"},
		},
		{
			name:       "upstream_progress_local_inventory",
			progStatus: http.StatusNotFound,
			invStatus:  http.StatusOK,
			invLocal:   true,
			wantCode:   http.StatusBadGateway,
			wantSubstr: []string{"progress sync:", "HTTP 404", "inventory sync failed"},
		},
		{
			name:       "local_progress_upstream_inventory",
			progStatus: http.StatusOK,
			invStatus:  http.StatusInternalServerError,
			progLocal:  true,
			wantCode:   http.StatusBadGateway,
			wantSubstr: []string{"progress sync failed", "inventory sync:", "HTTP 500"},
		},
		{
			name:       "both_local_db",
			progStatus: http.StatusOK,
			invStatus:  http.StatusOK,
			progLocal:  true,
			invLocal:   true,
			wantCode:   http.StatusInternalServerError,
			wantSubstr: []string{"progress sync failed", "inventory sync failed"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
			if err != nil {
				t.Fatalf("open db: %v", err)
			}
			t.Cleanup(func() { _ = conn.Close() })

			authStore := auth.NewStore(conn)
			libStore := library.NewStore(conn, filepath.Join(dir, "covers"))
			alice, aliceKey := createUserAndToken(t, authStore, "alice@example.test", "Alice", "member", true)
			bob, bobKey := createUserAndToken(t, authStore, "bob@example.test", "Bob", "member", false)

			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") == "Bearer "+testBobABSToken {
					switch r.URL.Path {
					case "/api/me":
						_, _ = w.Write([]byte(`{"id":"bob","mediaProgress":[]}`))
					case "/api/libraries":
						_, _ = w.Write([]byte(`{"libraries":[]}`))
					default:
						w.WriteHeader(http.StatusNotFound)
					}
					return
				}
				switch r.URL.Path {
				case "/api/me":
					_, _ = w.Write([]byte(`{"id":"alice","mediaProgress":[{"id":"mp1","libraryItemId":"li_1","progress":1,"isFinished":true}]}`))
				case "/api/items/li_1":
					if tc.progStatus != http.StatusOK {
						http.Error(w, rawProgLeak, tc.progStatus)
						return
					}
					_, _ = w.Write([]byte(`{"id":"li_1","mediaType":"book","media":{"metadata":{"title":"Earthsea","authorName":"Ursula K. Le Guin"},"duration":32000,"audioFiles":[{"ino":"1"}]}}`))
				case "/api/libraries":
					if tc.invStatus != http.StatusOK {
						http.Error(w, rawInvLeak, tc.invStatus)
						return
					}
					_, _ = w.Write([]byte(`{"libraries":[{"id":"books","mediaType":"book"}]}`))
				case "/api/libraries/books/items":
					_, _ = w.Write([]byte(`{"page":0,"limit":100,"total":1,"results":[{"id":"li_inv","mediaType":"book","media":{"metadata":{"title":"Wizard","authorName":"Ursula K. Le Guin"},"numAudioFiles":1}}]}`))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(upstream.Close)

			svc, err := audiobookshelf.NewService(audiobookshelf.Config{
				DB: conn, Library: libStore, MasterKey: testMasterKey(t), AllowedURLsEnv: upstream.URL,
			})
			if err != nil {
				t.Fatalf("new service: %v", err)
			}

			h := &apiTestHarness{t: t, db: conn, aliceID: alice.ID, bobID: bob.ID, srv: newTestServer(t, Config{
				Auth: authStore, Library: libStore, Resolver: metadata.NewResolver(metadata.Config{Disabled: true}), Audiobookshelf: svc,
			})}
			for _, who := range []struct{ key, tok string }{{aliceKey, testAliceSecret}, {bobKey, testBobABSToken}} {
				if r := h.doJSON("PUT", "/api/v1/audiobookshelf", map[string]string{"server_url": upstream.URL, "token": who.tok}, who.key); r.Code != http.StatusOK {
					t.Fatalf("link PUT = %d: %s", r.Code, r.Body.String())
				}
			}
			if r := h.doJSON("POST", "/api/v1/audiobookshelf/sync", nil, bobKey); r.Code != http.StatusOK {
				t.Fatalf("bob sync = %d: %s", r.Code, r.Body.String())
			}

			if tc.progLocal {
				if _, err := conn.Exec(`CREATE TRIGGER fail_api_prog BEFORE INSERT ON read_runs BEGIN SELECT RAISE(ABORT, '` + sqlProgLeak + `'); END;`); err != nil {
					t.Fatal(err)
				}
			}
			if tc.invLocal {
				if _, err := conn.Exec(`CREATE TRIGGER fail_api_inv BEFORE INSERT ON audiobookshelf_copy_observations BEGIN SELECT RAISE(ABORT, '` + sqlInvLeak + `'); END;`); err != nil {
					t.Fatal(err)
				}
			}

			rec := h.doJSON("POST", "/api/v1/audiobookshelf/sync", nil, aliceKey)
			if rec.Code != tc.wantCode {
				t.Fatalf("POST /sync = %d, want %d: %s", rec.Code, tc.wantCode, rec.Body.String())
			}
			h.assertNoLeak(rec, rawProgLeak, rawInvLeak, sqlProgLeak, sqlInvLeak)
			for _, want := range tc.wantSubstr {
				if !strings.Contains(rec.Body.String(), want) {
					t.Fatalf("response body %s missing %q", rec.Body.String(), want)
				}
			}

			aliceRow := h.connRow(h.aliceID)
			bobRow := h.connRow(h.bobID)
			if bobRow.LastError != "" {
				t.Fatalf("bob last_error polluted: %q", bobRow.LastError)
			}
			for _, want := range tc.wantSubstr {
				if !strings.Contains(aliceRow.LastError, want) {
					t.Fatalf("alice last_error %q missing %q", aliceRow.LastError, want)
				}
			}
			for _, secret := range []string{testAliceSecret, testBobABSToken, rawProgLeak, rawInvLeak, sqlProgLeak, sqlInvLeak} {
				if strings.Contains(aliceRow.LastError, secret) {
					t.Fatalf("alice last_error leaked secret %q: %q", secret, aliceRow.LastError)
				}
			}
		})
	}
}

// startPass runs one RunOnce pass in the background and returns a func that cancels it and waits for it to exit.
func startPass(t *testing.T, svc *audiobookshelf.Service) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.RunOnce(ctx)
	}()
	stop = func() {
		cancel()
		<-done
	}
	t.Cleanup(stop)
	return stop
}
