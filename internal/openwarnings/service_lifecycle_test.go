package openwarnings

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

const gatedMirrorBaseURL = "http://mirror.internal/"

func assertClosed(t *testing.T, ch <-chan struct{}, desc string) {
	t.Helper()
	select {
	case <-ch:
	default:
		t.Fatalf("expected %s", desc)
	}
}

func assertOpen(t *testing.T, ch <-chan struct{}, desc string) {
	t.Helper()
	select {
	case <-ch:
		t.Fatalf("unexpected %s", desc)
	default:
	}
}

func recvErr(t *testing.T, ch <-chan error, desc string) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	default:
		t.Fatalf("expected %s", desc)
		return nil
	}
}

type manifestGate struct {
	started     chan struct{}
	release     chan struct{}
	canceled    chan struct{}
	startedOnce sync.Once
	releaseOnce sync.Once
	cancelOnce  sync.Once
}

func newManifestGate(t *testing.T) *manifestGate {
	t.Helper()
	g := &manifestGate{
		started:  make(chan struct{}),
		release:  make(chan struct{}),
		canceled: make(chan struct{}),
	}
	t.Cleanup(g.Release)
	return g
}

func (g *manifestGate) Release() {
	g.releaseOnce.Do(func() { close(g.release) })
}

func (g *manifestGate) wait(ctx context.Context) bool {
	g.startedOnce.Do(func() { close(g.started) })
	select {
	case <-g.release:
		return true
	case <-ctx.Done():
		g.cancelOnce.Do(func() { close(g.canceled) })
		return false
	}
}

type gatedMirror struct {
	*mirror
	requests atomic.Int64
	mu       sync.Mutex
	gate     *manifestGate
}

func newGatedMirror(rel *release) *gatedMirror {
	return &gatedMirror{mirror: &mirror{rel: rel, hits: map[string]int{}}}
}

func (gm *gatedMirror) setGate(g *manifestGate) {
	gm.mu.Lock()
	gm.gate = g
	gm.mu.Unlock()
}

func (gm *gatedMirror) RoundTrip(r *http.Request) (*http.Response, error) {
	gm.requests.Add(1)
	if strings.TrimPrefix(r.URL.Path, "/") == artifactManifest {
		gm.mu.Lock()
		g := gm.gate
		gm.mu.Unlock()
		if g != nil && !g.wait(r.Context()) {
			return nil, r.Context().Err()
		}
	}
	rec := httptest.NewRecorder()
	gm.mirror.ServeHTTP(rec, r)
	resp := rec.Result()
	resp.Request = r
	return resp, nil
}

type lifecycleStore struct {
	StateStore
	mu            sync.Mutex
	overrideCheck *int64
	loadNotify    chan struct{}
	recordEntered chan struct{}
	recordRelease chan struct{}
}

func (s *lifecycleStore) setLoadNotify(ch chan struct{}) {
	s.mu.Lock()
	s.loadNotify = ch
	s.mu.Unlock()
}

func (s *lifecycleStore) seedLastCheckedAt(ts time.Time) {
	ms := ts.UnixMilli()
	s.mu.Lock()
	s.overrideCheck = &ms
	s.mu.Unlock()
}

func (s *lifecycleStore) clearLastCheckedOverride() {
	s.mu.Lock()
	s.overrideCheck = nil
	s.mu.Unlock()
}

func (s *lifecycleStore) holdRecordChecked(t *testing.T) (entered <-chan struct{}, release func()) {
	t.Helper()
	ent := make(chan struct{}, 1)
	rel := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(rel) }) }
	t.Cleanup(release)

	s.mu.Lock()
	s.recordEntered = ent
	s.recordRelease = rel
	s.mu.Unlock()
	return ent, release
}

func (s *lifecycleStore) Load(ctx context.Context) (State, error) {
	st, err := s.StateStore.Load(ctx)
	if err != nil {
		return State{}, err
	}
	s.mu.Lock()
	if s.overrideCheck != nil {
		st.LastCheckedAt = *s.overrideCheck
	}
	notify := s.loadNotify
	s.mu.Unlock()
	if notify != nil {
		select {
		case notify <- struct{}{}:
		default:
		}
	}
	return st, nil
}

