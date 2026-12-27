package tenant

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/db"
)

const (
	familyA = "0000000000000000000000000000000a"
	familyB = "0000000000000000000000000000000b"
	familyC = "0000000000000000000000000000000c"
	familyD = "0000000000000000000000000000000d"
)

func newTestPool(t *testing.T, dir string, capacity int) *Pool {
	t.Helper()
	p, err := NewPool(dir, capacity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	return p
}

func acquire(t *testing.T, p *Pool, id string) *Lease {
	t.Helper()
	l, err := p.Acquire(id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { release(t, l) })
	return l
}

func release(t *testing.T, l *Lease) {
	t.Helper()
	if err := l.Release(); err != nil {
		t.Error(err)
	}
}

func symlink(t *testing.T, target, path string) {
	t.Helper()
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

func TestPoolValidFamilyID(t *testing.T) {
	t.Parallel()
	for range 8 {
		id := db.NewID()
		if !ValidFamilyID(id) {
			t.Errorf("ValidFamilyID(db.NewID()=%q) = false; want true", id)
		}
	}
	if !ValidFamilyID("0123456789abcdef0123456789abcdef") {
		t.Error("ValidFamilyID rejected canonical 32-hex ID")
	}
}

func TestPoolRejectsInvalidIDs(t *testing.T) {
	t.Parallel()
	p := newTestPool(t, t.TempDir(), 1)
	invalid := []string{
		"",
		".",
		"..",
		"../other",
		"/tmp",
		"a/b",
		`a\b`,
		"a%2fb",
		"å",
		"family",
		"0000000000000000000000000000000",   // 31 hex chars
		"000000000000000000000000000000000", // 33 hex chars
		"0000000000000000000000000000000A",  // uppercase hex
		"0000000000000000000000000000000g",  // non-hex letter
		"000000000000000000000000000000-0",  // hyphen
		"000000000000000000000000000000_0",  // underscore
		"000000000000000000000000000000 0",  // space
	}
	for _, id := range invalid {
		if ValidFamilyID(id) {
			t.Errorf("ValidFamilyID(%q) = true; want false", id)
		}
		if _, err := p.Acquire(id); !errors.Is(err, ErrInvalidFamily) {
			t.Errorf("Acquire(%q) = %v; want ErrInvalidFamily", id, err)
		}
		if err := p.Evict(id); !errors.Is(err, ErrInvalidFamily) {
			t.Errorf("Evict(%q) = %v; want ErrInvalidFamily", id, err)
		}
		if err := p.Drop(id); !errors.Is(err, ErrInvalidFamily) {
			t.Errorf("Drop(%q) = %v; want ErrInvalidFamily", id, err)
		}
	}
}

func TestPoolRejectsSymlinkEscapes(t *testing.T) {
	t.Parallel()
	targets := []string{
		"families",
		"families/" + familyA,
		"families/" + familyA + "/covers",
		"families/" + familyA + "/onshelf.db",
		"families/" + familyA + "/onshelf.db-wal",
	}
	for _, target := range targets {
		t.Run("acquire/"+target, func(t *testing.T) {
			dir, outside := t.TempDir(), t.TempDir()
			path := filepath.Join(dir, target)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			symlink(t, outside, path)
			if target == "families" {
				if p, err := NewPool(dir, 1); err == nil {
					t.Cleanup(func() { _ = p.Close() })
					t.Fatal("accepted a symlink at families root")
				}
			} else {
				p := newTestPool(t, dir, 1)
				if l, err := p.Acquire(familyA); err == nil {
					release(t, l)
					t.Fatal("accepted a symlink at", target)
				}
			}
			entries, err := os.ReadDir(outside)
			if err != nil || len(entries) != 0 {
				t.Fatalf("outside directory changed: %v, %v", entries, err)
			}
		})
		t.Run("drop/"+target, func(t *testing.T) {
			dir, outside := t.TempDir(), t.TempDir()
			sentinel := filepath.Join(outside, "keep.txt")
			if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
			p := newTestPool(t, dir, 1)
			path := filepath.Join(dir, target)
			if target == "families" {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			} else if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			symlink(t, outside, path)
			if err := p.Drop(familyA); err == nil {
				t.Fatalf("Drop accepted a symlink at %s", target)
			}
			if _, err := os.Stat(sentinel); err != nil {
				t.Fatalf("outside sentinel affected: %v", err)
			}
		})
	}
}

func TestPoolEvictsLeastRecentlyUsedIdleHandle(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := newTestPool(t, dir, 3)
	active := acquire(t, p, familyA)
	first := acquire(t, p, familyB)
	second := acquire(t, p, familyC)
	if _, err := p.Acquire(familyD); !errors.Is(err, ErrFull) {
		t.Fatalf("Acquire at capacity: got %v, want ErrFull", err)
	}
	release(t, first)
	release(t, second)
	firstAgain := acquire(t, p, familyB)
	if firstAgain.DB != first.DB {
		t.Fatal("did not reuse cached handle")
	}
	release(t, firstAgain)

	third := acquire(t, p, familyD)
	if err := second.DB.Ping(); err == nil {
		t.Error("least recently used idle database is still open")
	}
	for _, l := range []*Lease{active, first, third} {
		if err := l.DB.Ping(); err != nil {
			t.Error(err)
		}
	}
	want := filepath.Join(dir, "families", familyD)
	info, err := os.Stat(third.CoversDir)
	if third.CoversDir != filepath.Join(want, "covers") || err != nil || !info.IsDir() {
		t.Fatalf("covers directory = %q: %v", third.CoversDir, err)
	}
	if _, err := os.Stat(filepath.Join(want, "onshelf.db")); err != nil {
		t.Fatal(err)
	}
}

func TestPoolEvictClosesHandleAndPreservesStorage(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := newTestPool(t, dir, 2)

	// Evicting an uncached valid family is a no-op and creates no directory.
	if err := p.Evict(familyA); err != nil {
		t.Fatalf("Evict(uncached) = %v; want nil", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "families", familyA)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Evict created directory for uncached family: %v", err)
	}

	first := acquire(t, p, familyA)
	coverMarker := filepath.Join(first.CoversDir, "cover.jpg")
	if err := os.WriteFile(coverMarker, []byte("img"), 0o600); err != nil {
		t.Fatal(err)
	}
	second := acquire(t, p, familyB)

	// Active leases prevent eviction.
	if err := p.Evict(familyA); !errors.Is(err, ErrOutstanding) {
		t.Fatalf("Evict(active) = %v; want ErrOutstanding", err)
	}
	if err := first.DB.Ping(); err != nil {
		t.Fatalf("active lease unusable after rejected Evict: %v", err)
	}

	release(t, first)
	release(t, second)

	// Evict familyA: closes its handle while preserving storage and other handles.
	if err := p.Evict(familyA); err != nil {
		t.Fatalf("Evict(idle) = %v; want nil", err)
	}
	if err := first.DB.Ping(); err == nil {
		t.Error("evicted handle is still open")
	}
	if err := second.DB.Ping(); err != nil {
		t.Errorf("unrelated idle handle affected by Evict: %v", err)
	}
	if _, err := os.Stat(coverMarker); err != nil {
		t.Fatalf("Evict removed on-disk cover file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "families", familyA, "onshelf.db")); err != nil {
		t.Fatalf("Evict removed on-disk database: %v", err)
	}

	// Reacquiring opens a fresh handle against the preserved storage.
	reopened := acquire(t, p, familyA)
	if reopened.DB == first.DB {
		t.Error("reacquired family reused closed handle")
	}
	if err := reopened.DB.Ping(); err != nil {
		t.Fatalf("reopened handle failed ping: %v", err)
	}
}

func TestPoolDropRemovesOnlySelectedFamily(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := newTestPool(t, dir, 2)

	other := acquire(t, p, familyA)
	otherCover := filepath.Join(other.CoversDir, "other.jpg")
	if err := os.WriteFile(otherCover, []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}

	staging := acquire(t, p, familyB)
	stagingCover := filepath.Join(staging.CoversDir, "staging.jpg")
	if err := os.WriteFile(stagingCover, []byte("staging"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Active lease prevents drop and keeps storage intact.
	if err := p.Drop(familyB); !errors.Is(err, ErrOutstanding) {
		t.Fatalf("Drop(active) = %v; want ErrOutstanding", err)
	}
	if err := staging.DB.Ping(); err != nil {
		t.Fatalf("active lease unusable after rejected Drop: %v", err)
	}
	if _, err := os.Stat(stagingCover); err != nil {
		t.Fatalf("rejected Drop removed storage: %v", err)
	}

	// Bootstrapping caller releases then drops its unpublished family.
	release(t, staging)
	if err := p.Drop(familyB); err != nil {
		t.Fatalf("Drop(idle) = %v; want nil", err)
	}
	if err := staging.DB.Ping(); err == nil {
		t.Error("dropped handle is still open")
	}
	if _, err := os.Stat(filepath.Join(dir, "families", familyB)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dropped family directory still exists: %v", err)
	}

	// Dropping an already-absent family is idempotent.
	if err := p.Drop(familyB); err != nil {
		t.Fatalf("Drop(absent) = %v; want nil", err)
	}

	// Unrelated family remains open and intact on disk.
	if err := other.DB.Ping(); err != nil {
		t.Fatalf("other family handle broken after Drop: %v", err)
	}
	if _, err := os.Stat(otherCover); err != nil {
		t.Fatalf("other family cover removed after Drop: %v", err)
	}

	// Dropping an evicted (uncached) family still removes its on-disk storage.
	third := acquire(t, p, familyC)
	release(t, third)
	if err := p.Evict(familyC); err != nil {
		t.Fatalf("Evict(familyC) = %v", err)
	}
	if err := p.Drop(familyC); err != nil {
		t.Fatalf("Drop(evicted) = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "families", familyC)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("evicted family directory survived Drop: %v", err)
	}
	if _, err := os.Stat(otherCover); err != nil {
		t.Fatalf("other family affected by uncached Drop: %v", err)
	}
}

func TestPoolConcurrentLeases(t *testing.T) {
	t.Parallel()
	p := newTestPool(t, t.TempDir(), 2)
	shared := acquire(t, p, familyA)
	other := acquire(t, p, familyB)
	if shared.DB == other.DB {
		t.Fatal("distinct families share a database handle")
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 6 {
		for id, want := range map[string]*sql.DB{familyA: shared.DB, familyB: other.DB} {
			wg.Go(func() {
				<-start
				l, err := p.Acquire(id)
				if err != nil {
					t.Error(err)
					return
				}
				defer release(t, l)
				if l.DB != want {
					t.Errorf("family %s did not reuse its handle", id)
				}
				if err := l.DB.Ping(); err != nil {
					t.Error(err)
				}
			})
		}
	}
	close(start)
	wg.Wait()
}

func TestPoolCloseDrainsOutstandingLeases(t *testing.T) {
	t.Parallel()
	p := newTestPool(t, t.TempDir(), 2)
	first := acquire(t, p, familyA)
	last := acquire(t, p, familyA)
	idle := acquire(t, p, familyB)
	release(t, idle)
	if err := p.Close(); !errors.Is(err, ErrOutstanding) {
		t.Fatalf("Close = %v; want ErrOutstanding", err)
	}
	if _, err := p.Acquire(familyA); !errors.Is(err, ErrClosed) {
		t.Fatalf("Acquire after Close = %v; want ErrClosed", err)
	}
	if err := p.Evict(familyA); !errors.Is(err, ErrClosed) {
		t.Fatalf("Evict after Close = %v; want ErrClosed", err)
	}
	if err := p.Drop(familyB); !errors.Is(err, ErrClosed) {
		t.Fatalf("Drop after Close = %v; want ErrClosed", err)
	}
	if err := idle.DB.Ping(); err == nil {
		t.Error("idle handle survived shutdown")
	}
	release(t, first)
	release(t, first)
	if err := last.DB.Ping(); err != nil {
		t.Fatalf("outstanding lease became unusable: %v", err)
	}
	release(t, last)
	if err := last.DB.Ping(); err == nil {
		t.Error("handle survived final release")
	}
}

// fakeRegistry serves registry statuses; when entered is set, Family reads
// the status, signals entered and waits on proceed to model an admission
// delayed between its registry check and its lease.
type fakeRegistry struct {
	mu       sync.Mutex
	statuses map[string]string
	entered  chan struct{}
	proceed  chan struct{}
}

func (r *fakeRegistry) set(id, status string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.statuses[id] = status
}

func (r *fakeRegistry) Family(_ context.Context, id string) (db.Family, error) {
	r.mu.Lock()
	status, ok := r.statuses[id]
	r.mu.Unlock()
	if r.entered != nil {
		close(r.entered)
		<-r.proceed
	}
	if !ok {
		return db.Family{}, sql.ErrNoRows
	}
	return db.Family{ID: id, Name: "Fam", Status: status}, nil
}

func TestPoolAcquireActiveAdmitsOnlyActiveFamilies(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := newTestPool(t, dir, 2)
	reg := &fakeRegistry{statuses: map[string]string{familyA: db.FamilyActive, familyB: db.FamilySuspended}}

	fam, l, err := p.AcquireActive(context.Background(), reg, familyA)
	if err != nil {
		t.Fatal(err)
	}
	defer release(t, l)
	if fam.ID != familyA || fam.Status != db.FamilyActive {
		t.Fatalf("family = %+v", fam)
	}
	if err := l.DB.Ping(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{familyB, familyC} {
		if _, _, err := p.AcquireActive(context.Background(), reg, id); !errors.Is(err, ErrInactive) {
			t.Fatalf("AcquireActive(%s) = %v; want ErrInactive", id, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "families", id)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("refused admission created storage for %s: %v", id, err)
		}
	}
}

func TestPoolAcquireRegisteredAdmitsAllowedStatuses(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := newTestPool(t, dir, 2)
	reg := &fakeRegistry{statuses: map[string]string{familyA: db.FamilySuspended, familyB: db.FamilyDeleting}}
	ctx := context.Background()

	fam, l, err := p.AcquireRegistered(ctx, reg, familyA, db.FamilyActive, db.FamilySuspended)
	if err != nil {
		t.Fatal(err)
	}
	release(t, l)
	if fam.Status != db.FamilySuspended {
		t.Fatalf("family = %+v", fam)
	}
	_, _, err = p.AcquireRegistered(ctx, reg, familyB, db.FamilyActive, db.FamilySuspended)
	if !errors.Is(err, ErrInactive) || errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("AcquireRegistered(deleting) = %v; want ErrInactive only", err)
	}
	if _, _, err := p.AcquireRegistered(ctx, reg, familyC, db.FamilyActive, db.FamilySuspended); !errors.Is(err, ErrInactive) || !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("AcquireRegistered(unknown) = %v; want ErrInactive and sql.ErrNoRows", err)
	}
	for _, id := range []string{familyB, familyC} {
		if _, err := os.Stat(filepath.Join(dir, "families", id)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("refused admission created storage for %s: %v", id, err)
		}
	}
}

func TestPoolDropWithRefusesOutstandingLeaseBeforeCallback(t *testing.T) {
	t.Parallel()
	p := newTestPool(t, t.TempDir(), 2)
	l := acquire(t, p, familyA)
	called := false
	if err := p.DropWith(familyA, func() error { called = true; return nil }); !errors.Is(err, ErrOutstanding) {
		t.Fatalf("DropWith(leased) = %v; want ErrOutstanding", err)
	}
	if called {
		t.Fatal("pre-drop callback ran despite outstanding lease")
	}
	if err := l.DB.Ping(); err != nil {
		t.Fatalf("lease unusable after refused drop: %v", err)
	}
}

func TestPoolDropWithFailedCallbackLeavesStorage(t *testing.T) {
	t.Parallel()
	p := newTestPool(t, t.TempDir(), 2)
	l := acquire(t, p, familyA)
	cover := filepath.Join(l.CoversDir, "cover.jpg")
	if err := os.WriteFile(cover, []byte("img"), 0o600); err != nil {
		t.Fatal(err)
	}
	release(t, l)
	boom := errors.New("mark deleting failed")
	if err := p.DropWith(familyA, func() error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("DropWith = %v; want callback error", err)
	}
	if _, err := os.Stat(cover); err != nil {
		t.Fatalf("failed pre-drop disturbed storage: %v", err)
	}
	again := acquire(t, p, familyA)
	if err := again.DB.Ping(); err != nil {
		t.Fatalf("family unusable after failed pre-drop: %v", err)
	}
}

func TestPoolDropWithRemovesIdleFamilyAndBlocksReadmission(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := newTestPool(t, dir, 2)
	reg := &fakeRegistry{statuses: map[string]string{familyA: db.FamilyActive, familyB: db.FamilyActive}}
	ctx := context.Background()
	_, sibling, err := p.AcquireActive(ctx, reg, familyB)
	if err != nil {
		t.Fatal(err)
	}
	defer release(t, sibling)
	siblingCover := filepath.Join(sibling.CoversDir, "keep.jpg")
	if err := os.WriteFile(siblingCover, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, target, err := p.AcquireActive(ctx, reg, familyA)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target.CoversDir, "c.jpg"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	release(t, target)

	if err := p.DropWith(familyA, func() error {
		reg.set(familyA, db.FamilyDeleting)
		// Raw staging acquire cannot reopen storage mid-drop.
		if _, err := p.Acquire(familyA); !errors.Is(err, ErrInactive) {
			t.Errorf("Acquire during drop = %v; want ErrInactive", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "families", familyA)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dropped family storage remains: %v", err)
	}
	if _, _, err := p.AcquireActive(ctx, reg, familyA); !errors.Is(err, ErrInactive) {
		t.Fatalf("AcquireActive after drop = %v; want ErrInactive", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "families", familyA)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused admission recreated storage: %v", err)
	}
	if err := sibling.DB.Ping(); err != nil {
		t.Fatalf("sibling handle affected: %v", err)
	}
	if _, err := os.Stat(siblingCover); err != nil {
		t.Fatalf("sibling cover affected: %v", err)
	}
}

func TestPoolDelayedAdmissionSerializesWithDrop(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := newTestPool(t, dir, 1)
	reg := &fakeRegistry{
		statuses: map[string]string{familyA: db.FamilyActive},
		entered:  make(chan struct{}),
		proceed:  make(chan struct{}),
	}
	type admission struct {
		lease *Lease
		err   error
	}
	admitted := make(chan admission, 1)
	go func() {
		_, l, err := p.AcquireActive(context.Background(), reg, familyA)
		admitted <- admission{l, err}
	}()
	<-reg.entered // admission has read the registry as active and is stalled
	dropped := make(chan error, 1)
	called := false
	go func() {
		dropped <- p.DropWith(familyA, func() error { called = true; reg.set(familyA, db.FamilyDeleting); return nil })
	}()
	close(reg.proceed)
	a := <-admitted
	if a.err != nil {
		t.Fatal(a.err)
	}
	defer release(t, a.lease)
	// The admission completed first, so drop must see its lease.
	if err := <-dropped; !errors.Is(err, ErrOutstanding) {
		t.Fatalf("DropWith = %v; want ErrOutstanding", err)
	}
	if called {
		t.Fatal("pre-drop callback ran while admission was in flight")
	}
	if err := a.lease.DB.Ping(); err != nil {
		t.Fatal(err)
	}
}

func TestPoolAdmissionDuringDropCannotRecreateStorage(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := newTestPool(t, dir, 1)
	l := acquire(t, p, familyA)
	release(t, l)
	reg := &fakeRegistry{
		statuses: map[string]string{familyA: db.FamilyActive},
		entered:  make(chan struct{}),
		proceed:  make(chan struct{}),
	}
	type admission struct {
		lease *Lease
		err   error
	}
	admitted := make(chan admission, 1)
	if err := p.DropWith(familyA, func() error {
		go func() {
			_, l, err := p.AcquireActive(context.Background(), reg, familyA)
			admitted <- admission{l, err}
		}()
		// Without lifecycle exclusion the admission reads "active" here and
		// stalls until after removal; with it, it never reaches the registry.
		select {
		case <-reg.entered:
		case <-time.After(200 * time.Millisecond):
		}
		reg.set(familyA, db.FamilyDeleting)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	close(reg.proceed)
	a := <-admitted
	if a.err == nil {
		release(t, a.lease)
	}
	if !errors.Is(a.err, ErrInactive) {
		t.Fatalf("admission during drop = %v; want ErrInactive", a.err)
	}
	if _, err := os.Stat(filepath.Join(dir, "families", familyA)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("admission recreated dropped storage: %v", err)
	}
}

type eviction struct {
	id   string
	conn *sql.DB
}

// recordEvictions installs an onEvict hook that takes its own lock and
// re-enters the pool, proving the hook runs outside the pool's lock.
func recordEvictions(p *Pool) func() []eviction {
	var mu sync.Mutex
	var got []eviction
	p.SetOnEvict(func(id string, conn *sql.DB) {
		mu.Lock()
		defer mu.Unlock()
		if err := p.Evict(id); err != nil && !errors.Is(err, ErrClosed) {
			panic(err)
		}
		got = append(got, eviction{id, conn})
	})
	return func() []eviction {
		mu.Lock()
		defer mu.Unlock()
		out := got
		got = nil
		return out
	}
}

func wantEvictions(t *testing.T, got []eviction, want ...eviction) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("evictions = %v; want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("evictions = %v; want %v", got, want)
		}
	}
}

func TestPoolOnEvictReportsRemovedHandles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := newTestPool(t, dir, 1)
	events := recordEvictions(p)

	// LRU eviction while opening a replacement.
	a := acquire(t, p, familyA)
	release(t, a)
	b := acquire(t, p, familyB)
	wantEvictions(t, events(), eviction{familyA, a.DB})
	release(t, b)

	// Explicit Evict.
	if err := p.Evict(familyB); err != nil {
		t.Fatal(err)
	}
	wantEvictions(t, events(), eviction{familyB, b.DB})

	// DropWith notifies before preDrop runs.
	c := acquire(t, p, familyC)
	release(t, c)
	if err := p.DropWith(familyC, func() error {
		wantEvictions(t, events(), eviction{familyC, c.DB})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	wantEvictions(t, events())

	// LRU eviction still notifies when opening the replacement fails.
	d := acquire(t, p, familyD)
	release(t, d)
	badDir := filepath.Join(dir, "families", familyA)
	if err := os.WriteFile(filepath.Join(badDir, "onshelf.db"), []byte("not a sqlite database at all, just junk bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Acquire(familyA); err == nil {
		t.Fatal("Acquire of corrupt family succeeded")
	}
	wantEvictions(t, events(), eviction{familyD, d.DB})

	// Close notifies idle handles despite outstanding leases; the final
	// release on the closed pool notifies the remaining handle.
	idle := acquire(t, p, familyB)
	release(t, idle)
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	wantEvictions(t, events(), eviction{familyB, idle.DB})

	q := newTestPool(t, t.TempDir(), 2)
	qEvents := recordEvictions(q)
	held := acquire(t, q, familyA)
	idleQ := acquire(t, q, familyB)
	release(t, idleQ)
	if err := q.Close(); !errors.Is(err, ErrOutstanding) {
		t.Fatalf("Close = %v; want ErrOutstanding", err)
	}
	wantEvictions(t, qEvents(), eviction{familyB, idleQ.DB})
	release(t, held)
	wantEvictions(t, qEvents(), eviction{familyA, held.DB})
}

func TestPoolSetOnEvictNilClearsHook(t *testing.T) {
	t.Parallel()
	p := newTestPool(t, t.TempDir(), 1)
	events := recordEvictions(p)
	p.SetOnEvict(nil)
	a := acquire(t, p, familyA)
	release(t, a)
	if err := p.Evict(familyA); err != nil {
		t.Fatal(err)
	}
	wantEvictions(t, events())
}
