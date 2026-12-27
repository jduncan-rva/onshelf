// Package tenant manages leases on per-family SQLite databases.
package tenant

import (
	"container/list"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/jduncan-rva/onshelf/internal/db"
)

var (
	ErrClosed        = errors.New("tenant pool is closed")
	ErrFull          = errors.New("all tenant pool handles are in use")
	ErrOutstanding   = errors.New("tenant pool has outstanding leases")
	ErrInvalidFamily = errors.New("invalid family ID")
)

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
	mu       sync.Mutex
	root     string
	capacity int
	closed   bool
	handles  map[string]*handle
	idle     list.List // oldest idle handle first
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
	return &Pool{root: root, capacity: capacity, handles: make(map[string]*handle)}, nil
}

// Acquire returns ErrFull when capacity is reached and no handle is idle.
func (p *Pool) Acquire(id string) (*Lease, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, ErrClosed
	}
	if !ValidFamilyID(id) {
		return nil, fmt.Errorf("%w: %q", ErrInvalidFamily, id)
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
	defer p.mu.Unlock()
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

// Drop closes any idle cached handle for id and removes the family's storage
// directory under the pool root. It rejects outstanding leases and unsafe
// paths, and leaves all other families untouched.
func (p *Pool) Drop(id string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrClosed
	}
	if !ValidFamilyID(id) {
		return fmt.Errorf("%w: %q", ErrInvalidFamily, id)
	}
	h := p.handles[id]
	if h != nil && h.refs > 0 {
		return fmt.Errorf("drop family %q: %w: %d", id, ErrOutstanding, h.refs)
	}
	dir, covers, dbPath := p.familyPaths(id)
	if err := p.checkFamilyPaths(dir, covers, dbPath); err != nil {
		return fmt.Errorf("drop family %q: %w", id, err)
	}
	if h != nil {
		if err := p.remove(h); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("remove family %q storage: %w", id, err)
	}
	return nil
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
	defer p.mu.Unlock()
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
	defer p.mu.Unlock()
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