func (s *lifecycleStore) RecordChecked(ctx context.Context, lastError string) error {
	s.mu.Lock()
	entered, release := s.recordEntered, s.recordRelease
	s.mu.Unlock()
	if entered != nil {
		select {
		case entered <- struct{}{}:
		default:
		}
	}
	if release != nil {
		<-release
	}
	if err := s.StateStore.RecordChecked(ctx, lastError); err != nil {
		return err
	}
	s.clearLastCheckedOverride()
	return nil
}

func (s *lifecycleStore) RecordInstalled(ctx context.Context, m *Manifest, dir string) error {
	if err := s.StateStore.RecordInstalled(ctx, m, dir); err != nil {
		return err
	}
	s.clearLastCheckedOverride()
	return nil
}

func newLifecycleService(t *testing.T, f *fixture, store StateStore, cfg Config) *Service {
	t.Helper()
	cfg.StateStore = store
	cfg.DataDir = f.dataDir
	s, err := NewService(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestServiceLifecycle(t *testing.T) {
	t.Parallel()
	t.Run("paused worker wakes and installs on enable", testPausedWorkerWakesOnEnable)
	t.Run("cadence distinguishes retry and healthy intervals", testCadenceRetryAndHealthy)
	t.Run("canceled SyncNow waiter does not abort shared sync", testCanceledSyncNowWaiterLocal)
	t.Run("stop cancels and joins in-flight sync", testStopCancelsAndJoinsSync)
	t.Run("close cancels and joins in-flight sync", testCloseCancelsAndJoinsSync)
	t.Run("WithReadDB rejects canceled context on installed dataset", testWithReadDBCanceledContext)
}

func testPausedWorkerWakesOnEnable(t *testing.T) {
	t.Parallel()
	synctest.Test(t, runPausedWorkerWakesOnEnable)
}

func runPausedWorkerWakesOnEnable(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	store := &lifecycleStore{StateStore: f.state}
	gm := newGatedMirror(newRelease(t, "1.0.0"))
	s := newLifecycleService(t, f, store, Config{
		BaseURL:    gatedMirrorBaseURL,
		HTTPClient: &http.Client{Transport: gm},
	})

	if err := s.SetEnabled(ctx, false); err != nil {
		t.Fatal(err)
	}
	loadCh := make(chan struct{}, 1)
	store.setLoadNotify(loadCh)
	s.Start()
	synctest.Wait()
	assertClosed(t, loadCh, "initial paused worker load")
	store.setLoadNotify(nil)

	if gm.requests.Load() != 0 || status(t, s).Installed {
		t.Fatalf("paused worker made requests (%d) or installed", gm.requests.Load())
	}

	gate := newManifestGate(t)
	gm.setGate(gate)
	if err := s.SetEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	synctest.Wait()
	assertClosed(t, gate.started, "worker manifest request after SetEnabled(true)")

	if !status(t, s).Syncing {
		t.Fatal("expected Syncing=true while worker sync is in flight")
	}
	gate.Release()
	synctest.Wait()

	st := status(t, s)
	if !st.Enabled || !st.Installed || st.Version != "1.0.0" || st.Syncing || st.LastError != "" {
		t.Fatalf("unexpected status after enable wake: %+v", st)
	}
	if activeMetaVersion(t, s) != "1.0.0" || gm.count(artifactManifest) != 1 {
		t.Fatalf("dataset not active or unexpected hits: %v", gm.hits)
	}
	s.Start()
	s.Stop()
}

func testCadenceRetryAndHealthy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	store := &lifecycleStore{StateStore: f.state}
	m, srv := newMirror(t, newRelease(t, "1.0.0"))
	s := newLifecycleService(t, f, store, Config{BaseURL: srv.URL})

	if err := f.state.RecordChecked(ctx, "previous mirror error"); err != nil {
		t.Fatal(err)
	}
	store.seedLastCheckedAt(time.Now().Add(-23 * time.Hour))
	s.maybeSync()
	if m.total() != 0 || status(t, s).Installed {
		t.Fatalf("24h error retry cadence fired early at 23h: hits=%v", m.hits)
	}

	store.seedLastCheckedAt(time.Now().Add(-25 * time.Hour))
	s.maybeSync()
	if m.count(artifactManifest) != 1 {
		t.Fatalf("24h error retry cadence did not fire at 25h: hits=%v", m.hits)
	}
	st := status(t, s)
	if !st.Installed || st.Version != "1.0.0" || st.LastError != "" || activeMetaVersion(t, s) != "1.0.0" {
		t.Fatalf("error retry did not install cleanly: %+v", st)
	}

	m.publish(newRelease(t, "2.0.0"))
	store.seedLastCheckedAt(time.Now().Add(-(6*24*time.Hour + 23*time.Hour)))
	s.maybeSync()
	if m.count(artifactManifest) != 1 || status(t, s).Version != "1.0.0" {
		t.Fatalf("7d healthy cadence fired early at 6d23h: hits=%v version=%s", m.hits, status(t, s).Version)
	}

	store.seedLastCheckedAt(time.Now().Add(-(7*24*time.Hour + time.Hour)))
	s.maybeSync()
	if m.count(artifactManifest) != 2 {
		t.Fatalf("7d healthy cadence did not fire at 7d1h: hits=%v", m.hits)
	}
	st = status(t, s)
	if !st.Installed || st.Version != "2.0.0" || st.LastError != "" || activeMetaVersion(t, s) != "2.0.0" {
		t.Fatalf("healthy cadence did not upgrade cleanly: %+v", st)
	}

	s.maybeSync()
	if m.count(artifactManifest) != 2 {
		t.Fatalf("fresh post-upgrade check repeated: hits=%v", m.hits)
	}
}

func testCanceledSyncNowWaiterLocal(t *testing.T) {
	t.Parallel()
	synctest.Test(t, runCanceledSyncNowWaiterLocal)
}

func runCanceledSyncNowWaiterLocal(t *testing.T) {
	f := newFixture(t)
	gm := newGatedMirror(newRelease(t, "1.0.0"))
	s := f.service(t, Config{
		BaseURL:    gatedMirrorBaseURL,
		HTTPClient: &http.Client{Transport: gm},
	})
	gate := newManifestGate(t)
	gm.setGate(gate)

	waiterCtx, cancelWaiter := context.WithCancel(context.Background())
	t.Cleanup(cancelWaiter)
	waiterErr := make(chan error, 1)
	go func() {
		waiterErr <- s.SyncNow(waiterCtx)
	}()

	synctest.Wait()
	assertClosed(t, gate.started, "in-flight manifest request")
	peerErr := make(chan error, 1)
	go func() {
		peerErr <- s.SyncNow(context.Background())
	}()
	synctest.Wait()
	if !status(t, s).Syncing {
		t.Fatal("expected Syncing=true while shared sync is gated")
	}

	cancelWaiter()
	synctest.Wait()
	err := recvErr(t, waiterErr, "canceled SyncNow waiter result")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled waiter err = %v, want context.Canceled", err)
	}
	select {
	case err := <-peerErr:
		t.Fatalf("shared sync finished before gate release (err=%v)", err)
	default:
	}
	assertOpen(t, gate.canceled, "outbound manifest cancellation from local waiter")
	if !status(t, s).Syncing {
		t.Fatal("shared sync stopped after local waiter canceled")
	}

	gate.Release()
	synctest.Wait()
	if err := recvErr(t, peerErr, "shared sync completion"); err != nil {
		t.Fatalf("shared sync failed: %v", err)
	}
	st := status(t, s)
	if !st.Installed || st.Version != "1.0.0" || st.Syncing || st.LastError != "" || gm.count(artifactManifest) != 1 {
		t.Fatalf("shared sync did not install cleanly: status=%+v hits=%v", st, gm.hits)
	}
	if activeMetaVersion(t, s) != "1.0.0" {
		t.Fatal("installed dataset not active after shared sync")
	}
}

