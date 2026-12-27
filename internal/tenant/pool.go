// Package tenant manages leases on per-family SQLite databases.
package tenant

import (
	"container/list"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/jduncan-rva/onshelf/internal/db"
)

var (
	ErrClosed        = errors.New("tenant pool is closed")
	ErrFull          = errors.New("all tenant pool handles are in use")
	ErrOutstanding   = errors.New("tenant pool has outstanding leases")
	ErrInvalidFamily = errors.New("invalid family ID")
	// ErrInactive reports an admission refused because the family is not
	// registered or its registry status is not admitted.
	ErrInactive = errors.New("tenant family is not registered and active")
)

// Registry looks up published family metadata; *db.Control implements it.
type Registry interface {
	Family(ctx context.Context, id string) (db.Family, error)
}

// ValidFamilyID reports whether id is a canonical 32-character lowercase
// hexadecimal family ID (matching db.NewID).
func ValidFamilyID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Pool caches at most capacity family handles. Its storage tree must not be
// modified concurrently by another process.
type Pool struct {
	// lifecycle serializes registry admission (shared) against Drop (exclusive)
	// so a registry check cannot be followed by an acquire after deletion.
	lifecycle sync.RWMutex
	mu        sync.Mutex
	dropping  map[string]bool
	root      string
	capacity  int
	closed    bool
	handles   map[string]*handle
	idle      list.List // oldest idle handle first
	onEvict   func(familyID string, conn *sql.DB)
	evicted   []*handle // removed handles awaiting onEvict, guarded by mu
}

type handle struct {
	id     string
	db     *sql.DB
	covers string
	refs   int
	idle   *list.Element
}

// Lease keeps DB open until Release. Do not use DB after Release.
type Lease struct {
	DB        *sql.DB
	CoversDir string
	release   func() error
}

// Release relinquishes the lease. It is safe to call more than once.
func (l *Lease) Release() error { return l.release() }

// NewPool creates the families root if needed. dataDir must be non-empty.
func NewPool(dataDir string, capacity int) (*Pool, error) {
	if dataDir == "" || capacity < 1 {
		return nil, fmt.Errorf("tenant pool requires a data directory and positive capacity")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create tenant data directory: %w", err)
	}
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, fmt.Errorf("locate tenant data directory: %w", err)
	}
	base, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, fmt.Errorf("resolve tenant data directory: %w", err)
	}
	root := filepath.Join(base, "families")
	if err := ensureDir(root); err != nil {
		return nil, err
	}
	return &Pool{root: root, capacity: capacity, handles: make(map[string]*handle), dropping: make(map[string]bool)}, nil
}

// SetOnEvict registers fn to be called with the family ID and connection of
// every cached handle the pool removes (LRU eviction, Evict, Drop, Close, or
// final release after Close), before DropWith runs preDrop. fn runs after the
// handle mutex is released, so it may call Acquire, Evict or Close, but the
// lifecycle lock may still be held by AcquireRegistered or DropWith: fn must
// not call AcquireActive, AcquireRegistered, Drop or DropWith. Calls from
// concurrent removals may run concurrently. A nil fn clears the hook.
func (p *Pool) SetOnEvict(fn func(familyID string, conn *sql.DB)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.onEvict = fn
}

// unlock releases p.mu and then notifies onEvict of handles removed while
// it was held.
func (p *Pool) unlock() {
	removed, fn := p.evicted, p.onEvict
	p.evicted = nil
	p.mu.Unlock()
	if fn == nil {
		return
	}
	for _, h := range removed {
		fn(h.id, h.db)
	}
}

// AcquireActive leases id only when registry reports it active; see
// AcquireRegistered.
func (p *Pool) AcquireActive(ctx context.Context, registry Registry, id string) (db.Family, *Lease, error) {
	return p.AcquireRegistered(ctx, registry, id, db.FamilyActive)
}

