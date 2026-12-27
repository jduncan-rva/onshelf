package tenant

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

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
