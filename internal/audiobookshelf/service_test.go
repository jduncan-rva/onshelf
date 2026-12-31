package audiobookshelf

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
)

type serviceFixture struct {
	dir     string
	conn    *sql.DB
	lib     *library.Store
	alice   *auth.User
	bob     *auth.User
	nowMu   sync.Mutex
	curTime time.Time
}

func newServiceFixture(t *testing.T) *serviceFixture {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	authStore := auth.NewStore(conn)
	alice, err := authStore.SetupAdmin(context.Background(), "alice@example.test", "Alice", "password123")
	if err != nil {
		t.Fatalf("create alice: %v", err)
	}
	bob, err := authStore.CreateUser(context.Background(), "bob@example.test", "Bob", "password123", "member")
	if err != nil {
		t.Fatalf("create bob: %v", err)
	}
	return &serviceFixture{
		dir:     dir,
		conn:    conn,
		lib:     library.NewStore(conn, filepath.Join(dir, "covers")),
		alice:   alice,
		bob:     bob,
		curTime: time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC),
	}
}

func (f *serviceFixture) now() time.Time {
	f.nowMu.Lock()
	defer f.nowMu.Unlock()
	return f.curTime
}

func (f *serviceFixture) advance(d time.Duration) {
	f.nowMu.Lock()
	f.curTime = f.curTime.Add(d)
	f.nowMu.Unlock()
}

type mockSnapshotServer struct {
	srv              *httptest.Server
	phase            atomic.Int32 // 0=initial, 1=completed, 2=401 error
	unstartedFetches atomic.Int32
	episodeFetches   atomic.Int32
}

func startMockSnapshotServer(t *testing.T) *mockSnapshotServer {
	t.Helper()
	m := &mockSnapshotServer{}
	m.srv = httptest.NewServer(http.HandlerFunc(m.handle))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *mockSnapshotServer) handle(w http.ResponseWriter, r *http.Request) {
	authHdr := r.Header.Get("Authorization")
	if authHdr != "Bearer tok_v1" && authHdr != "Bearer tok_v2" {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("SECRET_UPSTREAM_AUTH_BODY"))
		return
	}
	p := m.phase.Load()
	if p == 2 {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("EXPIRED_RAW_BODY_DO_NOT_LEAK"))
		return
	}
	m.serveRoute(w, r.URL.Path, p)
}

