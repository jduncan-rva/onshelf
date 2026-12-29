package tenant

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/jduncan-rva/onshelf/internal/db"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type passFunc = func(ctx context.Context, id string, lease *Lease) error

func startTestCoordinator(t *testing.T, p *Pool, workers int, families []string, pass passFunc, log io.Writer) *Coordinator {
	t.Helper()
	c, err := StartCoordinator(context.Background(), CoordinatorConfig{
		Pool:     p,
		Registry: &fakeRegistry{statuses: map[string]string{familyA: db.FamilyActive, familyB: db.FamilyActive, familyC: db.FamilyActive, familyD: db.FamilyActive}},
		Families: func(context.Context) ([]string, error) { return families, nil },
		Pass:     pass,
		Workers:  workers,
		Interval: time.Hour,
		Logger:   slog.New(slog.NewTextHandler(log, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Stop)
	return c
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(time.Minute) // opening family DBs is slow under -race
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestCoordinatorCoalescesWakes(t *testing.T) {
	t.Parallel()
	p := newTestPool(t, t.TempDir(), 4)
	var mu sync.Mutex
	counts := map[string]int{}
	started := make(chan string, 10)
	unblock := make(chan struct{})
	c := startTestCoordinator(t, p, 1, nil, func(ctx context.Context, id string, _ *Lease) error {
		mu.Lock()
		counts[id]++
		mu.Unlock()
		started <- id
		<-unblock
		return nil
	}, io.Discard)

	c.Wake(familyA)
	if got := <-started; got != familyA {
		t.Fatalf("first pass = %q", got)
	}
	// familyA is running: bursts collapse into one pending pass. The single worker
	// is busy, so familyB stays queued and its burst collapses into one pass.
	for range 20 {
		c.Wake(familyA)
		c.Wake(familyB)
	}
	close(unblock)
	got := []string{<-started, <-started}
	c.Stop()

	if got[0] != familyB || got[1] != familyA {
		t.Errorf("pass order after burst = %v; want [%s %s]", got, familyB, familyA)
	}
	if counts[familyA] != 2 || counts[familyB] != 1 {
		t.Errorf("pass counts = %v; want %s:2 %s:1", counts, familyA, familyB)
	}
}

func TestCoordinatorBoundsSweepConcurrency(t *testing.T) {
	t.Parallel()
	p := newTestPool(t, t.TempDir(), 4)
	families := []string{familyA, familyB, familyC, familyD}
	var active, peak, done atomic.Int32
	unblock := make(chan struct{})
	startTestCoordinator(t, p, 2, families, func(ctx context.Context, id string, lease *Lease) error {
		n := active.Add(1)
		for {
			old := peak.Load()
			if n <= old || peak.CompareAndSwap(old, n) {
				break
			}
		}
		<-unblock
		active.Add(-1)
		done.Add(1)
		return lease.DB.PingContext(ctx)
	}, io.Discard)

	waitFor(t, "two concurrent passes", func() bool { return active.Load() == 2 })
	time.Sleep(20 * time.Millisecond) // give a third worker a chance to appear
	close(unblock)
	waitFor(t, "all sweep passes", func() bool { return done.Load() == int32(len(families)) })
	if got := peak.Load(); got != 2 {
		t.Errorf("peak concurrency = %d; want 2", got)
	}
}

func TestCoordinatorReleasesLeaseOnError(t *testing.T) {
	t.Parallel()
	p, err := NewPool(t.TempDir(), 1)
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	var logMu sync.Mutex
	done := make(chan string, 2)
	c := startTestCoordinator(t, p, 1, nil, func(ctx context.Context, id string, lease *Lease) error {
		defer func() { done <- id }()
		if err := lease.DB.PingContext(ctx); err != nil {
			return err
		}
		return errors.New("secret reading note")
	}, writerFunc(func(b []byte) (int, error) {
		logMu.Lock()
		defer logMu.Unlock()
		return log.Write(b)
	}))

	// Capacity 1: the second family can only open if the first was released.
	c.Wake(familyA)
	<-done
	waitFor(t, "a released", func() bool { return idle(p) == 1 })
	c.Wake(familyB)
	<-done
	c.Stop()
	if err := p.Close(); err != nil {
		t.Fatalf("Pool.Close after failed passes = %v", err)
	}
	logMu.Lock()
	defer logMu.Unlock()
	out := log.String()
	if !strings.Contains(out, "family="+familyA) || !strings.Contains(out, "family="+familyB) {
		t.Errorf("log missing family IDs: %s", out)
	}
	if strings.Contains(out, "secret") || strings.Contains(out, "acquire") {
		t.Errorf("log leaked error text or acquire failure: %s", out)
	}
}

func TestCoordinatorStopCancelsInFlightPass(t *testing.T) {
	t.Parallel()
	p, err := NewPool(t.TempDir(), 2)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	var passes atomic.Int32
	c := startTestCoordinator(t, p, 1, nil, func(ctx context.Context, id string, _ *Lease) error {
		passes.Add(1)
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}, io.Discard)

	c.Wake(familyA)
	<-started
	c.Wake(familyA) // pending rerun must be dropped on shutdown
	c.Stop()
	c.Wake(familyA) // no-op after Stop
	c.Stop()
	if err := p.Close(); err != nil {
		t.Fatalf("Pool.Close after Stop = %v", err)
	}
	if got := passes.Load(); got != 1 {
		t.Errorf("passes = %d; want 1", got)
	}
}

func TestCoordinatorParentCancelStopsWorkers(t *testing.T) {
	t.Parallel()
	p := newTestPool(t, t.TempDir(), 1)
	ctx, cancel := context.WithCancel(context.Background())
	c, err := StartCoordinator(ctx, CoordinatorConfig{
		Pool:     p,
		Registry: &fakeRegistry{statuses: map[string]string{familyA: db.FamilyActive, familyB: db.FamilyActive, familyC: db.FamilyActive, familyD: db.FamilyActive}},
		Families: func(ctx context.Context) ([]string, error) { return nil, ctx.Err() },
		Pass:     func(context.Context, string, *Lease) error { return nil },
		Workers:  3,
		Interval: time.Hour,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	stopped := make(chan struct{})
	go func() { c.wg.Wait(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(time.Minute):
		t.Fatal("workers did not exit after parent context cancellation")
	}
}

func TestCoordinatorOverlappingWakes(t *testing.T) {
	t.Parallel()
	p := newTestPool(t, t.TempDir(), 4)
	families := []string{familyA, familyB, familyC}
	var mu sync.Mutex
	active := map[string]int{}
	var overlaps, passes atomic.Int32
	c := startTestCoordinator(t, p, 3, families, func(ctx context.Context, id string, _ *Lease) error {
		mu.Lock()
		active[id]++
		if active[id] > 1 {
			overlaps.Add(1)
		}
		mu.Unlock()
		time.Sleep(time.Millisecond)
		mu.Lock()
		active[id]--
		mu.Unlock()
		passes.Add(1)
		return nil
	}, io.Discard)

	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			for j := range 50 {
				c.Wake(families[(i+j)%len(families)])
			}
		})
	}
	wg.Wait()
	waitFor(t, "queue drained", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.state) == 0
	})
	c.Stop()
	if overlaps.Load() != 0 {
		t.Errorf("%d overlapping passes for one family", overlaps.Load())
	}
	if passes.Load() < int32(len(families)) {
		t.Errorf("passes = %d; want at least %d", passes.Load(), len(families))
	}
}

// Not parallel: counts process goroutines, so it runs before parallel tests.
func TestCoordinatorStopLeaksNoGoroutines(t *testing.T) {
	p, err := NewPool(t.TempDir(), 2)
	if err != nil {
		t.Fatal(err)
	}
	before := runtime.NumGoroutine()
	c := startTestCoordinator(t, p, 4, []string{familyA, familyB}, func(ctx context.Context, id string, _ *Lease) error {
		<-ctx.Done()
		return ctx.Err()
	}, io.Discard)
	c.Stop()
	if err := p.Close(); err != nil { // also closes DB handle goroutines
		t.Fatal(err)
	}
	waitFor(t, fmt.Sprintf("goroutines back to %d", before), func() bool {
		return runtime.NumGoroutine() <= before
	})
}

func TestStartCoordinatorRejectsIncompleteConfig(t *testing.T) {
	t.Parallel()
	if _, err := StartCoordinator(context.Background(), CoordinatorConfig{}); err == nil {
		t.Fatal("StartCoordinator accepted an empty config")
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

func idle(p *Pool) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.idle.Len()
}

func TestCoordinatorAdmissionOnEveryPass(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := newTestPool(t, dir, 4)
	reg := &fakeRegistry{statuses: map[string]string{familyA: db.FamilyActive, familyB: db.FamilyActive, familyC: db.FamilySuspended, familyD: db.FamilyDeleting}}
	started := make(chan string, 10)
	unblock := make(chan struct{})
	var log bytes.Buffer
	c, err := StartCoordinator(context.Background(), CoordinatorConfig{
		Pool: p, Registry: reg, Families: func(context.Context) ([]string, error) { return []string{familyA, familyB}, nil },
		Pass: func(_ context.Context, id string, _ *Lease) error {
			started <- id
			if id == familyA {
				<-unblock
			}
			return nil
		},
		Workers: 1, Interval: time.Hour, Logger: slog.New(slog.NewTextHandler(&log, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Stop)
	if id := <-started; id != familyA {
		t.Fatalf("first pass = %s", id)
	}
	// A remains leased; B was listed active but becomes suspended before admission.
	reg.set(familyA, db.FamilySuspended)
	reg.set(familyB, db.FamilySuspended)
	c.Wake(familyC)
	c.Wake(familyD)
	missing := "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	c.Wake(missing)
	close(unblock)
	waitFor(t, "skipped queue to drain", func() bool { c.mu.Lock(); defer c.mu.Unlock(); return len(c.state) == 0 })
	for _, id := range []string{familyB, familyC, familyD, missing} {
		if _, err := os.Stat(filepath.Join(dir, "families", id)); !os.IsNotExist(err) {
			t.Errorf("storage for %s: %v", id, err)
		}
	}
	select {
	case id := <-started:
		t.Fatalf("inactive pass ran: %s", id)
	default:
	}
	reg.set(familyB, db.FamilyActive)
	c.Wake(familyB)
	if id := <-started; id != familyB {
		t.Fatalf("reactivated pass = %s", id)
	}
	c.Stop()
	if log.Len() != 0 {
		t.Errorf("routine admission skips logged: %s", log.String())
	}
}

func TestCoordinatorSweepRecoversAfterListError(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := newTestPool(t, dir, 1)
	reg := &fakeRegistry{statuses: map[string]string{familyA: db.FamilyActive, familyB: db.FamilyActive}}

	var calls atomic.Int32
	secondSweep := make(chan struct{})
	releaseSecond := make(chan struct{})
	type passResult struct {
		id  string
		err error
	}
	passed := make(chan passResult, 4)

	var log bytes.Buffer
	var logMu sync.Mutex
	logger := slog.New(slog.NewTextHandler(writerFunc(func(b []byte) (int, error) {
		logMu.Lock()
		defer logMu.Unlock()
		return log.Write(b)
	}), nil))

	var seenMu sync.Mutex
	seen := map[string]int{}

	listErr := errors.New("secret transient list failure")
	c, err := StartCoordinator(context.Background(), CoordinatorConfig{
		Pool:     p,
		Registry: reg,
		Families: func(ctx context.Context) ([]string, error) {
			switch calls.Add(1) {
			case 1:
				// Return an admitted family alongside the error so ignoring err is detectable.
				return []string{familyA}, listErr
			case 2:
				close(secondSweep)
				select {
				case <-releaseSecond:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return []string{familyB}, nil
		},
		Pass: func(ctx context.Context, id string, lease *Lease) error {
			seenMu.Lock()
			seen[id]++
			seenMu.Unlock()
			var pingErr error
			if lease == nil || lease.DB == nil {
				pingErr = errors.New("nil lease DB")
			} else {
				pingErr = lease.DB.PingContext(ctx)
			}
			select {
			case passed <- passResult{id: id, err: pingErr}:
			case <-ctx.Done():
			}
			return pingErr
		},
		Workers:  1,
		Interval: 10 * time.Millisecond,
		Logger:   logger,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Stop)

	select {
	case <-secondSweep:
	case <-time.After(time.Minute):
		t.Fatal("timed out waiting for second sweep tick after list error")
	}

	c.mu.Lock()
	queuedCount, stateCount := len(c.queue), len(c.state)
	c.mu.Unlock()
	if queuedCount != 0 || stateCount != 0 {
		t.Fatalf("errored listing left scheduled work: queue=%d state=%d", queuedCount, stateCount)
	}
	select {
	case got := <-passed:
		t.Fatalf("errored listing ran pass for %s (err=%v)", got.id, got.err)
	default:
	}

	close(releaseSecond)

	var got passResult
	select {
	case got = <-passed:
	case <-time.After(time.Minute):
		t.Fatal("timed out waiting for pass after listing recovered")
	}
	c.Stop()

	assertSweepRecoveryResults(t, dir, got.id, got.err, seen, &seenMu, &log, &logMu)
}

func assertSweepRecoveryResults(t *testing.T, dir, gotID string, gotErr error, seen map[string]int, seenMu *sync.Mutex, log *bytes.Buffer, logMu *sync.Mutex) {
	t.Helper()
	if gotID != familyB {
		t.Errorf("first recovered pass family = %q; want %q", gotID, familyB)
	}
	if gotErr != nil {
		t.Errorf("recovered pass lease ping failed: %v", gotErr)
	}
	seenMu.Lock()
	familyARuns := seen[familyA]
	familyBRuns := seen[familyB]
	seenMu.Unlock()
	if familyARuns != 0 {
		t.Errorf("errored family %s ran %d times; want 0", familyA, familyARuns)
	}
	if familyBRuns < 1 {
		t.Errorf("recovered family %s ran %d times; want >= 1", familyB, familyBRuns)
	}
	if _, err := os.Stat(filepath.Join(dir, "families", familyA)); !os.IsNotExist(err) {
		t.Errorf("storage created for errored family %s: %v", familyA, err)
	}
	logMu.Lock()
	out := log.String()
	logMu.Unlock()
	if !strings.Contains(out, "level=ERROR") {
		t.Errorf("expected error log for failed family listing, got: %q", out)
	}
	if strings.Contains(out, "secret") {
		t.Errorf("log leaked list error text: %q", out)
	}
}