// AcquireRegistered leases id only when registry reports one of the allowed
// statuses. Unknown families return ErrInactive wrapping sql.ErrNoRows, and
// other statuses ErrInactive, without opening storage. The registry check and
// lease are atomic with respect to Drop.
func (p *Pool) AcquireRegistered(ctx context.Context, registry Registry, id string, allowed ...string) (db.Family, *Lease, error) {
	if !ValidFamilyID(id) {
		return db.Family{}, nil, fmt.Errorf("%w: %q", ErrInvalidFamily, id)
	}
	p.lifecycle.RLock()
	defer p.lifecycle.RUnlock()
	fam, err := registry.Family(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return db.Family{}, nil, fmt.Errorf("family %q: %w: %w", id, ErrInactive, err)
	}
	if err != nil {
		return db.Family{}, nil, fmt.Errorf("admit family %q: %w", id, err)
	}
	if !slices.Contains(allowed, fam.Status) {
		return db.Family{}, nil, fmt.Errorf("family %q status %q: %w", id, fam.Status, ErrInactive)
	}
	lease, err := p.Acquire(id)
	if err != nil {
		return db.Family{}, nil, err
	}
	return fam, lease, nil
}

// Acquire leases id without consulting the registry; use it only for
// unpublished staging. It returns ErrFull when capacity is reached and no
// handle is idle.
func (p *Pool) Acquire(id string) (*Lease, error) {
	p.mu.Lock()
	defer p.unlock()
	if p.closed {
		return nil, ErrClosed
	}
	if !ValidFamilyID(id) {
		return nil, fmt.Errorf("%w: %q", ErrInvalidFamily, id)
	}
	if p.dropping[id] {
		return nil, fmt.Errorf("acquire family %q: %w: drop in progress", id, ErrInactive)
	}
	h := p.handles[id]
	if h == nil {
		var err error
		h, err = p.open(id)
		if err != nil {
			return nil, fmt.Errorf("open family %q: %w", id, err)
		}
		p.handles[id] = h
	}
	if h.idle != nil {
		p.idle.Remove(h.idle)
		h.idle = nil
	}
	h.refs++
	return &Lease{DB: h.db, CoversDir: h.covers, release: sync.OnceValue(func() error {
		return p.release(h)
	})}, nil
}

// Evict closes and removes an idle cached handle for id without modifying
// on-disk family storage. It returns ErrOutstanding when leases are still held
// and succeeds if id is not currently cached.
func (p *Pool) Evict(id string) error {
	p.mu.Lock()
	defer p.unlock()
	if p.closed {
		return ErrClosed
	}
	if !ValidFamilyID(id) {
		return fmt.Errorf("%w: %q", ErrInvalidFamily, id)
	}
	h := p.handles[id]
	if h == nil {
		return nil
	}
	if h.refs > 0 {
		return fmt.Errorf("evict family %q: %w: %d", id, ErrOutstanding, h.refs)
	}
	return p.remove(h)
}

// Drop removes an unpublished family's storage; see DropWith.
func (p *Pool) Drop(id string) error { return p.DropWith(id, nil) }

// DropWith closes any idle cached handle for id and removes the family's
// storage directory under the pool root, leaving other families untouched.
// It holds off registry admission for its duration. Only after confirming zero
// leases and safe paths does it run preDrop (if non-nil), typically the
// control transaction marking the family deleting; a preDrop error aborts
// with storage undisturbed. preDrop must not call AcquireRegistered or Drop.
func (p *Pool) DropWith(id string, preDrop func() error) error {
	if !ValidFamilyID(id) {
		return fmt.Errorf("%w: %q", ErrInvalidFamily, id)
	}
	p.lifecycle.Lock()
	defer p.lifecycle.Unlock()
	dir, err := p.beginDrop(id)
	if err != nil {
		return err
	}
	defer p.endDrop(id)
	if preDrop != nil {
		if err := preDrop(); err != nil {
			return fmt.Errorf("drop family %q: %w", id, err)
		}
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("remove family %q storage: %w", id, err)
	}
	return nil
}