func assertShutdownCancelsAndJoins(t *testing.T, s *Service, store *lifecycleStore, gm *gatedMirror, shutdown func() error) {
	t.Helper()
	gate := newManifestGate(t)
	gm.setGate(gate)
	recordEntered, releaseRecord := store.holdRecordChecked(t)

	syncErrCh := make(chan error, 1)
	go func() {
		syncErrCh <- s.SyncNow(context.Background())
	}()
	synctest.Wait()
	assertClosed(t, gate.started, "in-flight sync before shutdown")

	shutdownErrCh := make(chan error, 1)
	go func() {
		shutdownErrCh <- shutdown()
	}()
	synctest.Wait()

	assertClosed(t, gate.canceled, "cancellation of in-flight manifest request")
	assertClosed(t, recordEntered, "in-flight sync entering RecordChecked")
	select {
	case err := <-shutdownErrCh:
		t.Fatalf("shutdown returned before in-flight sync exited (err=%v)", err)
	default:
	}

	releaseRecord()
	synctest.Wait()
	if err := recvErr(t, shutdownErrCh, "shutdown completion"); err != nil {
		t.Fatalf("shutdown returned error: %v", err)
	}
	if syncErr := recvErr(t, syncErrCh, "canceled in-flight SyncNow"); !errors.Is(syncErr, ErrSyncFailed) {
		t.Fatalf("in-flight SyncNow err = %v, want ErrSyncFailed", syncErr)
	}

	st := status(t, s)
	if st.Syncing || st.LastError == "" {
		t.Fatalf("post-shutdown status = %+v, want Syncing=false and recorded error", st)
	}

	gm.setGate(nil)
	hitsBefore := gm.requests.Load()
	if err := s.SyncNow(context.Background()); !errors.Is(err, errClosed) {
		t.Fatalf("SyncNow after shutdown err = %v, want errClosed", err)
	}
	if got := gm.requests.Load(); got != hitsBefore {
		t.Fatalf("SyncNow after shutdown made outbound traffic: requests went from %d to %d", hitsBefore, got)
	}
}

