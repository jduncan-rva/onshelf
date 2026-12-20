package audiobookshelf

import (
	"context"
	"database/sql"
	"errors"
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
		DataDir:        fx.dir,
		AllowedURLsEnv: mock.srv.URL + "/abs/",
		Now:            fx.now,
		OnWorksSynced:  func() { syncedNotifications.Add(1) },
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(svc.Stop)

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
		DB: fx.conn, Library: fx.lib, DataDir: fx.dir, AllowedURLsEnv: mock.srv.URL + "/abs/", Now: fx.now,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(svc.Stop)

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
		DataDir:        fx.dir,
		AllowedURLsEnv: gate.srv.URL,
		PollInterval:   35 * time.Millisecond,
		Now:            fx.now,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(svc.Stop)

	if _, err := svc.SaveCredentials(ctx, fx.alice.ID, gate.srv.URL, "alice_bad_token"); err != nil {
		t.Fatalf("save alice: %v", err)
	}
	if _, err := svc.SaveCredentials(ctx, fx.bob.ID, gate.srv.URL, "bob_good_token"); err != nil {
		t.Fatalf("save bob: %v", err)
	}

	svc.Start()
	waitForInitialPoll(t, svc, fx.alice.ID, fx.bob.ID)

	if _, bobRead, err := fx.lib.ListWorks(ctx, fx.bob.ID, library.ListFilter{Filter: "read"}); err != nil || bobRead != 1 {
		t.Fatalf("bob read works = %d (%v)", bobRead, err)
	}
	if _, aliceRead, err := fx.lib.ListWorks(ctx, fx.alice.ID, library.ListFilter{Filter: "read"}); err != nil || aliceRead != 0 {
		t.Fatalf("alice read works = %d (%v)", aliceRead, err)
	}

	gate.blockBob.Store(true)
	select {
	case <-gate.bobEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for background poll to enter blocked request")
	}

	if _, err := svc.SyncUser(ctx, fx.bob.ID); !errors.Is(err, ErrBusy) {
		t.Fatalf("expected ErrBusy during overlapping sync, got %v", err)
	}

	assertPromptWorkerStop(t, svc, gate.releaseBob)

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

func assertPromptWorkerStop(t *testing.T, svc *Service, release chan struct{}) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		svc.Stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("svc.Stop() did not cancel in-flight worker request promptly")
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
		DataDir:        fx.dir,
		AllowedURLsEnv: mock.srv.URL + "/abs",
		Now:            fx.now,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(svc.Stop)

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
