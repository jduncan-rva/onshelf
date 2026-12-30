package main

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/db"
)

// newOfflineFixture writes route-less family rows, so offline tests see no
// control routes or grants unless they add them.
func newOfflineFixture(t *testing.T, families int) (string, []string) {
	t.Helper()
	dir := t.TempDir()
	controlPath := filepath.Join(dir, "control.db")
	c, err := db.OpenControl(controlPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	control, err := sql.Open("sqlite", controlPath)
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close()
	var ids []string
	for i := 0; i < families; i++ {
		id := db.NewID()
		if _, err := control.Exec(`INSERT INTO families (id, name, status, created_at, updated_at) VALUES (?, 'fam', 'active', 1, 1)`, id); err != nil {
			t.Fatal(err)
		}
		fdir := filepath.Join(dir, "families", id)
		if err := os.MkdirAll(filepath.Join(fdir, "covers"), 0o700); err != nil {
			t.Fatal(err)
		}
		conn, err := db.Open(filepath.Join(fdir, "onshelf.db"))
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.Close()
		ids = append(ids, id)
	}
	return dir, ids
}

func TestOfflineFamilyLayout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	str := func(s string) *string { return &s }

	open := func(t *testing.T, dir string) *offlineFamilies {
		t.Helper()
		o, err := openOfflineFamilies(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = o.Close() })
		return o
	}

	t.Run("single family default and explicit", func(t *testing.T) {
		t.Parallel()
		dir, ids := newOfflineFixture(t, 1)
		o := open(t, dir)
		for _, sel := range []*string{nil, str(ids[0])} {
			f, err := o.Select(ctx, sel)
			if err != nil {
				t.Fatal(err)
			}
			if f.ID != ids[0] || filepath.Base(f.DBPath) != "onshelf.db" || filepath.Base(f.CoversDir) != "covers" ||
				filepath.Base(filepath.Dir(f.DBPath)) != ids[0] {
				t.Fatalf("unexpected family %+v", f)
			}
		}
	})

	t.Run("zero and multiple families need no default", func(t *testing.T) {
		t.Parallel()
		dir, _ := newOfflineFixture(t, 0)
		if _, err := open(t, dir).Select(ctx, nil); err == nil {
			t.Fatal("zero families: want error")
		}
		dir, ids := newOfflineFixture(t, 2)
		o := open(t, dir)
		_, err := o.Select(ctx, nil)
		if err == nil || !strings.Contains(err.Error(), ids[0]) || !strings.Contains(err.Error(), ids[1]) {
			t.Fatalf("multiple families: err=%v", err)
		}
		if _, err := o.Select(ctx, str(ids[1])); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("empty invalid and unknown ids", func(t *testing.T) {
		t.Parallel()
		dir, _ := newOfflineFixture(t, 1)
		o := open(t, dir)
		for _, id := range []string{"", "../x", "ABCDEF", strings.Repeat("a", 32)} {
			if _, err := o.Select(ctx, &id); err == nil {
				t.Errorf("Select(%q): want error", id)
			}
		}
	})

	t.Run("missing and aliased storage", func(t *testing.T) {
		t.Parallel()
		dir, ids := newOfflineFixture(t, 2)
		o := open(t, dir)
		missing := filepath.Join(dir, "families", ids[0], "onshelf.db")
		if err := os.Remove(missing); err != nil {
			t.Fatal(err)
		}
		if _, err := o.Select(ctx, &ids[0]); err == nil {
			t.Fatal("missing database: want error")
		}
		if _, err := os.Lstat(missing); !os.IsNotExist(err) {
			t.Fatalf("database was created: %v", err)
		}
		covers := filepath.Join(dir, "families", ids[1], "covers")
		if err := os.RemoveAll(covers); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(t.TempDir(), covers); err != nil {
			t.Fatal(err)
		}
		if _, err := o.Select(ctx, &ids[1]); err == nil {
			t.Fatal("aliased covers: want error")
		}
	})

	t.Run("missing control creates nothing", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if _, err := openOfflineFamilies(dir); err == nil {
			t.Fatal("want error")
		}
		entries, _ := os.ReadDir(dir)
		if len(entries) != 0 {
			t.Fatalf("created %v", entries)
		}
	})

	t.Run("aliased and wrong-type storage is refused", func(t *testing.T) {
		t.Parallel()
		targets := []struct {
			name string
			path func(l offlineLayout) string
			dir  bool // expected type at path
		}{
			{"families root", func(l offlineLayout) string { return l.root }, true},
			{"family directory", func(l offlineLayout) string { return l.dir }, true},
			{"database", func(l offlineLayout) string { return l.db }, false},
			{"wal sidecar", func(l offlineLayout) string { return l.db + "-wal" }, false},
			{"shm sidecar", func(l offlineLayout) string { return l.db + "-shm" }, false},
			{"journal sidecar", func(l offlineLayout) string { return l.db + "-journal" }, false},
		}
		for _, target := range targets {
			for _, aliased := range []bool{true, false} {
				name := target.name + " wrong type"
				if aliased {
					name = target.name + " aliased"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					dir, ids := newOfflineFixture(t, 1)
					id := ids[0]
					base, err := filepath.EvalSymlinks(dir)
					if err != nil {
						t.Fatal(err)
					}
					lay := layoutOf(base, id)
					o := open(t, dir)
					if _, err := o.Select(ctx, &id); err != nil {
						t.Fatalf("baseline explicit: %v", err)
					}
					if _, err := o.Select(ctx, nil); err != nil {
						t.Fatalf("baseline default: %v", err)
					}

					path := target.path(lay)
					outsideDir := t.TempDir()
					outside := filepath.Join(outsideDir, filepath.Base(path))
					if aliased {
						placeAlias(t, path, outside)
					} else {
						placeWrongType(t, path, outside, !target.dir)
					}
					beforeRoot := snapshot(t, lay.root)
					beforeOutside := snapshot(t, outsideDir)

					for _, sel := range []*string{&id, nil} {
						if _, err := o.Select(ctx, sel); err == nil || !strings.Contains(err.Error(), strconv.Quote(path)) {
							t.Fatalf("Select(%v): err=%v, want refusal naming %q", sel, err, path)
						}
					}
					if afterRoot := snapshot(t, lay.root); !reflect.DeepEqual(beforeRoot, afterRoot) {
						t.Fatalf("families storage changed:\nbefore=%v\nafter=%v", beforeRoot, afterRoot)
					}
					if afterOutside := snapshot(t, outsideDir); !reflect.DeepEqual(beforeOutside, afterOutside) {
						t.Fatalf("outside target changed:\nbefore=%v\nafter=%v", beforeOutside, afterOutside)
					}
				})
			}
		}
	})
}