func testStopCancelsAndJoinsSync(t *testing.T) {
	t.Parallel()
	synctest.Test(t, runStopCancelsAndJoinsSync)
}

func runStopCancelsAndJoinsSync(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	store := &lifecycleStore{StateStore: f.state}
	gm := newGatedMirror(newRelease(t, "1.0.0"))
	s := newLifecycleService(t, f, store, Config{
		BaseURL:    gatedMirrorBaseURL,
		HTTPClient: &http.Client{Transport: gm},
	})

	if err := s.SetEnabled(ctx, false); err != nil {
		t.Fatal(err)
	}
	loadCh := make(chan struct{}, 1)
	store.setLoadNotify(loadCh)
	s.Start()
	synctest.Wait()
	assertClosed(t, loadCh, "worker startup before Stop")
	store.setLoadNotify(nil)

	assertShutdownCancelsAndJoins(t, s, store, gm, func() error {
		s.Stop()
		return nil
	})
	s.Stop()
}

func testCloseCancelsAndJoinsSync(t *testing.T) {
	t.Parallel()
	synctest.Test(t, runCloseCancelsAndJoinsSync)
}

func runCloseCancelsAndJoinsSync(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	store := &lifecycleStore{StateStore: f.state}
	gm := newGatedMirror(newRelease(t, "1.0.0"))
	s := newLifecycleService(t, f, store, Config{
		BaseURL:    gatedMirrorBaseURL,
		HTTPClient: &http.Client{Transport: gm},
	})

	if err := s.SyncNow(ctx); err != nil {
		t.Fatal(err)
	}
	if activeMetaVersion(t, s) != "1.0.0" {
		t.Fatal("initial v1.0.0 dataset not active")
	}

	loadCh := make(chan struct{}, 1)
	store.setLoadNotify(loadCh)
	s.Start()
	synctest.Wait()
	assertClosed(t, loadCh, "worker startup before Close")
	store.setLoadNotify(nil)

	gm.publish(newRelease(t, "2.0.0"))
	assertShutdownCancelsAndJoins(t, s, store, gm, s.Close)

	if err := s.WithReadDB(ctx, func(*sql.DB) error { return nil }); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("WithReadDB after Close err = %v, want ErrNotInstalled", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("second Close err = %v", err)
	}
}

func testWithReadDBCanceledContext(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, srv := newMirror(t, newRelease(t, "1.0.0"))
	s := f.service(t, Config{BaseURL: srv.URL})

	if err := s.SyncNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !status(t, s).Installed {
		t.Fatal("expected dataset to be installed")
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	err := s.WithReadDB(canceled, func(*sql.DB) error {
		called = true
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("WithReadDB canceled err = %v, want context.Canceled", err)
	}
	if called {
		t.Fatal("WithReadDB invoked callback on canceled context")
	}
	if activeMetaVersion(t, s) != "1.0.0" {
		t.Fatal("installed dataset not readable after canceled WithReadDB")
	}
}
