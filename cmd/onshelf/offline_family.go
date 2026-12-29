package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/tenant"
)

// offlineFamilies is the CLI-only view of an existing multi-family data
// directory. It never creates databases, never touches the legacy root
// database, and never loads the master key.
type offlineFamilies struct {
	Control *db.Control
	root    string // resolved <dataDir>/families
}

// offlineFamily is one registered family's existing storage.
type offlineFamily struct {
	ID        string
	DBPath    string
	CoversDir string
}

// openOfflineFamilies opens the existing control registry under dataDir.
func openOfflineFamilies(dataDir string) (*offlineFamilies, error) {
	base, err := resolveOfflineBase(dataDir)
	if err != nil {
		return nil, err
	}
	controlPath := filepath.Join(base, "control.db")
	if err := requireExisting(controlPath, false); err != nil {
		return nil, fmt.Errorf("control registry: %w", err)
	}
	control, err := db.OpenControl(controlPath)
	if err != nil {
		return nil, err
	}
	return &offlineFamilies{Control: control, root: filepath.Join(base, "families")}, nil
}

func resolveOfflineBase(dataDir string) (string, error) {
	if dataDir == "" {
		return "", errors.New("data directory must not be empty")
	}
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return "", fmt.Errorf("locate data directory: %w", err)
	}
	base, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("resolve data directory: %w", err)
	}
	return base, nil
}

func (o *offlineFamilies) Close() error { return o.Control.Close() }

// List returns every registered family.
func (o *offlineFamilies) List(ctx context.Context) ([]db.Family, error) {
	return o.Control.ListFamilies(ctx)
}

// Select resolves one family. A nil selector means --family was omitted and
// requires exactly one registered family; a non-nil selector (even empty) must
// name a registered family.
func (o *offlineFamilies) Select(ctx context.Context, selector *string) (offlineFamily, error) {
	if selector == nil {
		families, err := o.List(ctx)
		if err != nil {
			return offlineFamily{}, err
		}
		switch len(families) {
		case 0:
			return offlineFamily{}, errors.New("no families are registered")
		case 1:
			return o.resolve(families[0].ID)
		}
		ids := make([]string, len(families))
		for i, f := range families {
			ids[i] = f.ID
		}
		return offlineFamily{}, fmt.Errorf("multiple families registered; pass --family with one of: %s", strings.Join(ids, ", "))
	}
	id := *selector
	if !tenant.ValidFamilyID(id) {
		return offlineFamily{}, fmt.Errorf("%w: %q", tenant.ErrInvalidFamily, id)
	}
	if _, err := o.Control.Family(ctx, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return offlineFamily{}, fmt.Errorf("family %q is not registered", id)
		}
		return offlineFamily{}, err
	}
	return o.resolve(id)
}

func (o *offlineFamilies) resolve(id string) (offlineFamily, error) {
	if !tenant.ValidFamilyID(id) {
		return offlineFamily{}, fmt.Errorf("%w: %q", tenant.ErrInvalidFamily, id)
	}
	dir := filepath.Join(o.root, id)
	f := offlineFamily{ID: id, DBPath: filepath.Join(dir, "onshelf.db"), CoversDir: filepath.Join(dir, "covers")}
	for _, p := range []string{o.root, dir} {
		if err := requireExisting(p, true); err != nil {
			return offlineFamily{}, fmt.Errorf("family %q storage: %w", id, err)
		}
	}
	if err := requireExisting(f.DBPath, false); err != nil {
		return offlineFamily{}, fmt.Errorf("family %q database: %w", id, err)
	}
	if err := checkOptional(f.CoversDir, true); err != nil {
		return offlineFamily{}, fmt.Errorf("family %q covers: %w", id, err)
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if err := checkOptional(f.DBPath+suffix, false); err != nil {
			return offlineFamily{}, fmt.Errorf("family %q database: %w", id, err)
		}
	}
	return f, nil
}

// requireExisting demands a real (non-symlink) directory or regular file.
func requireExisting(path string, directory bool) error {
	if err := checkOptional(path, directory); err != nil {
		return err
	}
	if _, err := os.Lstat(path); err != nil {
		return fmt.Errorf("missing %q: %w", path, err)
	}
	return nil
}

// checkOptional rejects aliases and wrong types but permits absence.
func checkOptional(path string, directory bool) error {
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
