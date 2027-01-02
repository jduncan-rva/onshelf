package metadata

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/jduncan-rva/onshelf/internal/library"
)

const maxCoverBytes = 5 << 20 // 5 MB

// ErrCoverLimit means the download would exceed the family's cover cache budget.
var ErrCoverLimit = errors.New("family cover byte limit reached")

var coverExtensions = map[string]string{
	"image/jpeg": ".jpg",
	"image/png":  ".png",
	"image/webp": ".webp",
}

// DownloadCover validates MIME type and size, saves to coversDir, and returns the filename.
func (r *Resolver) DownloadCover(ctx context.Context, workID, coverURL string) (string, error) {
	if r.cfg.Disabled || strings.TrimSpace(coverURL) == "" || r.cfg.CoversDir == "" {
		return "", nil
	}
	u, err := library.CheckCoverURL(strings.TrimSpace(coverURL), r.coverAllowed)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := r.coverClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("cover status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxCoverBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) == 0 || len(data) > maxCoverBytes {
		return "", fmt.Errorf("cover size %d out of range", len(data))
	}
	mime := http.DetectContentType(data)
	ext, ok := coverExtensions[mime]
	if !ok {
		return "", fmt.Errorf("unsupported cover content type %q", mime)
	}
	return r.saveCover(filepath.Base(workID)+ext, data)
}

func (r *Resolver) saveCover(name string, data []byte) (string, error) {
	dir := r.cfg.CoversDir
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	// Different resolvers can share a cache. Use its canonical path as the lock key.
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	defer lockCoverDir(dir)()

	if err := prepareCoverDir(dir, name, r.cfg.MaxCoverBytes, int64(len(data))); err != nil {
		return "", err
	}
	if err := writeCover(dir, name, data, (*os.File).Write); err != nil {
		return "", err
	}
	return name, nil
}

const coverTempPrefix = ".cover-tmp-"

func writeCover(dir, name string, data []byte, write func(*os.File, []byte) (int, error)) error {
	f, err := os.CreateTemp(dir, coverTempPrefix)
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := f.Chmod(0o644); err != nil {
		f.Close()
		return err
	}
	n, err := write(f, data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, name))
}

// prepareCoverDir enumerates the cache once under the directory lock to clean
// abandoned temporary writes and enforce an optional byte budget.
func prepareCoverDir(dir, name string, maxBytes, size int64) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("list cover cache: %w", err)
	}
	kept, err := cleanCoverTemps(dir, entries)
	if err != nil {
		return err
	}
	if maxBytes > 0 {
		return checkCoverBudget(kept, name, maxBytes-size)
	}
	return nil
}

// cleanCoverTemps removes abandoned writes while the directory lock is held
// and returns the remaining entries so callers do not re-read the directory.
func cleanCoverTemps(dir string, entries []os.DirEntry) ([]os.DirEntry, error) {
	kept := entries[:0]
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), coverTempPrefix) && entry.Type().IsRegular() {
			if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("remove stale cover temporary file %q: %w", entry.Name(), err)
			}
			continue
		}
		kept = append(kept, entry)
	}
	return kept, nil
}

// The cache is flat; credit only the exact file the write will replace.
func checkCoverBudget(entries []os.DirEntry, name string, remaining int64) error {
	if remaining < 0 {
		return ErrCoverLimit
	}
	for _, entry := range entries {
		regular := entry.Type().IsRegular()
		if entry.Name() == name && !regular {
			return fmt.Errorf("cover destination %q is not a regular file", name)
		}
		if entry.Name() == name || !regular {
			continue
		}
		info, err := entry.Info()
		if errors.Is(err, os.ErrNotExist) {
			continue // A cover was deleted after ReadDir.
		}
		if err != nil {
			return fmt.Errorf("stat cached cover: %w", err)
		}
		remaining -= info.Size()
		if remaining < 0 {
			return ErrCoverLimit
		}
	}
	return nil
}

type coverDirLock struct {
	mu    sync.Mutex
	users int
}

var coverDirLocks = struct {
	sync.Mutex
	dirs map[string]*coverDirLock
}{dirs: make(map[string]*coverDirLock)}

func lockCoverDir(dir string) func() {
	coverDirLocks.Lock()
	lock := coverDirLocks.dirs[dir]
	if lock == nil {
		lock = &coverDirLock{}
		coverDirLocks.dirs[dir] = lock
	}
	lock.users++
	coverDirLocks.Unlock()

	lock.mu.Lock()
	return func() {
		lock.mu.Unlock()
		coverDirLocks.Lock()
		lock.users--
		if lock.users == 0 {
			delete(coverDirLocks.dirs, dir)
		}
		coverDirLocks.Unlock()
	}
}