// offlineLayout names the on-disk paths of one family under a resolved base.
type offlineLayout struct {
	root, dir, db string
}

func layoutOf(base, id string) offlineLayout {
	root := filepath.Join(base, "families")
	dir := filepath.Join(root, id)
	return offlineLayout{root: root, dir: dir, db: filepath.Join(dir, "onshelf.db")}
}

// moveAside relocates whatever sits at path to outside, reporting whether
// anything was there.
func moveAside(t *testing.T, path, outside string) bool {
	t.Helper()
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return false
	} else if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, outside); err != nil {
		t.Fatal(err)
	}
	return true
}

// placeAlias replaces path with a symlink to outside, creating the outside
// target when path was absent (sidecars).
func placeAlias(t *testing.T, path, outside string) {
	t.Helper()
	if !moveAside(t, path, outside) {
		if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, path); err != nil {
		t.Fatal(err)
	}
}

// placeWrongType replaces path with a directory or regular file.
func placeWrongType(t *testing.T, path, outside string, dir bool) {
	t.Helper()
	moveAside(t, path, outside)
	var err error
	if dir {
		err = os.Mkdir(path, 0o700)
	} else {
		err = os.WriteFile(path, []byte("wrong type"), 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// snapshot records every entry under root without following symlinks.
func snapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			out[rel] = "link:" + target
		case d.IsDir():
			out[rel] = "dir"
		default:
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			out[rel] = "file:" + string(b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