func (m *mockSnapshotServer) serveRoute(w http.ResponseWriter, path string, phase int32) {
	switch path {
	case "/abs/api/libraries":
		_, _ = w.Write([]byte(`{"libraries":[]}`))
	case "/abs/api/me":
		if phase == 0 {
			_, _ = w.Write([]byte(`{
				"id": "abs_user_alice",
				"username": "alice",
				"mediaProgress": [
					{"id":"mp_ep","libraryItemId":"li_pod","episodeId":"ep_9","progress":0.8,"currentTime":900,"isFinished":false,"startedAt":1735689600000},
					{"id":"mp_pod","libraryItemId":"li_pod_item","episodeId":null,"progress":0.5,"currentTime":300,"isFinished":false,"startedAt":1735689600000},
					{"id":"mp_eb","libraryItemId":"li_ebook","episodeId":null,"progress":1,"currentTime":0,"isFinished":true,"ebookProgress":1,"startedAt":1735689600000,"finishedAt":1735776000000},
					{"id":"mp_unstarted","libraryItemId":"li_unstarted","episodeId":null,"progress":0,"currentTime":0,"isFinished":false,"startedAt":null,"finishedAt":null},
					{"id":"mp_hail","libraryItemId":"li_hail","episodeId":null,"duration":58142.6,"progress":0.25,"currentTime":14535.6,"isFinished":false,"hideFromContinueListening":true,"startedAt":1735689600000,"finishedAt":null},
					{"id":"mp_new","libraryItemId":"li_new","episodeId":null,"duration":18000.2,"progress":1,"currentTime":18000.2,"isFinished":true,"hideFromContinueListening":false,"startedAt":1735776000000,"finishedAt":null}
				]
			}`))
			return
		}
		_, _ = w.Write([]byte(`{
			"id": "abs_user_alice",
			"username": "alice",
			"mediaProgress": [
				{"id":"mp_hail","libraryItemId":"li_hail","episodeId":null,"duration":58142.6,"progress":1,"currentTime":58142.6,"isFinished":true,"hideFromContinueListening":true,"startedAt":1735689600000,"finishedAt":1735862400000},
				{"id":"mp_new","libraryItemId":"li_new","episodeId":null,"duration":18000.2,"progress":1,"currentTime":18000.2,"isFinished":true,"startedAt":1735776000000,"finishedAt":null}
			]
		}`))
	case "/abs/api/items/li_pod":
		m.episodeFetches.Add(1)
	case "/abs/api/items/li_unstarted":
		m.unstartedFetches.Add(1)
	case "/abs/api/items/li_pod_item":
		_, _ = w.Write([]byte(`{"id":"li_pod_item","mediaType":"podcast","media":{"metadata":{"title":"Tech Podcast"},"duration":1800}}`))
	case "/abs/api/items/li_ebook":
		_, _ = w.Write([]byte(`{"id":"li_ebook","mediaType":"book","media":{"metadata":{"title":"Pure Ebook","authorName":"E. Reader"},"duration":0,"audioFiles":[],"tracks":[],"ebookFile":{"ino":"eb1"},"ebookFormat":"epub"}}`))
	case "/abs/api/items/li_hail":
		_, _ = w.Write([]byte(`{"id":"li_hail","mediaType":"book","media":{"metadata":{"title":"Project Hail Mary (Unabridged)","authors":[{"id":"aut_1","name":"Andy Weir"}],"isbn":"978-0-593-13520-4","asin":"B08G9PRS1K"},"duration":58142.6,"audioFiles":[{"ino":"af1"}]}}`))
	case "/abs/api/items/li_new":
		_, _ = w.Write([]byte(`{"id":"li_new","mediaType":"book","media":{"metadata":{"title":"Piranesi","authorName":"Susanna Clarke","asin":"B0852M155M"},"duration":24910.4,"audioFiles":[{"ino":"af2"}]}}`))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestServiceInitialSyncFilteringAndMatching(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newServiceFixture(t)
	mock := startMockSnapshotServer(t)

	existingWork, err := fx.lib.CreateWork(ctx, fx.alice.ID, library.CreateWorkInput{
		Title:   "Project Hail Mary",
		Authors: []string{"Andy Weir"},
		ISBN:    "9780593135204",
		Format:  "hardcover",
		Owned:   true,
	})
	if err != nil {
		t.Fatalf("seed work: %v", err)
	}

	var syncedNotifications atomic.Int32
	svc, err := NewService(Config{
		DB:             fx.conn,
		Library:        fx.lib,
		MasterKey:      testMasterKey(t),
		AllowedURLsEnv: mock.srv.URL + "/abs/",
		Now:            fx.now,
		OnWorksSynced:  func() { syncedNotifications.Add(1) },
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	if _, err := svc.SaveCredentials(ctx, fx.alice.ID, mock.srv.URL+"/abs", "tok_v1"); err != nil {
		t.Fatalf("save credentials: %v", err)
	}
	if err := svc.TestConnection(ctx, fx.alice.ID); err != nil {
		t.Fatalf("test connection: %v", err)
	}
	assertWorkCount(t, fx.lib, fx.alice.ID, 1)

	st, err := svc.SyncUser(ctx, fx.alice.ID)
	if err != nil {
		t.Fatalf("initial sync: %v", err)
	}
	if st.LastSyncAt == nil || *st.LastSyncAt != "2026-06-01T10:00:00Z" || st.LastError != "" {
		t.Fatalf("initial sync status=%+v", st)
	}
	if mock.episodeFetches.Load() != 0 || mock.unstartedFetches.Load() != 0 || syncedNotifications.Load() != 1 {
		t.Fatalf("unexpected filter/notify counts: ep=%d unstarted=%d notify=%d", mock.episodeFetches.Load(), mock.unstartedFetches.Load(), syncedNotifications.Load())
	}
	assertWorkCount(t, fx.lib, fx.alice.ID, 2)

	assertSyncedHailMaryReading(t, fx.lib, fx.alice.ID, existingWork.ID)
	assertSyncedPiranesiFinished(t, fx.lib, fx.alice.ID)
}

func assertWorkCount(t *testing.T, lib *library.Store, userID string, want int) {
	t.Helper()
	if _, total, err := lib.ListWorks(context.Background(), userID, library.ListFilter{}); err != nil || total != want {
		t.Fatalf("total works = %d (err=%v), want %d", total, err, want)
	}
}

func assertSyncedHailMaryReading(t *testing.T, lib *library.Store, userID, workID string) {
	t.Helper()
	detail, err := lib.GetWork(context.Background(), userID, workID)
	if err != nil || detail.UserStatus != "reading" || len(detail.Copies) != 1 || len(detail.ReadRuns) != 1 {
		t.Fatalf("unexpected hail mary detail: %+v (%v)", detail, err)
	}
	r := detail.ReadRuns[0]
	if r.Status != "reading" || r.StartedAt != "2025-01-01T00:00:00Z" || r.FinishedAt != "" || r.DurationSeconds == nil || *r.DurationSeconds != 58143 {
		t.Fatalf("unexpected hail mary run: %+v", r)
	}
}

func assertSyncedPiranesiFinished(t *testing.T, lib *library.Store, userID string) {
	t.Helper()
	results, count, err := lib.ListWorks(context.Background(), userID, library.ListFilter{Query: "Piranesi"})
	if err != nil || count != 1 {
		t.Fatalf("find piranesi: count=%d err=%v", count, err)
	}
	detail, err := lib.GetWork(context.Background(), userID, results[0].ID)
	if err != nil || detail.UserStatus != "read" || len(detail.Copies) != 0 || len(detail.ReadRuns) != 1 {
		t.Fatalf("unexpected piranesi detail: %+v (%v)", detail, err)
	}
	r := detail.ReadRuns[0]
	if r.Status != "finished" || r.StartedAt != "2025-01-02T00:00:00Z" || r.FinishedAt != "" || r.DurationSeconds == nil || *r.DurationSeconds != 24910 {
		t.Fatalf("unexpected piranesi run: %+v", r)
	}
}

func TestServiceCompletionFailureRetentionAndUnlink(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newServiceFixture(t)
	mock := startMockSnapshotServer(t)

	existingWork, err := fx.lib.CreateWork(ctx, fx.alice.ID, library.CreateWorkInput{
		Title: "Project Hail Mary", Authors: []string{"Andy Weir"}, ISBN: "9780593135204",
	})
	if err != nil {
		t.Fatalf("seed work: %v", err)
	}
	svc, err := NewService(Config{
		DB: fx.conn, Library: fx.lib, MasterKey: testMasterKey(t), AllowedURLsEnv: mock.srv.URL + "/abs/", Now: fx.now,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	if _, err := svc.SaveCredentials(ctx, fx.alice.ID, mock.srv.URL+"/abs", "tok_v1"); err != nil {
		t.Fatalf("save: %v", err)
	}
	if _, err := svc.SyncUser(ctx, fx.alice.ID); err != nil {
		t.Fatalf("initial sync: %v", err)
	}
	before, _ := fx.lib.GetWork(ctx, fx.alice.ID, existingWork.ID)
	origRunID := before.ReadRuns[0].ID

	// Rotate token (resets status), transition book to finished, and re-sync: updates same run idempotently.
	stRot, err := svc.SaveCredentials(ctx, fx.alice.ID, mock.srv.URL+"/abs/", "tok_v2")
	if err != nil || stRot.LastSyncAt != nil {
		t.Fatalf("rotate token: %+v (%v)", stRot, err)
	}
	fx.advance(15 * time.Minute)
	mock.phase.Store(1)
	st2, err := svc.SyncUser(ctx, fx.alice.ID)
	if err != nil || st2.LastSyncAt == nil || *st2.LastSyncAt != "2026-06-01T10:15:00Z" {
		t.Fatalf("completion sync: %+v (%v)", st2, err)
	}
	after, _ := fx.lib.GetWork(ctx, fx.alice.ID, existingWork.ID)
	if after.UserStatus != "read" || len(after.ReadRuns) != 1 {
		t.Fatalf("expected 1 read run and read status, got %+v", after)
	}
	if after.ReadRuns[0].ID != origRunID || after.ReadRuns[0].FinishedAt != "2025-01-03T00:00:00Z" {
		t.Fatalf("expected in-place completion update, got %+v", after.ReadRuns[0])
	}

	assertFailureRetentionAndRecovery(t, fx, svc, mock)
	assertCorruptCiphertextSyncHandled(t, fx, svc)
	assertUnlinkRetainsImportedRuns(t, fx, svc, existingWork.ID)
}

func assertUnlinkRetainsImportedRuns(t *testing.T, fx *serviceFixture, svc *Service, workID string) {
	t.Helper()
	ctx := context.Background()
	if err := svc.DeleteCredentials(ctx, fx.alice.ID); err != nil {
		t.Fatalf("delete credentials: %v", err)
	}
	retained, err := fx.lib.GetWork(ctx, fx.alice.ID, workID)
	if err != nil || len(retained.ReadRuns) != 1 {
		t.Fatalf("expected imported run retained after unlink, got %+v (%v)", retained, err)
	}
}

func assertFailureRetentionAndRecovery(t *testing.T, fx *serviceFixture, svc *Service, mock *mockSnapshotServer) {
	t.Helper()
	ctx := context.Background()
	fx.advance(15 * time.Minute)
	mock.phase.Store(2)
	if _, err := svc.SyncUser(ctx, fx.alice.ID); err == nil {
		t.Fatal("expected sync error on HTTP 401")
	}
	stFail, err := svc.Status(ctx, fx.alice.ID)
	if err != nil || stFail.LastSyncAt == nil || *stFail.LastSyncAt != "2026-06-01T10:15:00Z" {
		t.Fatalf("expected prior last_sync_at retained, got %+v (%v)", stFail, err)
	}
	if !strings.Contains(stFail.LastError, "HTTP 401") || strings.Contains(stFail.LastError, "EXPIRED_RAW_BODY") || strings.Contains(stFail.LastError, "tok_v2") {
		t.Fatalf("unsanitized last_error: %q", stFail.LastError)
	}

	fx.advance(15 * time.Minute)
	mock.phase.Store(1)
	stRec, err := svc.SyncUser(ctx, fx.alice.ID)
	if err != nil || stRec.LastError != "" || stRec.LastSyncAt == nil || *stRec.LastSyncAt != "2026-06-01T10:45:00Z" {
		t.Fatalf("expected recovery to clear last_error: %+v (%v)", stRec, err)
	}
}

func assertCorruptCiphertextSyncHandled(t *testing.T, fx *serviceFixture, svc *Service) {
	t.Helper()
	ctx := context.Background()
	if _, err := fx.conn.ExecContext(ctx, `UPDATE audiobookshelf_connections SET encrypted_token = X'010203' WHERE user_id = ?`, fx.alice.ID); err != nil {
		t.Fatalf("corrupt ciphertext: %v", err)
	}
	if err := svc.TestConnection(ctx, fx.alice.ID); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("expected ErrDecrypt from TestConnection, got %v", err)
	}
	if _, err := svc.SyncUser(ctx, fx.alice.ID); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("expected ErrDecrypt from SyncUser, got %v", err)
	}
	stCorrupt, _ := svc.Status(ctx, fx.alice.ID)
	if stCorrupt.LastSyncAt == nil || *stCorrupt.LastSyncAt != "2026-06-01T10:45:00Z" || !strings.Contains(stCorrupt.LastError, "decrypted") {
		t.Fatalf("unexpected status after decryption failure: %+v", stCorrupt)
	}
}

type multiUserGateServer struct {
	srv        *httptest.Server
	blockBob   atomic.Bool
	bobEntered chan struct{}
	releaseBob chan struct{}
}

func startMultiUserGateServer(t *testing.T) *multiUserGateServer {
	t.Helper()
	g := &multiUserGateServer{
		bobEntered: make(chan struct{}, 4),
		releaseBob: make(chan struct{}),
	}
	g.srv = httptest.NewServer(http.HandlerFunc(g.handle))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *multiUserGateServer) handle(w http.ResponseWriter, r *http.Request) {
	switch r.Header.Get("Authorization") {
	case "Bearer alice_bad_token":
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("ALICE_FORBIDDEN_SECRET"))
	case "Bearer bob_good_token":
		if g.blockBob.Load() && !g.waitOrCancel(r) {
			return
		}
		g.serveBob(w, r.URL.Path)
	default:
		w.WriteHeader(http.StatusUnauthorized)
	}
}

func (g *multiUserGateServer) waitOrCancel(r *http.Request) bool {
	select {
	case g.bobEntered <- struct{}{}:
	default:
	}
	select {
	case <-g.releaseBob:
		return true
	case <-r.Context().Done():
		return false
	}
}

func (g *multiUserGateServer) serveBob(w http.ResponseWriter, path string) {
	switch path {
	case "/api/libraries":
		_, _ = w.Write([]byte(`{"libraries":[]}`))
	case "/api/me":
		_, _ = w.Write([]byte(`{"id":"abs_bob","mediaProgress":[{"id":"mp1","libraryItemId":"li_dune","progress":1,"currentTime":75000,"isFinished":true,"startedAt":1735689600000,"finishedAt":1735776000000}]}`))
	case "/api/items/li_dune":
		_, _ = w.Write([]byte(`{"id":"li_dune","mediaType":"book","media":{"metadata":{"title":"Dune","authorName":"Frank Herbert","isbn":"9780441172719"},"duration":75600,"audioFiles":[{"ino":"1"}]}}`))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestServiceMultiUserIndependenceOverlapAndCancellation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newServiceFixture(t)
	gate := startMultiUserGateServer(t)

	svc, err := NewService(Config{
		DB:             fx.conn,
		Library:        fx.lib,
		MasterKey:      testMasterKey(t),
		AllowedURLsEnv: gate.srv.URL,
		Now:            fx.now,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	if _, err := svc.SaveCredentials(ctx, fx.alice.ID, gate.srv.URL, "alice_bad_token"); err != nil {
		t.Fatalf("save alice: %v", err)
	}
	if _, err := svc.SaveCredentials(ctx, fx.bob.ID, gate.srv.URL, "bob_good_token"); err != nil {
		t.Fatalf("save bob: %v", err)
	}

	svc.RunOnce(ctx)
	waitForInitialPoll(t, svc, fx.alice.ID, fx.bob.ID)

	if _, bobRead, err := fx.lib.ListWorks(ctx, fx.bob.ID, library.ListFilter{Filter: "read"}); err != nil || bobRead != 1 {
		t.Fatalf("bob read works = %d (%v)", bobRead, err)
	}
	if _, aliceRead, err := fx.lib.ListWorks(ctx, fx.alice.ID, library.ListFilter{Filter: "read"}); err != nil || aliceRead != 0 {
		t.Fatalf("alice read works = %d (%v)", aliceRead, err)
	}

	gate.blockBob.Store(true)
	stopPasses, _ := startPass(t, svc)
	select {
	case <-gate.bobEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for background poll to enter blocked request")
	}

	if _, err := svc.SyncUser(ctx, fx.bob.ID); !errors.Is(err, ErrBusy) {
		t.Fatalf("expected ErrBusy during overlapping sync, got %v", err)
	}

	assertPromptWorkerStop(t, stopPasses, gate.releaseBob)

	stBob, err := svc.Status(ctx, fx.bob.ID)
	if err != nil || stBob.LastError != "" || stBob.LastSyncAt == nil {
		t.Fatalf("unexpected bob status after worker cancellation: %+v (%v)", stBob, err)
	}
}

func waitForInitialPoll(t *testing.T, svc *Service, aliceID, bobID string) {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(3 * time.Second)
	for {
		stAlice, _ := svc.Status(ctx, aliceID)
		stBob, _ := svc.Status(ctx, bobID)
		if strings.Contains(stAlice.LastError, "HTTP 403") && stBob.LastSyncAt != nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for initial poll: alice=%+v bob=%+v", stAlice, stBob)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func assertPromptWorkerStop(t *testing.T, stop func(), release chan struct{}) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("cancelling passes did not stop in-flight worker request promptly")
	}
}

func TestServiceSaveCredentialsRejectsControlChars(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newServiceFixture(t)
	mock := startMockSnapshotServer(t)

	svc, err := NewService(Config{
		DB:             fx.conn,
		Library:        fx.lib,
		MasterKey:      testMasterKey(t),
		AllowedURLsEnv: mock.srv.URL + "/abs",
		Now:            fx.now,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	for _, tok := range []string{
		"tok\rsecret_ctrl",
		"tok\nsecret_ctrl",
		"tok\x00secret_ctrl",
		"tok\x7fsecret_ctrl",
	} {
		if _, err := svc.SaveCredentials(ctx, fx.alice.ID, mock.srv.URL+"/abs", tok); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("SaveCredentials(%q) err = %v; want ErrInvalidInput", tok, err)
		} else if strings.Contains(err.Error(), "secret_ctrl") || strings.Contains(err.Error(), tok) {
			t.Fatalf("SaveCredentials(%q) leaked token in err: %v", tok, err)
		}
	}

	var count int
	if err := fx.conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM audiobookshelf_connections WHERE user_id = ?`, fx.alice.ID).Scan(&count); err != nil {
		t.Fatalf("count connections: %v", err)
	}
	if count != 0 {
		t.Fatalf("expected 0 persisted credentials, got %d", count)
	}
	st, err := svc.Status(ctx, fx.alice.ID)
	if err != nil || st.Linked {
		t.Fatalf("expected unlinked status, got %+v (err=%v)", st, err)
	}
}

type incrementalMockServer struct {
	srv *httptest.Server

	mu            sync.Mutex
	entries       []map[string]any
	items         map[string]map[string]any
	budgetPerPass int // <=0 means unlimited
	remaining     int
	fetchOrder    []string
	totalFetches  int
}

func startIncrementalMockServer(t *testing.T) *incrementalMockServer {
	t.Helper()
	m := &incrementalMockServer{items: make(map[string]map[string]any)}
	m.srv = httptest.NewServer(http.HandlerFunc(m.handle))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *incrementalMockServer) setSnapshot(entries []map[string]any, budget int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries = entries
	m.budgetPerPass = budget
}

func (m *incrementalMockServer) addBook(id, title string, itemDuration float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.items[id] = map[string]any{
		"id":        id,
		"mediaType": "book",
		"media": map[string]any{
			"metadata":   map[string]any{"title": title, "authorName": "Author " + id},
			"duration":   itemDuration,
			"audioFiles": []map[string]any{{"ino": "1"}},
		},
	}
}

func (m *incrementalMockServer) resetFetches() (int, []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	count := m.totalFetches
	order := append([]string(nil), m.fetchOrder...)
	m.totalFetches = 0
	m.fetchOrder = nil
	return count, order
}

func (m *incrementalMockServer) handle(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/libraries" {
		_, _ = w.Write([]byte(`{"libraries":[]}`))
		return
	}
	if r.URL.Path == "/api/me" {
		m.mu.Lock()
		m.remaining = m.budgetPerPass
		payload := map[string]any{"id": "abs_inc_user", "mediaProgress": m.entries}
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(payload)
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/api/items/") {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/api/items/")
	m.mu.Lock()
	m.totalFetches++
	m.fetchOrder = append(m.fetchOrder, id)
	shouldBlock := m.budgetPerPass > 0 && m.remaining <= 0
	if m.budgetPerPass > 0 && m.remaining > 0 {
		m.remaining--
	}
	item, ok := m.items[id]
	m.mu.Unlock()

	if shouldBlock {
		<-r.Context().Done()
		return
	}
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	_ = json.NewEncoder(w).Encode(item)
}

func TestServiceSubsequentSyncSkipsFetchItem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newServiceFixture(t)
	mock := startIncrementalMockServer(t)

	mock.addBook("li_reading", "In Progress Book", 3610.4)
	mock.addBook("li_done", "Completed Book", 24910.4)
	mock.setSnapshot([]map[string]any{
		{"id": "mp_dup_old", "libraryItemId": "li_reading", "duration": 3600, "progress": 0.1, "currentTime": 360, "isFinished": false, "startedAt": 1735689600000, "lastUpdate": 1735689600000},
		{"id": "mp_read", "libraryItemId": "li_reading", "duration": 3600, "progress": 0.5, "currentTime": 1800, "isFinished": false, "startedAt": 1735689600000, "lastUpdate": 1735776000000},
		{"id": "mp_done", "libraryItemId": "li_done", "duration": 18000, "progress": 1, "currentTime": 18000, "isFinished": true, "startedAt": 1735689600000, "finishedAt": 1735776000000, "lastUpdate": 1735776000000},
	}, 0)

	var notifies atomic.Int32
	svc, err := NewService(Config{
		DB: fx.conn, Library: fx.lib, MasterKey: testMasterKey(t), AllowedURLsEnv: mock.srv.URL, Now: fx.now,
		OnWorksSynced: func() { notifies.Add(1) },
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	if _, err := svc.SaveCredentials(ctx, fx.alice.ID, mock.srv.URL, "tok_inc"); err != nil {
		t.Fatalf("save creds: %v", err)
	}

	// Initial sync fetches each unique book once (duplicate item ID in snapshot is not refetched).
	if _, err := svc.SyncUser(ctx, fx.alice.ID); err != nil {
		t.Fatalf("initial sync: %v", err)
	}
	if n, _ := mock.resetFetches(); n != 2 || notifies.Load() != 1 {
		t.Fatalf("initial sync fetches=%d notifies=%d, want 2 and 1", n, notifies.Load())
	}

	// Unchanged subsequent sync performs 0 FetchItem requests and does not notify.
	fx.advance(5 * time.Minute)
	if _, err := svc.SyncUser(ctx, fx.alice.ID); err != nil {
		t.Fatalf("unchanged sync: %v", err)
	}
	if n, _ := mock.resetFetches(); n != 0 || notifies.Load() != 1 {
		t.Fatalf("unchanged sync fetches=%d notifies=%d, want 0 and 1", n, notifies.Load())
	}

	// Status transition reading -> finished performs 0 FetchItem requests and preserves item duration.
	mock.setSnapshot([]map[string]any{
		{"id": "mp_read", "libraryItemId": "li_reading", "duration": 3600, "progress": 1, "currentTime": 3600, "isFinished": true, "startedAt": 1735689600000, "finishedAt": 1735862400000, "lastUpdate": 1735862400000},
		{"id": "mp_done", "libraryItemId": "li_done", "duration": 18000, "progress": 1, "currentTime": 18000, "isFinished": true, "startedAt": 1735689600000, "finishedAt": 1735776000000, "lastUpdate": 1735776000000},
	}, 0)
	fx.advance(5 * time.Minute)
	if _, err := svc.SyncUser(ctx, fx.alice.ID); err != nil {
		t.Fatalf("status update sync: %v", err)
	}
	if n, _ := mock.resetFetches(); n != 0 || notifies.Load() != 2 {
		t.Fatalf("status update fetches=%d notifies=%d, want 0 and 2", n, notifies.Load())
	}
	assertWorkRunState(t, fx.lib, fx.alice.ID, "In Progress Book", "read", "finished", "2025-01-03T00:00:00Z", 3610)
	assertWorkRunState(t, fx.lib, fx.alice.ID, "Completed Book", "read", "finished", "2025-01-02T00:00:00Z", 24910)
}

func assertWorkRunState(t *testing.T, lib *library.Store, userID, query, wantUserStatus, wantRunStatus, wantFinished string, wantDur int) {
	t.Helper()
	works, total, err := lib.ListWorks(context.Background(), userID, library.ListFilter{Query: query})
	if err != nil || total != 1 {
		t.Fatalf("find %q: total=%d err=%v", query, total, err)
	}
	detail, err := lib.GetWork(context.Background(), userID, works[0].ID)
	if err != nil || detail.UserStatus != wantUserStatus || len(detail.ReadRuns) != 1 {
		t.Fatalf("%q detail=%+v err=%v", query, detail, err)
	}
	r := detail.ReadRuns[0]
	if r.Status != wantRunStatus || r.FinishedAt != wantFinished || r.DurationSeconds == nil || *r.DurationSeconds != wantDur {
		t.Fatalf("%q run=%+v, want status=%q finished=%q dur=%d", query, r, wantRunStatus, wantFinished, wantDur)
	}
}

func makeIncrementalEntry(i int, ts int64) map[string]any {
	return map[string]any{
		"id": fmt.Sprintf("mp_%d", i), "libraryItemId": fmt.Sprintf("li_%d", i),
		"duration": 3600, "progress": 1, "currentTime": 3600, "isFinished": true,
		"startedAt": ts - 1000, "finishedAt": ts, "lastUpdate": ts,
	}
}

func assertTimeoutPass(t *testing.T, fx *serviceFixture, svc *Service, mock *incrementalMockServer, label string, wantOrder []string) {
	t.Helper()
	fx.advance(5 * time.Minute)
	if _, err := svc.SyncUser(context.Background(), fx.alice.ID); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("%s expected timeout error, got %v", label, err)
	}
	_, order := mock.resetFetches()
	if !reflect.DeepEqual(order, wantOrder) {
		t.Fatalf("%s fetch order = %v, want %v", label, order, wantOrder)
	}
}

func TestServiceIncrementalSyncConvergesAcrossTimeouts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newServiceFixture(t)
	mock := startIncrementalMockServer(t)
	for i := 0; i <= 7; i++ {
		mock.addBook(fmt.Sprintf("li_%d", i), fmt.Sprintf("History Book %d", i), float64(3600+i*100))
	}

	var notifies atomic.Int32
	svc, err := NewService(Config{
		DB: fx.conn, Library: fx.lib, MasterKey: testMasterKey(t), AllowedURLsEnv: mock.srv.URL,
		// The mock controls how many items finish per pass and blocks the next
		// until cancellation. Leave time for HTTP and SQLite under parallel CI.
		SyncTimeout: 3 * time.Second, Now: fx.now,
		OnWorksSynced: func() { notifies.Add(1) },
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	if _, err := svc.SaveCredentials(ctx, fx.alice.ID, mock.srv.URL, "tok_inc"); err != nil {
		t.Fatalf("save creds: %v", err)
	}

	mock.setSnapshot([]map[string]any{makeIncrementalEntry(0, 1735000000000)}, 0)
	st0, err := svc.SyncUser(ctx, fx.alice.ID)
	if err != nil || st0.LastSyncAt == nil {
		t.Fatalf("seed sync: %+v (%v)", st0, err)
	}
	seedSyncAt := *st0.LastSyncAt
	mock.resetFetches()

	history := make([]map[string]any, 0, 8)
	for i := 0; i <= 6; i++ {
		history = append(history, makeIncrementalEntry(i, 1735000000000+int64(i)*100000000))
	}
	mock.setSnapshot(history, 2)

	assertTimeoutPass(t, fx, svc, mock, "pass 1", []string{"li_6", "li_5", "li_4"})
	assertWorkCount(t, fx.lib, fx.alice.ID, 3)
	assertTimeoutStatusRetained(t, svc, fx.alice.ID, seedSyncAt, notifies.Load())

	history = append(history, makeIncrementalEntry(7, 1735700000000))
	mock.setSnapshot(history, 2)
	assertTimeoutPass(t, fx, svc, mock, "pass 2", []string{"li_7", "li_4", "li_3"})
	assertWorkCount(t, fx.lib, fx.alice.ID, 5)

	assertTimeoutPass(t, fx, svc, mock, "pass 3", []string{"li_3", "li_2", "li_1"})
	assertConvergedFinalPasses(t, fx, svc, mock, seedSyncAt)
}

func assertTimeoutStatusRetained(t *testing.T, svc *Service, userID, seedSyncAt string, notifies int32) {
	t.Helper()
	st, err := svc.Status(context.Background(), userID)
	if err != nil || st.LastSyncAt == nil || *st.LastSyncAt != seedSyncAt || !strings.Contains(st.LastError, "timed out") {
		t.Fatalf("timeout status should retain last_sync_at and record timeout error: %+v (%v)", st, err)
	}
	if notifies != 2 {
		t.Fatalf("expected onWorksSynced notification after partial progress, got %d", notifies)
	}
}

func assertConvergedFinalPasses(t *testing.T, fx *serviceFixture, svc *Service, mock *incrementalMockServer, seedSyncAt string) {
	t.Helper()
	ctx := context.Background()
	fx.advance(5 * time.Minute)
	stFinal, err := svc.SyncUser(ctx, fx.alice.ID)
	if err != nil || stFinal.LastError != "" || stFinal.LastSyncAt == nil || *stFinal.LastSyncAt == seedSyncAt {
		t.Fatalf("pass 4 expected full sync completion: %+v (%v)", stFinal, err)
	}
	if _, order := mock.resetFetches(); !reflect.DeepEqual(order, []string{"li_1"}) {
		t.Fatalf("pass 4 fetch order = %v, want [li_1]", order)
	}
	assertWorkCount(t, fx.lib, fx.alice.ID, 8)
	snaps, err := fx.lib.ListAudiobookRunSnapshots(ctx, fx.alice.ID)
	if err != nil || len(snaps) != 8 {
		t.Fatalf("final snapshot count = %d (err=%v), want 8", len(snaps), err)
	}
	if _, err := svc.SyncUser(ctx, fx.alice.ID); err != nil {
		t.Fatalf("converged sync: %v", err)
	}
	if n, _ := mock.resetFetches(); n != 0 {
		t.Fatalf("converged sync fetches = %d, want 0", n)
	}
}

func TestUserLockPreemptBeforeSetBackgroundCancel(t *testing.T) {
	t.Parallel()
	ul := newUserLock()
	if !ul.tryLock() {
		t.Fatal("expected tryLock to succeed")
	}
	waitDone := make(chan error, 1)
	go func() {
		waitDone <- ul.lockPreemptBackground(context.Background())
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		ul.bgMu.Lock()
		waiters := ul.preemptWaiters
		ul.bgMu.Unlock()
		if waiters == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for preemptWaiters == 1")
		}
		time.Sleep(2 * time.Millisecond)
	}

	bgCtx, cancel := context.WithCancel(context.Background())
	ul.setBackgroundCancel(cancel)
	if !errors.Is(bgCtx.Err(), context.Canceled) {
		t.Fatalf("expected immediate cancellation when preempt waiter is waiting, got %v", bgCtx.Err())
	}
	ul.setBackgroundCancel(nil)
	ul.unlock()

	select {
	case err := <-waitDone:
		if err != nil {
			t.Fatalf("lockPreemptBackground err = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("lockPreemptBackground did not acquire lock promptly")
	}
	ul.unlock()
}

type preemptGateServer struct {
	srv            *httptest.Server
	blockV1        atomic.Bool
	blockV2Mode    atomic.Int32 // 0=pass, 1=block until releaseV2, 2=block until canceled
	v1Entered      chan struct{}
	v2Entered      chan struct{}
	releaseV2      chan struct{}
	v1Canceled     chan struct{}
	v2Canceled     chan struct{}
	v1AfterRotate  atomic.Int32
	reqsAfterClear atomic.Int32
	rotated        atomic.Bool
	unlinked       atomic.Bool
}

func startPreemptGateServer(t *testing.T) *preemptGateServer {
	t.Helper()
	g := &preemptGateServer{
		v1Entered:  make(chan struct{}, 8),
		v2Entered:  make(chan struct{}, 8),
		releaseV2:  make(chan struct{}),
		v1Canceled: make(chan struct{}, 8),
		v2Canceled: make(chan struct{}, 8),
	}
	g.srv = httptest.NewServer(http.HandlerFunc(g.handle))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *preemptGateServer) handle(w http.ResponseWriter, r *http.Request) {
	if g.unlinked.Load() {
		g.reqsAfterClear.Add(1)
	}
	switch r.Header.Get("Authorization") {
	case "Bearer tok_v1":
		if g.rotated.Load() {
			g.v1AfterRotate.Add(1)
		}
		if g.blockV1.Load() {
			notifyGate(g.v1Entered)
			<-r.Context().Done()
			notifyGate(g.v1Canceled)
			return
		}
		g.serveBook(w, r.URL.Path, "li_dune", "Dune")
	case "Bearer tok_v2":
		if mode := g.blockV2Mode.Load(); mode != 0 && !g.waitV2(r, mode) {
			return
		}
		g.serveBook(w, r.URL.Path, "li_hyperion", "Hyperion")
	default:
		w.WriteHeader(http.StatusUnauthorized)
	}
}

func notifyGate(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (g *preemptGateServer) waitV2(r *http.Request, mode int32) bool {
	notifyGate(g.v2Entered)
	if mode == 2 {
		<-r.Context().Done()
		notifyGate(g.v2Canceled)
		return false
	}
	select {
	case <-g.releaseV2:
		return true
	case <-r.Context().Done():
		notifyGate(g.v2Canceled)
		return false
	}
}

func (g *preemptGateServer) serveBook(w http.ResponseWriter, path, itemID, title string) {
	switch path {
	case "/api/libraries":
		_, _ = w.Write([]byte(`{"libraries":[]}`))
	case "/api/me":
		_, _ = fmt.Fprintf(w, `{"id":"abs_preempt","mediaProgress":[{"id":"mp_%s","libraryItemId":"%s","progress":1,"currentTime":36000,"isFinished":true,"startedAt":1735689600000,"finishedAt":1735776000000}]}`, itemID, itemID)
	case "/api/items/" + itemID:
		_, _ = fmt.Fprintf(w, `{"id":"%s","mediaType":"book","media":{"metadata":{"title":"%s","authorName":"Author"},"duration":36000,"audioFiles":[{"ino":"1"}]}}`, itemID, title)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func waitForGate(t *testing.T, ch <-chan struct{}, desc string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s", desc)
	}
}

func TestServicePreemptBackgroundPollOnRotateAndUnlink(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newServiceFixture(t)
	gate := startPreemptGateServer(t)

	svc, err := NewService(Config{
		DB: fx.conn, Library: fx.lib, MasterKey: testMasterKey(t), AllowedURLsEnv: gate.srv.URL,
		SyncTimeout: 5 * time.Second, Now: fx.now,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	if _, err := svc.SaveCredentials(ctx, fx.alice.ID, gate.srv.URL, "tok_v1"); err != nil {
		t.Fatalf("save tok_v1: %v", err)
	}
	svc.RunOnce(ctx)
	waitForLinkedSync(t, svc, fx.alice.ID)
	assertWorkCount(t, fx.lib, fx.alice.ID, 1)

	assertRotatePreemptsPoll(t, fx, svc, gate)
	assertUnlinkPreemptsPoll(t, fx, svc, gate)
}

func assertRotatePreemptsPoll(t *testing.T, fx *serviceFixture, svc *Service, gate *preemptGateServer) {
	t.Helper()
	gate.blockV1.Store(true)
	gate.blockV2Mode.Store(1)
	startPass(t, svc)
	waitForGate(t, gate.v1Entered, "blocked tok_v1 request")

	rotCtx, rotCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer rotCancel()
	stRot, err := svc.SaveCredentials(rotCtx, fx.alice.ID, gate.srv.URL, "tok_v2")
	if err != nil {
		t.Fatalf("rotate credentials during active background poll: %v", err)
	}
	gate.rotated.Store(true)
	if !stRot.Linked || stRot.LastSyncAt != nil || stRot.LastError != "" {
		t.Fatalf("expected clean reset status after rotation, got %+v", stRot)
	}
	waitForGate(t, gate.v1Canceled, "blocked tok_v1 request cancellation")

	_, joinRotated := startPass(t, svc)
	waitForGate(t, gate.v2Entered, "background poll with rotated tok_v2")
	gate.blockV2Mode.Store(0)
	close(gate.releaseV2)
	waitForWorkCount(t, fx.lib, fx.alice.ID, 2)
	joinRotated()
	if gate.v1AfterRotate.Load() != 0 {
		t.Fatalf("observed %d stale tok_v1 requests after rotation", gate.v1AfterRotate.Load())
	}
}

func assertUnlinkPreemptsPoll(t *testing.T, fx *serviceFixture, svc *Service, gate *preemptGateServer) {
	t.Helper()
	gate.blockV2Mode.Store(2)
	startPass(t, svc)
	waitForGate(t, gate.v2Entered, "blocked tok_v2 request")

	delCtx, delCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer delCancel()
	if err := svc.DeleteCredentials(delCtx, fx.alice.ID); err != nil {
		t.Fatalf("delete credentials during active background poll: %v", err)
	}
	gate.unlinked.Store(true)
	waitForGate(t, gate.v2Canceled, "blocked tok_v2 request cancellation")
	time.Sleep(100 * time.Millisecond)

	stAfter, err := svc.Status(context.Background(), fx.alice.ID)
	if err != nil || stAfter.Linked || stAfter.ServerURL != "" || stAfter.LastSyncAt != nil || stAfter.LastError != "" {
		t.Fatalf("unexpected status after unlink preemption: %+v (%v)", stAfter, err)
	}
	if gate.reqsAfterClear.Load() != 0 {
		t.Fatalf("observed %d upstream requests after unlink", gate.reqsAfterClear.Load())
	}
	assertWorkCount(t, fx.lib, fx.alice.ID, 2)
}

func waitForLinkedSync(t *testing.T, svc *Service, userID string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		st, err := svc.Status(context.Background(), userID)
		if err == nil && st.LastSyncAt != nil && st.LastError == "" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for sync: st=%+v err=%v", st, err)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func waitForWorkCount(t *testing.T, lib *library.Store, userID string, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		_, total, err := lib.ListWorks(context.Background(), userID, library.ListFilter{})
		if err == nil && total == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %d works (got %d, err=%v)", want, total, err)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestDedupeEligibleProgress(t *testing.T) {
	t.Parallel()
	ts := func(v int64) *unixMilli { m := unixMilli(v); return &m }
	entries := []ProgressEntry{
		{LibraryItemID: "li_a", Progress: 0, LastUpdate: ts(999)},
		{LibraryItemID: "li_a", Progress: 0.3, LastUpdate: ts(200)},
		{LibraryItemID: "li_a", Progress: 0.8, IsFinished: true, LastUpdate: ts(200)},
		{LibraryItemID: "li_b", Progress: 0.2, LastUpdate: ts(100)},
		{LibraryItemID: "li_b", Progress: 1, IsFinished: true, LastUpdate: ts(300)},
		{LibraryItemID: "li_ep", EpisodeID: "ep_1", Progress: 1, IsFinished: true, LastUpdate: ts(500)},
	}
	got := dedupeEligibleProgress("https://abs.example", "u1", entries)
	if len(got) != 2 {
		t.Fatalf("dedupe len = %d, want 2: %+v", len(got), got)
	}
	wantKeyA := DeriveSourceKey("https://abs.example", "u1", "li_a")
	wantKeyB := DeriveSourceKey("https://abs.example", "u1", "li_b")
	// Equal-timestamp tie keeps the first-seen entry (progress 0.3, not finished).
	if got[0].sourceKey != wantKeyA || got[0].entry.Progress != 0.3 || got[0].entry.IsFinished {
		t.Fatalf("got[0] = (%s, progress %v, finished %v), want (%s, 0.3, false)", got[0].sourceKey, got[0].entry.Progress, got[0].entry.IsFinished, wantKeyA)
	}
	// Strictly newer entry (progress 1, finished) wins for li_b.
	if got[1].sourceKey != wantKeyB || got[1].entry.Progress != 1 || !got[1].entry.IsFinished {
		t.Fatalf("got[1] = (%s, progress %v, finished %v), want (%s, 1, true)", got[1].sourceKey, got[1].entry.Progress, got[1].entry.IsFinished, wantKeyB)
	}
}

func TestServiceDuplicateProgressExistingRunUsesNewest(t *testing.T) {
	t.Parallel()
	oldEntry := map[string]any{
		"id": "mp_old", "libraryItemId": "li_dup", "duration": 7200,
		"progress": 0.4, "currentTime": 2880, "isFinished": false,
		"startedAt": 1735689600000, "lastUpdate": 1735700000000,
	}
	newEntry := map[string]any{
		"id": "mp_new", "libraryItemId": "li_dup", "duration": 7200,
		"progress": 1, "currentTime": 7200, "isFinished": true,
		"startedAt": 1735689600000, "finishedAt": 1735862400000, "lastUpdate": 1735862400000,
	}

	for _, tc := range []struct {
		name    string
		entries []map[string]any
	}{
		{name: "new_then_old", entries: []map[string]any{newEntry, oldEntry}},
		{name: "old_then_new", entries: []map[string]any{oldEntry, newEntry}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			fx := newServiceFixture(t)
			mock := startIncrementalMockServer(t)
			mock.addBook("li_dup", "Duplicate Order Book", 7200.4)
			mock.setSnapshot([]map[string]any{newEntry}, 0)

			var notifies atomic.Int32
			svc, err := NewService(Config{
				DB: fx.conn, Library: fx.lib, MasterKey: testMasterKey(t), AllowedURLsEnv: mock.srv.URL,
				Now: fx.now, OnWorksSynced: func() { notifies.Add(1) },
			})
			if err != nil {
				t.Fatalf("new service: %v", err)
			}
			if _, err := svc.SaveCredentials(ctx, fx.alice.ID, mock.srv.URL, "tok_dup"); err != nil {
				t.Fatalf("save creds: %v", err)
			}
			if _, err := svc.SyncUser(ctx, fx.alice.ID); err != nil {
				t.Fatalf("seed sync: %v", err)
			}
			mock.resetFetches()
			if notifies.Load() != 1 {
				t.Fatalf("seed notifies = %d, want 1", notifies.Load())
			}

			if _, err := fx.conn.ExecContext(ctx, `
				CREATE TABLE read_run_updates (id INTEGER PRIMARY KEY AUTOINCREMENT);
				CREATE TRIGGER count_read_run_updates
				AFTER UPDATE ON read_runs
				BEGIN
					INSERT INTO read_run_updates (id) VALUES (NULL);
				END;
			`); err != nil {
				t.Fatalf("install update counter trigger: %v", err)
			}

			mock.setSnapshot(tc.entries, 0)
			fx.advance(5 * time.Minute)
			if _, err := svc.SyncUser(ctx, fx.alice.ID); err != nil {
				t.Fatalf("duplicate sync: %v", err)
			}
			if n, _ := mock.resetFetches(); n != 0 {
				t.Fatalf("duplicate sync fetches = %d, want 0", n)
			}
			if notifies.Load() != 1 {
				t.Fatalf("duplicate sync fired spurious OnWorksSynced: notifies = %d, want 1", notifies.Load())
			}
			var updates int
			if err := fx.conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM read_run_updates`).Scan(&updates); err != nil {
				t.Fatalf("count read_run_updates: %v", err)
			}
			if updates != 0 {
				t.Fatalf("duplicate sync triggered %d read_runs updates, want 0", updates)
			}
			assertWorkRunState(t, fx.lib, fx.alice.ID, "Duplicate Order Book", "read", "finished", "2025-01-03T00:00:00Z", 7200)
		})
	}
}

func TestServicePartialLocalPersistenceFailureAndRetry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newServiceFixture(t)
	mock := startIncrementalMockServer(t)

	mock.addBook("li_prior", "Prior Synced Book", 3600)
	mock.addBook("li_first", "First New Book", 4800)
	mock.addBook("li_second", "Second New Book", 5400)

	priorEntry := makeIncrementalEntry(0, 1735000000000)
	priorEntry["id"], priorEntry["libraryItemId"] = "mp_prior", "li_prior"
	firstNew := makeIncrementalEntry(1, 1735862400000) // newest: processed first and commits
	firstNew["id"], firstNew["libraryItemId"] = "mp_first", "li_first"
	secondNew := makeIncrementalEntry(2, 1735776000000) // older: processed second and fails trigger
	secondNew["id"], secondNew["libraryItemId"] = "mp_second", "li_second"

	const secretToken = "tok_secret_partial_fail"
	var notifies atomic.Int32
	svc, err := NewService(Config{
		DB: fx.conn, Library: fx.lib, MasterKey: testMasterKey(t), AllowedURLsEnv: mock.srv.URL,
		Now: fx.now, OnWorksSynced: func() { notifies.Add(1) },
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	if _, err := svc.SaveCredentials(ctx, fx.alice.ID, mock.srv.URL, secretToken); err != nil {
		t.Fatalf("save creds: %v", err)
	}

	mock.setSnapshot([]map[string]any{priorEntry}, 0)
	st0, err := svc.SyncUser(ctx, fx.alice.ID)
	if err != nil || st0.LastSyncAt == nil {
		t.Fatalf("prior sync: %+v (%v)", st0, err)
	}
	priorSyncAt := *st0.LastSyncAt
	mock.resetFetches()

	if _, err := fx.conn.ExecContext(ctx, `
		CREATE TRIGGER fail_second_new_run
		BEFORE INSERT ON read_runs
		WHEN (SELECT COUNT(*) FROM read_runs WHERE user_id = NEW.user_id AND source = 'audiobookshelf') >= 2
		BEGIN
			SELECT RAISE(ABORT, 'INTERNAL_SQLITE_WRITE_FAILURE_DO_NOT_LEAK');
		END;
	`); err != nil {
		t.Fatalf("install failure trigger: %v", err)
	}

	mock.setSnapshot([]map[string]any{priorEntry, firstNew, secondNew}, 0)
	fx.advance(15 * time.Minute)
	if _, err := svc.SyncUser(ctx, fx.alice.ID); err == nil {
		t.Fatal("expected SyncUser error on mid-snapshot read_runs write failure")
	}
	if _, order := mock.resetFetches(); !reflect.DeepEqual(order, []string{"li_first", "li_second"}) {
		t.Fatalf("failing sync fetch order = %v, want [li_first li_second]", order)
	}
	stFail, err := svc.Status(ctx, fx.alice.ID)
	if err != nil {
		t.Fatalf("status after failure: %v", err)
	}
	if stFail.LastSyncAt == nil || *stFail.LastSyncAt != priorSyncAt {
		t.Fatalf("expected prior LastSyncAt %q retained, got %+v", priorSyncAt, stFail)
	}
	if stFail.LastError == "" || strings.Contains(stFail.LastError, "INTERNAL_SQLITE_WRITE_FAILURE") || strings.Contains(stFail.LastError, secretToken) {
		t.Fatalf("unsafe or empty LastError: %q", stFail.LastError)
	}
	if notifies.Load() != 2 {
		t.Fatalf("expected notification for committed first new item, notifies = %d, want 2", notifies.Load())
	}

	assertWorkCount(t, fx.lib, fx.alice.ID, 2)
	assertWorkRunState(t, fx.lib, fx.alice.ID, "Prior Synced Book", "read", "finished", "2024-12-24T00:26:40Z", 3600)
	assertWorkRunState(t, fx.lib, fx.alice.ID, "First New Book", "read", "finished", "2025-01-03T00:00:00Z", 4800)

	if _, err := fx.conn.ExecContext(ctx, `DROP TRIGGER fail_second_new_run`); err != nil {
		t.Fatalf("drop failure trigger: %v", err)
	}
	fx.advance(15 * time.Minute)
	stRetry, err := svc.SyncUser(ctx, fx.alice.ID)
	if err != nil {
		t.Fatalf("retry sync: %v", err)
	}
	if stRetry.LastError != "" || stRetry.LastSyncAt == nil || *stRetry.LastSyncAt == priorSyncAt {
		t.Fatalf("retry status did not clear error and advance LastSyncAt: %+v", stRetry)
	}
	if _, order := mock.resetFetches(); !reflect.DeepEqual(order, []string{"li_second"}) {
		t.Fatalf("retry fetch order = %v, want [li_second]", order)
	}

	assertWorkCount(t, fx.lib, fx.alice.ID, 3)
	assertWorkRunState(t, fx.lib, fx.alice.ID, "Prior Synced Book", "read", "finished", "2024-12-24T00:26:40Z", 3600)
	assertWorkRunState(t, fx.lib, fx.alice.ID, "First New Book", "read", "finished", "2025-01-03T00:00:00Z", 4800)
	assertWorkRunState(t, fx.lib, fx.alice.ID, "Second New Book", "read", "finished", "2025-01-02T00:00:00Z", 5400)

	var runCount, readBooks int
	if err := fx.conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM read_runs WHERE user_id = ? AND source = 'audiobookshelf'`, fx.alice.ID).Scan(&runCount); err != nil {
		t.Fatalf("count read_runs: %v", err)
	}
	if err := fx.conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM user_books WHERE user_id = ? AND status = 'read'`, fx.alice.ID).Scan(&readBooks); err != nil {
		t.Fatalf("count user_books: %v", err)
	}
	if runCount != 3 || readBooks != 3 {
		t.Fatalf("converged counts: read_runs=%d read user_books=%d, want 3 and 3", runCount, readBooks)
	}
}

func TestServiceMalformedItemResponseFailsSync(t *testing.T) {
	t.Parallel()
	const secretToken = "tok_secret_item_validation"
	const payloadLeak = "SECRET_ITEM_BODY_DO_NOT_LEAK"

	cases := []struct {
		name string
		raw  string
	}{
		{name: "null", raw: `null`},
		{name: "empty_object", raw: `{}`},
		{name: "missing_media_type", raw: `{"id":"li_target","media":{"metadata":{"title":"Missing Type"}},"secret":"` + payloadLeak + `"}`},
		{name: "blank_media_type", raw: `{"id":"li_target","mediaType":"   ","secret":"` + payloadLeak + `"}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			fx := newServiceFixture(t)

			var includeTarget atomic.Bool
			var targetBody atomic.Value
			targetBody.Store(tc.raw)

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/libraries":
					_, _ = w.Write([]byte(`{"libraries":[]}`))
				case "/api/me":
					if !includeTarget.Load() {
						_, _ = w.Write([]byte(`{"id":"abs_u1","mediaProgress":[{"id":"mp_prior","libraryItemId":"li_prior","duration":3600,"progress":1,"currentTime":3600,"isFinished":true,"startedAt":1735689600000,"finishedAt":1735776000000}]}`))
						return
					}
					_, _ = w.Write([]byte(`{"id":"abs_u1","mediaProgress":[
						{"id":"mp_prior","libraryItemId":"li_prior","duration":3600,"progress":1,"currentTime":3600,"isFinished":true,"startedAt":1735689600000,"finishedAt":1735776000000},
						{"id":"mp_target","libraryItemId":"li_target","duration":7200,"progress":0.5,"currentTime":3600,"isFinished":false,"startedAt":1735862400000}
					]}`))
				case "/api/items/li_prior":
					_, _ = w.Write([]byte(`{"id":"li_prior","mediaType":"book","media":{"metadata":{"title":"Prior Book","authorName":"A. Author"},"duration":3600,"audioFiles":[{"ino":"1"}]}}`))
				case "/api/items/li_target":
					_, _ = w.Write([]byte(targetBody.Load().(string)))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(srv.Close)

			svc, err := NewService(Config{
				DB: fx.conn, Library: fx.lib, MasterKey: testMasterKey(t), AllowedURLsEnv: srv.URL, Now: fx.now,
			})
			if err != nil {
				t.Fatalf("new service: %v", err)
			}
			if _, err := svc.SaveCredentials(ctx, fx.alice.ID, srv.URL, secretToken); err != nil {
				t.Fatalf("save creds: %v", err)
			}

			st0, err := svc.SyncUser(ctx, fx.alice.ID)
			if err != nil || st0.LastSyncAt == nil {
				t.Fatalf("seed sync: %+v (%v)", st0, err)
			}
			priorSyncAt := *st0.LastSyncAt
			assertWorkCount(t, fx.lib, fx.alice.ID, 1)

			includeTarget.Store(true)
			fx.advance(15 * time.Minute)
			_, err = svc.SyncUser(ctx, fx.alice.ID)
			var upErr *UpstreamError
			if !errors.As(err, &upErr) || upErr.Message != "audiobookshelf returned invalid item response" {
				t.Fatalf("expected *UpstreamError invalid item response, got %T %v", err, err)
			}
			if strings.Contains(err.Error(), secretToken) || strings.Contains(err.Error(), payloadLeak) {
				t.Fatalf("sync error leaked secret: %v", err)
			}

			stFail, err := svc.Status(ctx, fx.alice.ID)
			if err != nil {
				t.Fatalf("status after failure: %v", err)
			}
			if stFail.LastSyncAt == nil || *stFail.LastSyncAt != priorSyncAt {
				t.Fatalf("expected last_sync_at %q unchanged, got %+v", priorSyncAt, stFail)
			}
			if stFail.LastError != "audiobookshelf returned invalid item response" {
				t.Fatalf("unexpected last_error: %q", stFail.LastError)
			}
			assertWorkCount(t, fx.lib, fx.alice.ID, 1)
			assertWorkRunState(t, fx.lib, fx.alice.ID, "Prior Book", "read", "finished", "2025-01-02T00:00:00Z", 3600)
		})
	}

	t.Run("explicit_non_book_and_ebook_skip_cleanly", func(t *testing.T) {
		ctx := context.Background()
		fx := newServiceFixture(t)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/libraries":
				_, _ = w.Write([]byte(`{"libraries":[]}`))
			case "/api/me":
				_, _ = w.Write([]byte(`{"id":"abs_u1","mediaProgress":[
					{"id":"mp_prior","libraryItemId":"li_prior","duration":3600,"progress":1,"currentTime":3600,"isFinished":true,"startedAt":1735689600000,"finishedAt":1735776000000},
					{"id":"mp_pod","libraryItemId":"li_pod","progress":0.5,"currentTime":300,"isFinished":false,"startedAt":1735776000000},
					{"id":"mp_vid","libraryItemId":"li_vid","progress":0.5,"currentTime":300,"isFinished":false,"startedAt":1735776000000},
					{"id":"mp_eb","libraryItemId":"li_eb","progress":1,"currentTime":0,"isFinished":true,"ebookProgress":1,"startedAt":1735776000000,"finishedAt":1735862400000}
				]}`))
			case "/api/items/li_prior":
				_, _ = w.Write([]byte(`{"id":"li_prior","mediaType":"book","media":{"metadata":{"title":"Prior Book","authorName":"A. Author"},"duration":3600,"audioFiles":[{"ino":"1"}]}}`))
			case "/api/items/li_pod":
				_, _ = w.Write([]byte(`{"id":"li_pod","mediaType":"podcast","media":{"metadata":{"title":"Tech Podcast"},"duration":1800}}`))
			case "/api/items/li_vid":
				_, _ = w.Write([]byte(`{"id":"li_vid","mediaType":"video","media":{"metadata":{"title":"Lecture Video"},"duration":1800}}`))
			case "/api/items/li_eb":
				_, _ = w.Write([]byte(`{"id":"li_eb","mediaType":"book","media":{"metadata":{"title":"Pure Ebook","authorName":"E. Reader"},"duration":0,"audioFiles":[],"tracks":[],"ebookFile":{"ino":"eb1"},"ebookFormat":"epub"}}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)

		svc, err := NewService(Config{
			DB: fx.conn, Library: fx.lib, MasterKey: testMasterKey(t), AllowedURLsEnv: srv.URL, Now: fx.now,
		})
		if err != nil {
			t.Fatalf("new service: %v", err)
		}
		if _, err := svc.SaveCredentials(ctx, fx.alice.ID, srv.URL, secretToken); err != nil {
			t.Fatalf("save creds: %v", err)
		}

		st, err := svc.SyncUser(ctx, fx.alice.ID)
		if err != nil {
			t.Fatalf("sync failed: %v", err)
		}
		if st.LastError != "" || st.LastSyncAt == nil || *st.LastSyncAt != "2026-06-01T10:00:00Z" {
			t.Fatalf("unexpected sync status: %+v", st)
		}
		assertWorkCount(t, fx.lib, fx.alice.ID, 1)
		assertWorkRunState(t, fx.lib, fx.alice.ID, "Prior Book", "read", "finished", "2025-01-02T00:00:00Z", 3600)
	})
}

func TestServiceRecordSyncSuccessFailureAndIdempotentRetry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newServiceFixture(t)

	var (
		mu             sync.Mutex
		meBody         = `{"id":"abs_rs","mediaProgress":[{"id":"mp_seed","libraryItemId":"li_seed","duration":3600,"progress":1,"isFinished":true,"startedAt":1735689600000,"finishedAt":1735776000000}]}`
		inventoryItems = []map[string]any{inventoryBook("li_seed", "Seed Audiobook", true)}
		itemFetches    atomic.Int32
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/me":
			mu.Lock()
			body := meBody
			mu.Unlock()
			_, _ = w.Write([]byte(body))
		case "/api/items/li_seed":
			itemFetches.Add(1)
			_ = json.NewEncoder(w).Encode(inventoryBook("li_seed", "Seed Audiobook", true))
		case "/api/items/li_new":
			itemFetches.Add(1)
			_ = json.NewEncoder(w).Encode(inventoryBook("li_new", "New Audiobook", true))
		case "/api/libraries":
			_, _ = w.Write([]byte(`{"libraries":[{"id":"books","mediaType":"book"}]}`))
		case "/api/libraries/books/items":
			mu.Lock()
			items := append([]map[string]any(nil), inventoryItems...)
			mu.Unlock()
			writeInventoryPage(w, 0, len(items), items)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(upstream.Close)

	var notifies atomic.Int32
	svc, err := NewService(Config{
		DB: fx.conn, Library: fx.lib, MasterKey: testMasterKey(t), AllowedURLsEnv: upstream.URL,
		Now: fx.now, OnWorksSynced: func() { notifies.Add(1) },
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	if _, err := svc.SaveCredentials(ctx, fx.alice.ID, upstream.URL, "tok_record_success"); err != nil {
		t.Fatalf("save creds: %v", err)
	}

	st0, err := svc.SyncUser(ctx, fx.alice.ID)
	if err != nil || st0.LastSyncAt == nil {
		t.Fatalf("seed sync: %+v (%v)", st0, err)
	}
	priorSyncAt := *st0.LastSyncAt
	if notifies.Load() != 1 {
		t.Fatalf("seed notifies = %d, want 1", notifies.Load())
	}
	itemFetches.Store(0)

	// Next sync commits both a new run and a new managed inventory copy, then fails RecordSyncSuccess.
	mu.Lock()
	meBody = `{"id":"abs_rs","mediaProgress":[
		{"id":"mp_seed","libraryItemId":"li_seed","duration":3600,"progress":1,"isFinished":true,"startedAt":1735689600000,"finishedAt":1735776000000},
		{"id":"mp_new","libraryItemId":"li_new","duration":4800,"progress":1,"isFinished":true,"startedAt":1735862400000,"finishedAt":1735948800000}
	]}`
	inventoryItems = []map[string]any{
		inventoryBook("li_seed", "Seed Audiobook", true),
		inventoryBook("li_new", "New Audiobook", true),
		inventoryBook("li_unstarted", "Unstarted Inventory Book", true),
	}
	mu.Unlock()

	if _, err := fx.conn.ExecContext(ctx, `
		CREATE TRIGGER fail_record_sync_success
		BEFORE UPDATE ON audiobookshelf_connections
		BEGIN
			SELECT RAISE(ABORT, 'SQLITE_STATUS_WRITE_FAILURE_DO_NOT_LEAK');
		END;
	`); err != nil {
		t.Fatalf("install status trigger: %v", err)
	}
	t.Cleanup(func() {
		_, _ = fx.conn.ExecContext(context.Background(), `DROP TRIGGER IF EXISTS fail_record_sync_success`)
	})

	fx.advance(15 * time.Minute)
	if _, err := svc.SyncUser(ctx, fx.alice.ID); err == nil {
		t.Fatal("expected error when RecordSyncSuccess fails")
	}
	stFail, err := svc.Status(ctx, fx.alice.ID)
	if err != nil {
		t.Fatalf("status after RecordSyncSuccess failure: %v", err)
	}
	if stFail.LastSyncAt == nil || *stFail.LastSyncAt != priorSyncAt {
		t.Fatalf("last_sync_at falsely advanced: got %+v, want %q", stFail, priorSyncAt)
	}
	if notifies.Load() != 2 {
		t.Fatalf("expected 1 notification for committed snapshot changes, got %d", notifies.Load())
	}
	assertWorkCount(t, fx.lib, fx.alice.ID, 3)
	assertObservationCount(t, fx.conn, fx.alice.ID, 3)
	assertWorkRunState(t, fx.lib, fx.alice.ID, "New Audiobook", "read", "finished", "2025-01-04T00:00:00Z", 4800)

	// Retry after the DB write issue clears converges idempotently without duplicates or redundant notifications.
	if _, err := fx.conn.ExecContext(ctx, `DROP TRIGGER fail_record_sync_success`); err != nil {
		t.Fatalf("drop status trigger: %v", err)
	}
	itemFetches.Store(0)
	fx.advance(15 * time.Minute)
	stRetry, err := svc.SyncUser(ctx, fx.alice.ID)
	if err != nil {
		t.Fatalf("retry sync: %v", err)
	}
	if stRetry.LastError != "" || stRetry.LastSyncAt == nil || *stRetry.LastSyncAt == priorSyncAt {
		t.Fatalf("retry did not advance last_sync_at cleanly: %+v", stRetry)
	}
	if itemFetches.Load() != 0 {
		t.Fatalf("retry performed %d FetchItem calls, want 0", itemFetches.Load())
	}
	if notifies.Load() != 2 {
		t.Fatalf("retry fired redundant onWorksSynced notification: got %d, want 2", notifies.Load())
	}
	assertWorkCount(t, fx.lib, fx.alice.ID, 3)
	assertObservationCount(t, fx.conn, fx.alice.ID, 3)
	var runs, copies int
	if err := fx.conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM read_runs WHERE user_id = ? AND source = 'audiobookshelf'`, fx.alice.ID).Scan(&runs); err != nil {
		t.Fatalf("count read_runs: %v", err)
	}
	if err := fx.conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM copies WHERE audiobookshelf_url != ''`).Scan(&copies); err != nil {
		t.Fatalf("count managed copies: %v", err)
	}
	if runs != 2 || copies != 3 {
		t.Fatalf("converged counts: runs=%d copies=%d, want 2 and 3", runs, copies)
	}
}

func TestServicePersistErrorFailureSignalKeepsLastSuccess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newServiceFixture(t)

	var failUpstream atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failUpstream.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("SECRET_UPSTREAM_BODY"))
			return
		}
		switch r.URL.Path {
		case "/api/me":
			_, _ = w.Write([]byte(`{"id":"abs_pe","mediaProgress":[]}`))
		case "/api/libraries":
			_, _ = w.Write([]byte(`{"libraries":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(upstream.Close)

	buf := &bytes.Buffer{}
	svc, err := NewService(Config{
		DB: fx.conn, Library: fx.lib, MasterKey: testMasterKey(t), AllowedURLsEnv: upstream.URL,
		Now: fx.now, AuditLogger: slog.New(slog.NewJSONHandler(buf, nil)),
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	if _, err := svc.SaveCredentials(ctx, fx.alice.ID, upstream.URL, "tok_persist_secret"); err != nil {
		t.Fatalf("save creds: %v", err)
	}
	st0, err := svc.SyncUser(ctx, fx.alice.ID)
	if err != nil || st0.LastSyncAt == nil {
		t.Fatalf("seed sync: %+v (%v)", st0, err)
	}
	priorSyncAt := *st0.LastSyncAt

	// Upstream now rejects the token, and the last_error write itself fails.
	if _, err := fx.conn.ExecContext(ctx, `
		CREATE TRIGGER fail_persist_last_error
		BEFORE UPDATE OF last_error ON audiobookshelf_connections
		BEGIN
			SELECT RAISE(ABORT, 'PERSIST_DB_DETAIL');
		END;
	`); err != nil {
		t.Fatalf("install trigger: %v", err)
	}
	failUpstream.Store(true)
	fx.advance(15 * time.Minute)
	buf.Reset()

	if _, err := svc.SyncUser(ctx, fx.alice.ID); err == nil {
		t.Fatal("expected upstream sync error")
	}

	var rec map[string]any
	if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
		t.Fatalf("persist-failure audit record not emitted: %q (%v)", buf.String(), err)
	}
	if rec["event"] != "sync_status_persist" || rec["outcome"] != "failed" || rec["user_id"] != fx.alice.ID {
		t.Fatalf("unexpected persist-failure record: %v", rec)
	}
	for _, secret := range []string{"tok_persist_secret", upstream.URL, "SECRET_UPSTREAM_BODY"} {
		if strings.Contains(buf.String(), secret) {
			t.Fatalf("persist-failure signal leaked %q: %s", secret, buf.String())
		}
	}

	st, err := svc.Status(ctx, fx.alice.ID)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if st.LastSyncAt == nil || *st.LastSyncAt != priorSyncAt {
		t.Fatalf("last_sync_at overwritten: got %+v, want %q", st, priorSyncAt)
	}
}

func TestServiceAllowlistRevocationBlocksCallsAndPreservesStatus(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newServiceFixture(t)
	const secretToken = "tok_secret_revoked_allowlist"

	var upstreamReqs atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamReqs.Add(1)
		switch r.URL.Path {
		case "/api/libraries":
			_, _ = w.Write([]byte(`{"libraries":[]}`))
		case "/api/me":
			_, _ = w.Write([]byte(`{"id":"abs_revoked","mediaProgress":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(upstream.Close)

	svc1, err := NewService(Config{
		DB:             fx.conn,
		Library:        fx.lib,
		MasterKey:      testMasterKey(t),
		AllowedURLsEnv: upstream.URL,
		Now:            fx.now,
	})
	if err != nil {
		t.Fatalf("new initial service: %v", err)
	}
	if _, err := svc1.SaveCredentials(ctx, fx.alice.ID, upstream.URL, secretToken); err != nil {
		t.Fatalf("save credentials: %v", err)
	}
	st0, err := svc1.SyncUser(ctx, fx.alice.ID)
	if err != nil || st0.LastSyncAt == nil {
		t.Fatalf("initial sync: st=%+v err=%v", st0, err)
	}
	priorSyncAt := *st0.LastSyncAt

	upstreamReqs.Store(0)

	svc2, err := NewService(Config{
		DB:             fx.conn,
		Library:        fx.lib,
		MasterKey:      testMasterKey(t),
		AllowedURLsEnv: "https://other.example",
		Now:            fx.now,
	})
	if err != nil {
		t.Fatalf("new restricted service: %v", err)
	}
	if !svc2.Enabled() {
		t.Fatal("expected restricted service to remain enabled with non-empty allowlist")
	}

	if err := svc2.TestConnection(ctx, fx.alice.ID); !errors.Is(err, ErrDisallowedURL) {
		t.Fatalf("TestConnection err = %v; want ErrDisallowedURL", err)
	} else if strings.Contains(err.Error(), secretToken) {
		t.Fatalf("TestConnection leaked token: %v", err)
	}
	if upstreamReqs.Load() != 0 {
		t.Fatalf("TestConnection sent %d upstream requests, want 0", upstreamReqs.Load())
	}

	fx.advance(15 * time.Minute)
	if _, err := svc2.SyncUser(ctx, fx.alice.ID); !errors.Is(err, ErrDisallowedURL) {
		t.Fatalf("SyncUser err = %v; want ErrDisallowedURL", err)
	} else if strings.Contains(err.Error(), secretToken) {
		t.Fatalf("SyncUser leaked token: %v", err)
	}
	if upstreamReqs.Load() != 0 {
		t.Fatalf("SyncUser sent %d upstream requests, want 0", upstreamReqs.Load())
	}
	assertRevokedSyncStatus(t, svc2, fx.alice.ID, priorSyncAt, secretToken)

	// Clear last_error so RunOnce must independently record the revocation error.
	if _, err := fx.conn.ExecContext(ctx, `UPDATE audiobookshelf_connections SET last_error = '' WHERE user_id = ?`, fx.alice.ID); err != nil {
		t.Fatalf("clear last_error: %v", err)
	}
	fx.advance(15 * time.Minute)
	svc2.RunOnce(ctx)
	if upstreamReqs.Load() != 0 {
		t.Fatalf("RunOnce sent %d upstream requests, want 0", upstreamReqs.Load())
	}
	assertRevokedSyncStatus(t, svc2, fx.alice.ID, priorSyncAt, secretToken)
}

func assertRevokedSyncStatus(t *testing.T, svc *Service, userID, priorSyncAt, secretToken string) {
	t.Helper()
	st, err := svc.Status(context.Background(), userID)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if st.LastSyncAt == nil || *st.LastSyncAt != priorSyncAt {
		t.Fatalf("last_sync_at = %v, want preserved %q", st.LastSyncAt, priorSyncAt)
	}
	if !strings.Contains(st.LastError, "not permitted by ONSHELF_AUDIOBOOKSHELF_URLS") {
		t.Fatalf("last_error = %q, want substring %q", st.LastError, "not permitted by ONSHELF_AUDIOBOOKSHELF_URLS")
	}
	if strings.Contains(st.LastError, secretToken) {
		t.Fatalf("last_error leaked token: %q", st.LastError)
	}
}

func TestServiceProgressSeriesIngestionOverridesAndIdempotency(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newServiceFixture(t)
	mock := startIncrementalMockServer(t)

	// Pre-create works for backfill (no series, no override), manual edit, and manual clear.
	backfill, err := fx.lib.CreateWork(ctx, fx.alice.ID, library.CreateWorkInput{Title: "Backfill Prog", Authors: []string{"Auth B"}, ASIN: "B301"})
	if err != nil {
		t.Fatal(err)
	}
	edited, err := fx.lib.CreateWork(ctx, fx.alice.ID, library.CreateWorkInput{Title: "Edited Prog", Authors: []string{"Auth E"}, ASIN: "B302"})
	if err != nil {
		t.Fatal(err)
	}
	manualName := "Manual Prog Series"
	if _, err := fx.lib.UpdateWork(ctx, fx.alice.ID, edited.ID, library.UpdateWorkInput{SeriesName: &manualName, SeriesPosition: testFloatPtr(7)}); err != nil {
		t.Fatal(err)
	}
	cleared, err := fx.lib.CreateWork(ctx, fx.alice.ID, library.CreateWorkInput{Title: "Cleared Prog", Authors: []string{"Auth C"}, ASIN: "B303"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.lib.UpdateWork(ctx, fx.alice.ID, cleared.ID, library.UpdateWorkInput{ClearSeries: true}); err != nil {
		t.Fatal(err)
	}

	setItem := func(id string, meta map[string]any) {
		mock.mu.Lock()
		mock.items[id] = map[string]any{
			"id":        id,
			"mediaType": "book",
			"media": map[string]any{
				"metadata":   meta,
				"duration":   3600,
				"audioFiles": []map[string]any{{"ino": "1"}},
			},
		}
		mock.mu.Unlock()
	}

	setItem("li_struct", map[string]any{
		"title":      "Structured Prog",
		"authorName": "Auth S",
		"series": []map[string]any{
			{"name": "Main", "sequence": 1.5},
			{"name": "Side", "sequence": "Prologue"},
			{"name": "Unnumbered", "sequence": nil},
		},
	})
	setItem("li_single", map[string]any{
		"title":      "Single Obj Prog",
		"authorName": "Auth O",
		"series":     map[string]any{"name": "Solo", "sequence": "2"},
	})
	setItem("li_backfill", map[string]any{
		"title":      "Backfill Prog",
		"authorName": "Auth B",
		"asin":       "B301",
		"seriesName": "Fallbacks #3, Extra #1-2",
	})
	setItem("li_edited", map[string]any{
		"title":      "Edited Prog",
		"authorName": "Auth E",
		"asin":       "B302",
		"series":     []map[string]any{{"name": "Ignored", "sequence": "1"}},
	})
	setItem("li_cleared", map[string]any{
		"title":      "Cleared Prog",
		"authorName": "Auth C",
		"asin":       "B303",
		"series":     []map[string]any{{"name": "Ignored", "sequence": "1"}},
	})
	setItem("li_no_series", map[string]any{
		"title":      "No Series Yet",
		"authorName": "Auth N",
	})

	mock.setSnapshot([]map[string]any{
		{"id": "mp_1", "libraryItemId": "li_struct", "duration": 3600, "progress": 0.5, "currentTime": 1800, "isFinished": false, "lastUpdate": 1735689600000},
		{"id": "mp_2", "libraryItemId": "li_single", "duration": 3600, "progress": 1, "currentTime": 3600, "isFinished": true, "lastUpdate": 1735689600000},
		{"id": "mp_3", "libraryItemId": "li_backfill", "duration": 3600, "progress": 0.25, "currentTime": 900, "isFinished": false, "lastUpdate": 1735689600000},
		{"id": "mp_4", "libraryItemId": "li_edited", "duration": 3600, "progress": 0.25, "currentTime": 900, "isFinished": false, "lastUpdate": 1735689600000},
		{"id": "mp_5", "libraryItemId": "li_cleared", "duration": 3600, "progress": 0.25, "currentTime": 900, "isFinished": false, "lastUpdate": 1735689600000},
		{"id": "mp_6", "libraryItemId": "li_no_series", "duration": 3600, "progress": 0.25, "currentTime": 900, "isFinished": false, "lastUpdate": 1735689600000},
	}, 0)

	var notifies atomic.Int32
	svc, err := NewService(Config{
		DB: fx.conn, Library: fx.lib, MasterKey: testMasterKey(t), AllowedURLsEnv: mock.srv.URL, Now: fx.now,
		OnWorksSynced: func() { notifies.Add(1) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SaveCredentials(ctx, fx.alice.ID, mock.srv.URL, "tok_prog_series"); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.SyncUser(ctx, fx.alice.ID); err != nil {
		t.Fatalf("initial sync: %v", err)
	}
	if n, _ := mock.resetFetches(); n != 6 || notifies.Load() != 1 {
		t.Fatalf("initial sync fetches=%d notifies=%d, want 6 and 1", n, notifies.Load())
	}

	findID := func(title string) string {
		found, _, err := fx.lib.ListWorks(ctx, fx.alice.ID, library.ListFilter{Query: title})
		if err != nil || len(found) != 1 {
			t.Fatalf("find %q: %+v (%v)", title, found, err)
		}
		return found[0].ID
	}
	assertWorkSeries(t, fx.lib, fx.alice.ID, findID("Structured Prog"), []wantSeriesRef{
		{name: "Main", pos: testFloatPtr(1.5), label: "1.5"},
		{name: "Side", label: "Prologue"},
		{name: "Unnumbered"},
	})
	assertWorkSeries(t, fx.lib, fx.alice.ID, findID("Single Obj Prog"), []wantSeriesRef{
		{name: "Solo", pos: testFloatPtr(2), label: "2"},
	})
	assertWorkSeries(t, fx.lib, fx.alice.ID, backfill.ID, []wantSeriesRef{
		{name: "Extra", label: "1-2"},
		{name: "Fallbacks", pos: testFloatPtr(3), label: "3"},
	})
	assertWorkSeries(t, fx.lib, fx.alice.ID, edited.ID, []wantSeriesRef{
		{name: "Manual Prog Series", pos: testFloatPtr(7), label: "7"},
	})
	assertWorkSeries(t, fx.lib, fx.alice.ID, cleared.ID, nil)
	noSeriesID := findID("No Series Yet")
	assertWorkSeries(t, fx.lib, fx.alice.ID, noSeriesID, nil)

	// Adding series upstream to an already-imported run does NOT trigger redundant FetchItem
	// calls or spurious OnWorksSynced wakes when progress is unchanged.
	setItem("li_no_series", map[string]any{
		"title":      "No Series Yet",
		"authorName": "Auth N",
		"series":     []map[string]any{{"name": "Later", "sequence": "1"}},
	})
	fx.advance(5 * time.Minute)
	if _, err := svc.SyncUser(ctx, fx.alice.ID); err != nil {
		t.Fatalf("repeat sync: %v", err)
	}
	if n, _ := mock.resetFetches(); n != 0 || notifies.Load() != 1 {
		t.Fatalf("repeat sync fetches=%d notifies=%d, want 0 and 1", n, notifies.Load())
	}
	assertWorkSeries(t, fx.lib, fx.alice.ID, noSeriesID, nil)
}

// startPass runs one RunOnce pass in the background. stop cancels it and waits; join waits for natural completion.
func startPass(t *testing.T, svc *Service) (stop, join func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.RunOnce(ctx)
	}()
	join = func() { <-done }
	stop = func() {
		cancel()
		join()
	}
	t.Cleanup(stop)
	return stop, join
}