// beginDrop confirms id is idle with safe paths, closes its cached handle and
// blocks raw Acquire until endDrop.
func (p *Pool) beginDrop(id string) (string, error) {
	p.mu.Lock()
	defer p.unlock()
	if p.closed {
		return "", ErrClosed
	}
	h := p.handles[id]
	if h != nil && h.refs > 0 {
		return "", fmt.Errorf("drop family %q: %w: %d", id, ErrOutstanding, h.refs)
	}
	dir, covers, dbPath := p.familyPaths(id)
	if err := p.checkFamilyPaths(dir, covers, dbPath); err != nil {
		return "", fmt.Errorf("drop family %q: %w", id, err)
	}
	if h != nil {
		if err := p.remove(h); err != nil {
			return "", err
		}
	}
	p.dropping[id] = true
	return dir, nil
}

func (p *Pool) endDrop(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.dropping, id)
}

func (p *Pool) open(id string) (*handle, error) {
	var oldest *list.Element
	if len(p.handles) == p.capacity {
		oldest = p.idle.Front()
		if oldest == nil {
			return nil, ErrFull
		}
	}
	dir, covers, dbPath := p.familyPaths(id)
	if err := p.checkFamilyPaths(dir, covers, dbPath); err != nil {
		return nil, err
	}
	if oldest != nil {
		if err := p.remove(oldest.Value.(*handle)); err != nil {
			return nil, err
		}
	}
	for _, path := range []string{p.root, dir, covers} {
		if err := ensureDir(path); err != nil {
			return nil, err
		}
	}
	conn, err := db.Open(dbPath)
	if err != nil {
		return nil, err
	}
	return &handle{id: id, db: conn, covers: covers}, nil
}

func (p *Pool) familyPaths(id string) (dir, covers, dbPath string) {
	dir = filepath.Join(p.root, id)
	covers = filepath.Join(dir, "covers")
	dbPath = filepath.Join(dir, "onshelf.db")
	return dir, covers, dbPath
}

func (p *Pool) checkFamilyPaths(dir, covers, dbPath string) error {
	for _, path := range []string{p.root, dir, covers} {
		if err := checkPath(path, true); err != nil {
			return err
		}
	}
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		if err := checkPath(dbPath+suffix, false); err != nil {
			return err
		}
	}
	return nil
}

// Reject symlinks rather than allowing aliases between family directories.
func checkPath(path string, directory bool) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect %q: %w", path, err)
	}
	if (directory && !info.IsDir()) || (!directory && !info.Mode().IsRegular()) {
		return fmt.Errorf("unexpected file type at %q: %s", path, info.Mode())
	}
	return nil
}

func ensureDir(path string) error {
	if err := checkPath(path, true); err != nil {
		return err
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return fmt.Errorf("create directory %q: %w", path, err)
	}
	return nil
}

func (p *Pool) release(h *handle) error {
	p.mu.Lock()
	defer p.unlock()
	h.refs--
	if h.refs > 0 {
		return nil
	}
	if p.closed {
		return p.remove(h)
	}
	h.idle = p.idle.PushBack(h)
	return nil
}

func (p *Pool) remove(h *handle) error {
	delete(p.handles, h.id)
	p.evicted = append(p.evicted, h)
	if h.idle != nil {
		p.idle.Remove(h.idle)
		h.idle = nil
	}
	if err := h.db.Close(); err != nil {
		return fmt.Errorf("close family %q: %w", h.id, err)
	}
	return nil
}

// Close rejects new acquires and closes idle handles. Outstanding leases
// remain usable and close their handles when the final lease is released.
func (p *Pool) Close() error {
	p.mu.Lock()
	defer p.unlock()
	p.closed = true
	var errs []error
	outstanding := 0
	for _, h := range p.handles {
		if h.refs != 0 {
			outstanding += h.refs
		} else if err := p.remove(h); err != nil {
			errs = append(errs, err)
		}
	}
	if outstanding != 0 {
		errs = append(errs, fmt.Errorf("%w: %d", ErrOutstanding, outstanding))
	}
	return errors.Join(errs...)
}
